package openapi

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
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
// reach the operator as proposed mappings. Each id is its whole body (the
// full subject, predicate and object) at version 1, with a fixed
// justification, so a changed suggestion is a new id rather than an edit the
// store would refuse.
func (a *Adapter) Suggestions() []*adapterv1alpha1.MappingSuggestion {
	var out []*adapterv1alpha1.MappingSuggestion
	for _, sg := range a.m.pb.GetSpec().GetSuggestions() {
		pred := strings.ToLower(strings.TrimPrefix(sg.GetPredicate().String(), "MAPPING_PREDICATE_"))
		subject := a.m.ns + ":" + sg.GetTerm()
		out = append(out, &adapterv1alpha1.MappingSuggestion{
			Id: suggestionID(subject + " " + pred + " " + sg.GetObject()), Version: 1,
			Subject: subject, Predicate: pred, Object: sg.GetObject(),
			Justification: "suggested by the adapter mapping",
		})
	}
	return out
}

// suggestionID is body as a mapping id: lower case, each run of other
// characters one "-". One longer than 63 bytes keeps its first 54 and adds 8
// hex digits of body's sha256, so two that start alike stay apart.
func suggestionID(body string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(body) {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_'
		switch {
		case ok:
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	id := strings.TrimRight(b.String(), "-")
	if len(id) > 63 {
		sum := sha256.Sum256([]byte(body))
		id = strings.TrimRight(id[:54], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return id
}
