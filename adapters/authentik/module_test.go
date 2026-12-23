package authentik_test

import (
	"strings"
	"testing"

	"bearing.example/adapters/authentik"
	"bearing.example/internal/fakes"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/adapter"
)

// The adapter emits only terms of its own module, at the module's version
// (ADR 13: adapters never emit core terms), and Describe publishes that
// module with its suggestions.
func TestSyncEmitsOnlyTheAdaptersOwnTerms(t *testing.T) {
	d := fakes.NewDirectory(t, fakes.NewOrg(testkit.NewClock(fakes.DirectorySyncAt)), fakes.DirectoryOptions{Token: canary})
	a := adapterFor(d.Client(), canary)
	obs, _ := syncAll(t, a, authentik.Config{APIURL: d.URL})
	terms := map[string]bool{}
	for _, tm := range authentik.Module().GetTerms() {
		terms[authentik.Namespace+":"+tm.GetName()] = true
	}
	own := func(where, name string) {
		if !terms[name] || !strings.HasPrefix(name, authentik.Namespace+":") {
			t.Errorf("%s: %q is not a term of the adapter's module", where, name)
		}
	}
	for _, o := range obs {
		dt, key := o.GetData(), o.GetData().GetEntity().GetKey()
		if o.GetModuleVersion() != authentik.ModuleVersion {
			t.Errorf("%s: module_version %q, want %s", key, o.GetModuleVersion(), authentik.ModuleVersion)
		}
		own(key, dt.GetEntity().GetKind())
		for name := range dt.GetEntity().GetAttributes() {
			own(key, name)
		}
		for _, r := range dt.GetRelations() {
			own(key, r.GetType())
		}
		for _, s := range dt.GetSnapshots() {
			for _, p := range s.GetPredicates() {
				own(key, p)
			}
		}
	}
	desc, err := a.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m, err := adapter.ModuleOf("authentik", desc.Module); err != nil || m.Namespace != authentik.Namespace || len(desc.Suggestions) == 0 {
		t.Fatalf("Describe published %v (%v) with %d suggestions, want the checked module and its suggestions", desc.Module, err, len(desc.Suggestions))
	}
	for _, k := range desc.Emits {
		own("emits", string(k))
	}
}
