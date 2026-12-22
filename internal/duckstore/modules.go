package duckstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// CheckModules checks each adapter module against the prefix and term rows
// the store holds, in order, and returns one error per module, nil for one
// SyncVocabulary will take (ADR 13). modules may hold the operator module
// (Adapter empty), which claims its namespace and is never refused here. Boot calls it first and drops the
// modules it refuses, so a bad module costs its adapter's sources, not the
// boot. It refuses a module:
//
//   - in the core namespace, or one ending in core: it would define core terms;
//   - whose namespace the core or the operator module holds;
//   - whose namespace another adapter holds, or claimed earlier in modules,
//     unless pins pin it to this module's adapter;
//   - whose namespace pins give to another adapter;
//   - that changes a stored term's type or shape, or narrows its domain or
//     range (a term only grows).
//
// Ownership is read from the prefix table alone: a term row's namespace
// column is never trusted to say who holds a namespace.
func (s *Store) CheckModules(ctx context.Context, pins vocab.Pins, modules []vocab.Module) []error {
	errs, err := read(ctx, s, func(db querier) ([]error, error) {
		claimed := map[string]string{}
		out := make([]error, len(modules))
		for i, m := range modules {
			if m.Adapter == "" {
				claimed[m.Namespace] = ownerOperator // the operator's, even before its prefix row is written
				continue
			}
			if err := claimModule(ctx, db, pins, claimed, m); err != nil {
				out[i] = fmt.Errorf("duckstore: module %s@%s of adapter %s refused: %w", model.Clip(m.Namespace), model.Clip(m.Version), model.Clip(m.Adapter), err)
			}
		}
		return out, nil
	})
	if err != nil {
		errs = make([]error, len(modules))
		for i := range errs {
			errs[i] = fmt.Errorf("duckstore: check modules: %w", err)
		}
	}
	return errs
}

// AdapterNamespaces maps each namespace an adapter holds to that adapter's
// settings name, from the prefix table: what an adapter absent at boot
// published before.
func (s *Store) AdapterNamespaces(ctx context.Context) (map[string]string, error) {
	return read(ctx, s, func(db querier) (map[string]string, error) {
		rows, err := db.QueryContext(ctx, `SELECT namespace, owner FROM prefix WHERE starts_with(owner, 'adapter/')`)
		if err != nil {
			return nil, fmt.Errorf("duckstore: adapter namespaces: %w", err)
		}
		out := map[string]string{}
		_, err = collect(rows, func(sc scanner) (struct{}, error) {
			var ns, owner string
			err := sc.Scan(&ns, &owner)
			out[ns] = adapterName(owner)
			return struct{}{}, err
		})
		return out, wrapErr("adapter namespaces", err)
	})
}

func isAdapterOwner(owner string) bool { return strings.HasPrefix(owner, "adapter/") }

// adapterName is the adapter's name in its prefix owner, for a message.
func adapterName(owner string) string { return strings.TrimPrefix(owner, "adapter/") }

// claimModule is CheckModules for one module; claimed maps a namespace to
// the owner that claimed it earlier in the same call, and gains m's on
// success.
func claimModule(ctx context.Context, db querier, pins vocab.Pins, claimed map[string]string, m vocab.Module) error {
	ns := m.Namespace
	if !vocab.ValidNamespace(ns) || ns == vocab.CoreNamespace || vocab.CoreLast(ns) {
		return fmt.Errorf("namespace %q: a module may not define core terms, and needs a reverse domain that does not end in core", model.Clip(ns))
	}
	if p, ok := pins[ns]; ok && !pins.Allows(ns, m.Adapter) {
		return fmt.Errorf("namespace %s is pinned to adapter %s in the settings", ns, model.Clip(p))
	}
	switch other, ok := claimed[ns]; {
	case ok && other == ownerOperator:
		return fmt.Errorf("namespace %s belongs to the operator module", ns)
	case ok && other != adapterOwner(m.Adapter):
		return fmt.Errorf("namespace %s: adapter %s claimed it first: pin it in the settings to choose", ns, model.Clip(adapterName(other)))
	}
	var held string
	switch err := db.QueryRowContext(ctx, `SELECT owner FROM prefix WHERE namespace = ?`, ns).Scan(&held); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("prefix %s: %w", ns, err)
	case !isAdapterOwner(held):
		return fmt.Errorf("namespace %s belongs to the %s module", ns, held)
	case held != adapterOwner(m.Adapter) && !pins.Allows(ns, m.Adapter):
		return fmt.Errorf("namespace %s belongs to adapter %s: pin it in the settings to hand it over", ns, model.Clip(adapterName(held)))
	}
	for _, t := range m.Terms {
		if err := growsOnly(ctx, db, vocab.Full(ns, t.Name), t); err != nil {
			return err
		}
	}
	claimed[ns] = adapterOwner(m.Adapter)
	return nil
}

// growsOnly refuses t, stored as name, if the stored row of that name has
// another type or shape, or a domain or range t no longer covers.
func growsOnly(ctx context.Context, db querier, name string, t vocab.Term) error {
	var typ, vt, card, conflict string
	var dom, rng any
	err := db.QueryRowContext(ctx, `SELECT type, coalesce(value_type, ''), coalesce(cardinality, ''), coalesce(conflict, ''), domain, range
		FROM term WHERE name = ?`, name).Scan(&typ, &vt, &card, &conflict, &dom, &rng)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("term %s: %w", model.Clip(name), err)
	case typ != t.Type.String():
		return fmt.Errorf("term %s is stored as %s, not %s (a term only grows)", model.Clip(name), typ, t.Type)
	case t.Type == modelv1alpha1.TermType_TERM_TYPE_KIND:
		return nil
	}
	want := ""
	if t.Type == modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE {
		want = t.ValueType.String()
	}
	if vt != want || card != t.Cardinality.String() || conflict != t.Conflict.String() {
		return fmt.Errorf("term %s: type, cardinality or conflict policy differs from the stored shape (a term only grows)", model.Clip(name))
	}
	for _, side := range []struct {
		what   string
		stored []model.Kind
		now    []string
	}{{"domain", kindList(dom), t.Domain}, {"range", kindList(rng), t.Range}} {
		if bad := narrowed(side.stored, side.now); bad != "" {
			return fmt.Errorf("term %s: the %s no longer covers %s (a term only grows)", model.Clip(name), side.what, model.Clip(bad))
		}
	}
	return nil
}

// narrowed is a kind of stored, or "any kind", that now leaves out; nil is
// any kind.
func narrowed(stored []model.Kind, now []string) string {
	switch {
	case len(now) == 0:
		return ""
	case stored == nil:
		return "any kind"
	}
	for _, k := range stored {
		if !slices.Contains(now, string(k)) {
			return string(k)
		}
	}
	return ""
}
