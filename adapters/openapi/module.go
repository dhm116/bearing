package openapi

import (
	"slices"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

// Module returns the vocabulary module the mapping publishes (ADR 13): a term
// for each kind, listed field and reference, in the mapping's own namespace.
// It never holds a core term, and a kind with several routes is one term.
func (a *Adapter) Module() *adapterv1alpha1.VocabularyModule {
	m := a.m
	mod := &adapterv1alpha1.VocabularyModule{Namespace: m.ns, Version: m.version}
	attrs := map[string]*adapterv1alpha1.VocabularyTerm{}
	rels := map[string]*adapterv1alpha1.VocabularyTerm{}
	for _, k := range m.kinds {
		mod.Terms = append(mod.Terms, &adapterv1alpha1.VocabularyTerm{Name: k.name, Type: modelv1alpha1.TermType_TERM_TYPE_KIND})
		for _, f := range k.fields {
			t := attrs[f.name]
			if t == nil {
				t = &adapterv1alpha1.VocabularyTerm{
					Name: f.name, Type: modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE,
					ValueType: f.vtype, Cardinality: f.card, Conflict: f.policy,
				}
				attrs[f.name] = t
			}
			t.Domain = append(t.Domain, k.full)
		}
		for _, r := range k.refs {
			t := rels[r.name]
			if t == nil {
				t = &adapterv1alpha1.VocabularyTerm{
					Name: r.name, Type: modelv1alpha1.TermType_TERM_TYPE_RELATION,
					Cardinality: r.card, Conflict: r.policy,
				}
				rels[r.name] = t
			}
			t.Domain = append(t.Domain, k.full)
			if !slices.Contains(t.Range, r.target.full) {
				t.Range = append(t.Range, r.target.full)
			}
		}
	}
	for _, set := range []map[string]*adapterv1alpha1.VocabularyTerm{attrs, rels} {
		names := make([]string, 0, len(set))
		for n := range set {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, n := range names {
			slices.Sort(set[n].Domain)
			slices.Sort(set[n].Range)
			mod.Terms = append(mod.Terms, set[n])
		}
	}
	return mod
}

// Suggestions returns the ADR 13 mappings the adapter mapping proposes, which
// reach the operator as proposed mappings.
func (a *Adapter) Suggestions() []*configv1alpha1.Suggestion {
	return slices.Clone(a.m.pb.GetSpec().GetSuggestions())
}
