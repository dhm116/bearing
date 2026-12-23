package github

import (
	"strings"
	"testing"

	"bearing.example/internal/fakes"
	"bearing.example/pkg/adapter"
)

// The adapter emits only terms of its own module, at the module's version:
// kinds, attributes, relations and snapshot scopes, from a sync and from
// every webhook of the story (ADR 13: adapters never emit core terms).
func TestSyncAndWebhooksEmitOnlyTheAdaptersOwnTerms(t *testing.T) {
	r := newRig(t)
	obs, _ := r.sync()
	for _, step := range fakes.Story() {
		if step.Apply == nil {
			continue
		}
		r.clock.Set(step.At)
		if err := step.Apply(r.org); err != nil {
			t.Fatal(err)
		}
		for _, d := range r.handleNew() {
			obs = append(obs, d...)
		}
	}
	terms := map[string]bool{}
	for _, tm := range Module().GetTerms() {
		terms[term(tm.GetName())] = true
	}
	own := func(where, name string) {
		if !terms[name] || !strings.HasPrefix(name, Namespace+":") {
			t.Errorf("%s: %q is not a term of the adapter's module", where, name)
		}
	}
	for _, o := range obs {
		d, key := o.GetData(), o.GetData().GetEntity().GetKey()
		if o.GetModuleVersion() != ModuleVersion {
			t.Errorf("%s: module_version %q, want %s", key, o.GetModuleVersion(), ModuleVersion)
		}
		own(key, d.GetEntity().GetKind())
		for name := range d.GetEntity().GetAttributes() {
			own(key, name)
		}
		for _, rel := range d.GetRelations() {
			own(key, rel.GetType())
		}
		for _, s := range d.GetSnapshots() {
			for _, p := range s.GetPredicates() {
				own(key, p)
			}
		}
	}
	desc, err := r.a.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m, err := adapter.ModuleOf("github", desc.Module)
	if err != nil || m.Namespace != Namespace || len(desc.Suggestions) == 0 {
		t.Fatalf("Describe published %v (%v) with %d suggestions, want the checked com.github module and its suggestions", desc.Module, err, len(desc.Suggestions))
	}
	for _, k := range desc.Emits {
		own("emits", string(k))
	}
}
