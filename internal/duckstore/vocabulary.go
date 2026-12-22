package duckstore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

const (
	termKind      = "TERM_TYPE_KIND"
	termRelation  = "TERM_TYPE_RELATION"
	termAttribute = "TERM_TYPE_ATTRIBUTE"
)

// SyncVocabulary writes the vocabulary the server booted with to the prefix
// and term tables, in one transaction (ADR 13). A term only grows: it
// refuses, wrapping store.ErrVocabularyChanged and naming the term, a
// predicate whose shape changed or whose domain or range narrowed, a kind
// whose identity changed, and a core term the core module dropped. It inserts new rows, retires
// configured kinds reg no longer has at now, and un-retires those it has
// again.
//
// A kind's parent is not part of its shape: each configured kind's extends
// is a dated broader mapping row, so a kind can gain, change or drop its
// parent, and the clusters below it are recomputed in the transaction. The
// one-broader and cycle checks run in PutMappings, which boot calls next,
// so moving a broader between a kind's extends and a settings mapping is
// one edit.
//
// It returns the registry to read with: reg plus the retired kinds, with the
// stored domains and ranges merged in, so facts of a retired kind still
// resolve parents and shapes. It counts retired kinds as valid, so a caller
// must still drop observations of them: the active kinds are the ones in the
// booted reg. Call it before the first Ingest and pass the
// result to SetRegistry.
//
// It also records each of modules (the operator's, and the adapters') in
// the prefix table, with where it came from and the checks that passed, and
// refuses a namespace another owner already holds: an adapter module must
// pass CheckModules under pins, which boot calls first to drop the modules it
// refuses. It refuses a term whose namespace has no prefix row, so every term
// can say where it came from.
func (s *Store) SyncVocabulary(ctx context.Context, reg *model.Registry, now time.Time, pins vocab.Pins, modules ...vocab.Module) (*model.Registry, error) {
	if reg == nil {
		reg = model.Core()
	}
	now = now.UTC().Truncate(time.Microsecond)
	mods := map[string]vocab.Module{vocab.CoreNamespace: vocab.Core()}
	for _, m := range modules {
		mods[m.Namespace] = m
	}
	var read *model.Registry
	err := s.vocabTx(ctx, false, nil, func(tx *sql.Tx) (*model.Registry, error) {
		if err := syncPrefixes(ctx, tx, pins, modules); err != nil {
			return nil, err
		}
		retired, err := syncKinds(ctx, tx, reg, now, mods)
		if err != nil {
			return nil, err
		}
		preds, err := syncPredicates(ctx, tx, reg, now, mods)
		if err != nil {
			return nil, err
		}
		if err := checkPrefixes(ctx, tx); err != nil {
			return nil, err
		}
		read = reg.WithRetired(retired, preds)
		return read, s.putExtends(ctx, tx, read, now)
	})
	if err != nil {
		return nil, fmt.Errorf("duckstore: sync vocabulary: %w", err)
	}
	return read, nil
}

// The prefix owners of the modules no adapter publishes. An adapter's is
// adapterOwner of its name, which can never be one of these.
const (
	ownerCore     = "core"
	ownerOperator = "operator"
)

// adapterOwner is the prefix owner of the namespace adapter publishes.
func adapterOwner(adapter string) string { return "adapter/" + adapter }

// syncPrefixes records the core module this build carries, then each of
// modules. A build with no commit (go test, go run) records no check for the
// core. A namespace a different owner holds is refused: a module's namespace
// is its owner's for good, unless pins hand an adapter's to another adapter.
func syncPrefixes(ctx context.Context, tx *sql.Tx, pins vocab.Pins, modules []vocab.Module) error {
	if err := putPrefix(ctx, tx, ownerCore, vocab.Core()); err != nil {
		return err
	}
	claimed := map[string]string{}
	for _, m := range modules {
		if m.Adapter == "" {
			claimed[m.Namespace] = ownerOperator
		}
	}
	for _, m := range modules {
		owner := ownerOperator
		if m.Adapter != "" {
			if err := claimModule(ctx, tx, pins, claimed, m); err != nil {
				return fmt.Errorf("%w: %w", store.ErrVocabularyChanged, err)
			}
			owner = adapterOwner(m.Adapter)
		}
		if err := putPrefix(ctx, tx, owner, m); err != nil {
			return err
		}
	}
	return nil
}

// ownerLabel names a prefix owner for a message: "adapter github", or "the
// operator module".
func ownerLabel(owner string) string {
	if isAdapterOwner(owner) {
		return "adapter " + adapterName(owner)
	}
	return "the " + owner + " module"
}

// putPrefix writes m's prefix row for owner. Only one adapter's namespace may
// pass to another adapter, and only after claimModule allowed it.
func putPrefix(ctx context.Context, tx *sql.Tx, owner string, m vocab.Module) error {
	var held string
	switch err := tx.QueryRowContext(ctx, `SELECT owner FROM prefix WHERE namespace = ?`, m.Namespace).Scan(&held); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("prefix %s: %w", m.Namespace, err)
	case held != owner && (!isAdapterOwner(held) || !isAdapterOwner(owner)):
		return fmt.Errorf("prefix %s: %w: it belongs to %s, not %s", m.Namespace, store.ErrVocabularyChanged, ownerLabel(held), ownerLabel(owner))
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO prefix (namespace, owner, version, repo, path, commit_sha, sha256, verified_by)
		VALUES (?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''))
		ON CONFLICT (namespace) DO UPDATE SET owner = excluded.owner, version = excluded.version, repo = excluded.repo, path = excluded.path,
			commit_sha = excluded.commit_sha, sha256 = excluded.sha256, verified_by = excluded.verified_by`,
		m.Namespace, owner, m.Version, m.Source.Repo, m.Source.Path, m.Source.Commit, m.Source.SHA256, m.Source.VerifiedBy); err != nil {
		return fmt.Errorf("prefix %s: %w", m.Namespace, err)
	}
	return nil
}

// checkPrefixes refuses a term whose namespace has no prefix row.
func checkPrefixes(ctx context.Context, tx *sql.Tx) error {
	var name string
	err := tx.QueryRowContext(ctx, `SELECT t.name FROM term t LEFT JOIN prefix p ON p.namespace = t.namespace WHERE p.namespace IS NULL ORDER BY t.name LIMIT 1`).Scan(&name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("check prefixes: %w", err)
	}
	return fmt.Errorf("term %s: %w: its namespace has no module: load the module that publishes it", model.Clip(name), store.ErrVocabularyChanged)
}

// provenance is the module version, commit, checksum and passed check of the
// module that holds name's namespace, as the arguments of a term's first
// insert. A term keeps them for good, so a retired kind still names the commit
// it came from after the module moves on.
func provenance(mods map[string]vocab.Module, name string) []any {
	m := mods[namespaceOf(name)]
	return []any{m.Version, m.Source.Commit, m.Source.SHA256, m.Source.VerifiedBy}
}

// namespaceOf is a stored name's namespace; bare names are core terms.
func namespaceOf(name string) string {
	if ns, _, ok := strings.Cut(name, ":"); ok {
		return ns
	}
	return vocab.CoreNamespace
}

// origin is "core" for a term of the core module, "configured" otherwise.
func origin(core bool) string {
	if core {
		return "core"
	}
	return "configured"
}

// syncKinds returns every retired kind after the sync.
func syncKinds(ctx context.Context, tx *sql.Tx, reg *model.Registry, now time.Time, mods map[string]vocab.Module) ([]model.KindDef, error) {
	type row struct {
		origin, parent string
		identity       bool
		retired        sql.NullTime
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, origin, coalesce(parent, ''), coalesce(identity, false), retired_at FROM term WHERE type = ?`, termKind)
	if err != nil {
		return nil, fmt.Errorf("read kinds: %w", err)
	}
	stored := map[model.Kind]row{}
	for rows.Next() {
		var name string
		var r row
		if err := rows.Scan(&name, &r.origin, &r.parent, &r.identity, &r.retired); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read kinds: %w", err)
		}
		stored[model.Kind(name)] = r
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("read kinds: %w", err)
	}
	for _, k := range reg.Kinds() {
		if old, ok := stored[k]; ok && old.identity != reg.Identity(k) {
			return nil, fmt.Errorf("kind %s: %w: its identity is stored as %t: restore it, or use a new name (a kind's identity never changes)", k, store.ErrVocabularyChanged, old.identity)
		}
		// Re-adding clears retired_at. parent is the latest extends, kept for a
		// kind the config drops later; the broader rows keep its history.
		if _, err := tx.ExecContext(ctx, `INSERT INTO term (name, namespace, type, origin, parent, identity, added_at, module_version, commit_sha, sha256, verified_by)
			VALUES (?, ?, ?, ?, nullif(?, ''), ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''))
			ON CONFLICT (name) DO UPDATE SET origin = excluded.origin, parent = excluded.parent, retired_at = NULL`,
			append([]any{string(k), namespaceOf(string(k)), termKind, origin(model.Core().Valid(k)), string(reg.Parent(k)), reg.Identity(k), now}, provenance(mods, string(k))...)...); err != nil {
			return nil, fmt.Errorf("kind %s: %w", k, err)
		}
	}
	var retired []model.KindDef
	for k, r := range stored {
		if reg.Valid(k) {
			continue
		}
		if r.origin == "core" {
			return nil, fmt.Errorf("kind %s: %w: the core module dropped it (a term only grows)", model.Clip(string(k)), store.ErrVocabularyChanged)
		}
		at := now
		if r.retired.Valid {
			at = r.retired.Time.UTC() // keep the first retirement time
		} else if _, err := tx.ExecContext(ctx, `UPDATE term SET retired_at = ? WHERE name = ?`, now, string(k)); err != nil {
			return nil, fmt.Errorf("retire kind %s: %w", k, err)
		}
		retired = append(retired, model.KindDef{Name: k, Parent: model.Kind(r.parent), Identity: r.identity, Retired: at})
	}
	slices.SortFunc(retired, func(a, b model.KindDef) int { return cmp.Compare(a.Name, b.Name) })
	return retired, nil
}

// storedPredicate is a relation or attribute row; a nil domain or range is
// any kind.
type storedPredicate struct {
	origin                     string
	relation                   bool
	typ, cardinality, conflict string
	domain, rng                []model.Kind
}

// syncPredicates returns the configured predicates the table holds, with
// their stored and booted domains and ranges merged.
func syncPredicates(ctx context.Context, tx *sql.Tx, reg *model.Registry, now time.Time, mods map[string]vocab.Module) ([]model.Predicate, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name, origin, type, coalesce(value_type, ''), cardinality, conflict, domain, range FROM term WHERE type <> ?`, termKind)
	if err != nil {
		return nil, fmt.Errorf("read predicates: %w", err)
	}
	stored := map[string]storedPredicate{}
	for rows.Next() {
		var name, termType string
		var p storedPredicate
		var dom, rng any
		if err := rows.Scan(&name, &p.origin, &termType, &p.typ, &p.cardinality, &p.conflict, &dom, &rng); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("read predicates: %w", err)
		}
		p.relation, p.domain, p.rng = termType == termRelation, kindList(dom), kindList(rng)
		stored[name] = p
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("read predicates: %w", err)
	}
	merged := map[string]model.Predicate{}
	for _, p := range reg.Predicates() {
		_, isCore := model.Core().Predicate(p.Name)
		out := p
		if old, ok := stored[p.Name]; ok {
			if old.relation != p.Relation || old.typ != typeName(p) || old.cardinality != p.Cardinality.String() || old.conflict != p.Conflict.String() {
				return nil, fmt.Errorf("predicate %s: %w: relation flag, type, cardinality or conflict policy differs from the stored shape: restore the shape, or use a new name (a term only grows)", p.Name, store.ErrVocabularyChanged)
			}
			var bad model.Kind
			if out.Domain, bad = mergeKinds(reg, old.domain, p.Domain); bad != "" {
				return nil, fmt.Errorf("predicate %s: %w: domain no longer covers %s: add it back to the domain of %s", p.Name, store.ErrVocabularyChanged, model.Clip(string(bad)), p.Name)
			}
			if out.Range, bad = mergeKinds(reg, old.rng, p.Range); bad != "" {
				return nil, fmt.Errorf("predicate %s: %w: range no longer covers %s: add it back to the range of %s", p.Name, store.ErrVocabularyChanged, model.Clip(string(bad)), p.Name)
			}
		}
		termType := termAttribute
		if p.Relation {
			termType = termRelation
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO term (name, namespace, type, origin, value_type, cardinality, conflict, domain, range, added_at, module_version, commit_sha, sha256, verified_by)
			VALUES (?, ?, ?, ?, nullif(?, ''), ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''))
			ON CONFLICT (name) DO UPDATE SET origin = excluded.origin, domain = excluded.domain, range = excluded.range`,
			append([]any{
				p.Name, namespaceOf(p.Name), termType, origin(isCore), typeName(p), p.Cardinality.String(), p.Conflict.String(),
				kindArg(out.Domain), kindArg(out.Range), now,
			}, provenance(mods, p.Name)...)...); err != nil {
			return nil, fmt.Errorf("predicate %s: %w", p.Name, err)
		}
		if !isCore {
			merged[p.Name] = out
		}
	}
	// A predicate the table holds and reg dropped (an adapter attribute) keeps
	// its shape for reading old facts; the core module never drops one.
	for name, old := range stored {
		if _, ok := reg.Predicate(name); ok {
			continue
		}
		if old.origin == "core" {
			return nil, fmt.Errorf("predicate %s: %w: the core module dropped it (a term only grows)", model.Clip(name), store.ErrVocabularyChanged)
		}
		vt, ok1 := modelv1alpha1.ValueType_value[old.typ]
		card, ok2 := modelv1alpha1.Cardinality_value[old.cardinality]
		conf, ok3 := modelv1alpha1.ConflictPolicy_value[old.conflict]
		if !ok1 && old.typ != "" || !ok2 || !ok3 {
			return nil, fmt.Errorf("predicate %s: stored shape (%q, %q, %q) names an unknown enum value", model.Clip(name), model.Clip(old.typ), model.Clip(old.cardinality), model.Clip(old.conflict))
		}
		merged[name] = model.Predicate{
			Name: name, Relation: old.relation, Domain: old.domain, Range: old.rng,
			Type: modelv1alpha1.ValueType(vt), Cardinality: modelv1alpha1.Cardinality(card), Conflict: modelv1alpha1.ConflictPolicy(conf),
		}
	}
	out := make([]model.Predicate, 0, len(merged))
	for _, n := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, merged[n])
	}
	return out, nil
}

// typeName is an attribute's value type, empty for a relation.
func typeName(p model.Predicate) string {
	if p.Relation {
		return ""
	}
	return p.Type.String()
}

// mergeKinds joins a stored domain or range with the booted one. It returns a
// stored kind the booted list no longer covers (the list narrowed), unless
// reg dropped that kind. A nil list is any kind and stays so when widened.
func mergeKinds(reg *model.Registry, stored, booted []model.Kind) ([]model.Kind, model.Kind) {
	switch {
	case stored == nil && booted == nil:
		return nil, ""
	case stored == nil:
		return nil, "any kind"
	case booted == nil:
		return nil, ""
	}
	for _, k := range stored {
		if reg.Valid(k) && !reg.InDomain(model.Predicate{Domain: booted}, k) {
			return nil, k
		}
	}
	out := slices.Concat(stored, booted)
	slices.Sort(out)
	return slices.Compact(out), ""
}

// kindArg is a domain or range as a SQL argument; nil is NULL.
func kindArg(ks []model.Kind) any {
	if ks == nil {
		return nil
	}
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return out
}

// kindList reads a VARCHAR[] column; NULL is nil (any kind).
func kindList(v any) []model.Kind {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]model.Kind, len(l))
	for i, k := range l {
		out[i] = model.Kind(fmt.Sprint(k))
	}
	return out
}
