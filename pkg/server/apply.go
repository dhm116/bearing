package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

var _ Applier = StoreApplier{}

// StoreApplier is the Applier the server runs: it validates every
// observation and ingests the page into Store in one transaction.
type StoreApplier struct {
	Store graph.Graph
	// Registry is the vocabulary to validate against; nil means model.Core().
	Registry *model.Registry
	// Authority maps a source to its vouching for linked keys
	// (model.LinkAuthority, with the operator's overrides); a source not
	// listed vouches for none.
	Authority map[string]func(model.Key) bool
	// Active is Config.Active (see there: with a non-nil map an unlisted
	// source keeps nothing). Observations of other kinds are dropped and
	// counted, never refused.
	Active map[string][]model.Kind
	// Modules maps a source to the module its adapter published in Describe
	// at boot (ADR 13). A listed source's observations name only that
	// module's namespace, and its version as module_version. An unlisted
	// source (Kubernetes, until it publishes a module) may name core and
	// operator terms, but no listed source's namespace.
	Modules map[string]vocab.Module
}

// Apply implements Applier. An invalid observation fails the whole page, as a
// failed write does, so the page is retried and then dead-lettered.
func (a StoreApplier) Apply(ctx context.Context, source string, obs []*eventv1alpha1.Observation, done Completion) error {
	active := a.Active[source]
	if a.Active != nil && len(active) == 0 {
		// Idle, or no longer configured (its pages are still on the log): the
		// read registry still holds retired kinds, so nothing may reach validation.
		return nil
	}
	// The host dropped these already; this covers events already on the log.
	obs = adapter.DropInactive(ctx, a.Registry, source, obs, active)
	m, published := a.Modules[source]
	for i, o := range obs {
		if err := model.ValidateObservation(a.Registry, o); err != nil {
			return fmt.Errorf("observation %d: %w", i+1, err)
		}
		if err := a.inModule(o, m, published); err != nil {
			return fmt.Errorf("observation %d: %w", i+1, err)
		}
	}
	_, err := a.Store.Ingest(ctx, graph.IngestRequest{
		Source: source, Observations: obs, Authoritative: a.Authority[source],
		Complete: done.Kinds, SyncStarted: done.Started, Active: active,
	})
	return err
}

// ErrOutsideModule matches an observation that names a term outside its
// adapter's module, or another module version than its adapter published.
var ErrOutsideModule = errors.New("outside the adapter's module")

// inModule refuses an observation that names a module version other than m's,
// or a term outside m's namespace; without a module (published false), a term
// in an adapter's namespace. A snapshot's "*" names no term.
func (a StoreApplier) inModule(o *eventv1alpha1.Observation, m vocab.Module, published bool) error {
	if published && o.GetModuleVersion() != m.Version {
		return fmt.Errorf("%w: module_version %q is not %s, the version its adapter published", ErrOutsideModule, model.Clip(o.GetModuleVersion()), m.Version)
	}
	d := o.GetData()
	names := []string{d.GetEntity().GetKind()}
	for n := range d.GetEntity().GetAttributes() {
		names = append(names, n)
	}
	for _, c := range d.GetAttributeClaims() {
		names = append(names, c.GetPredicate())
	}
	for _, r := range d.GetRelations() {
		names = append(names, r.GetType())
	}
	for _, sc := range d.GetSnapshots() {
		for _, p := range sc.GetPredicates() {
			if p != "*" {
				names = append(names, p)
			}
		}
	}
	for _, n := range names {
		ns, _, namespaced := strings.Cut(n, ":")
		switch {
		case published && (!namespaced || ns != m.Namespace):
			return fmt.Errorf("%w: %q is not a term of %s, the adapter's namespace", ErrOutsideModule, model.Clip(n), m.Namespace)
		case !published && namespaced && a.adapterNamespace(ns):
			return fmt.Errorf("%w: %q is a term of another adapter's namespace", ErrOutsideModule, model.Clip(n))
		}
	}
	return nil
}

func (a StoreApplier) adapterNamespace(ns string) bool {
	for _, m := range a.Modules {
		if m.Namespace == ns {
			return true
		}
	}
	return false
}
