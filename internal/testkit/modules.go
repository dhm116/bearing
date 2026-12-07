package testkit

import (
	"slices"
	"strings"

	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// ModulesOf returns a module for each non-core namespace reg's kinds and
// predicates use, so a test that builds a registry can record where its
// terms came from, as the store requires of every namespace. Each module's
// version is "test" and has no source.
func ModulesOf(reg *model.Registry) []vocab.Module {
	seen := map[string]bool{}
	var out []vocab.Module
	add := func(name string) {
		if ns, _, ok := strings.Cut(name, ":"); ok && !seen[ns] {
			seen[ns] = true
			out = append(out, vocab.Module{Namespace: ns, Version: "test"})
		}
	}
	for _, k := range reg.Kinds() {
		add(string(k))
	}
	for _, p := range reg.Predicates() {
		add(p.Name)
	}
	slices.SortFunc(out, func(a, b vocab.Module) int { return strings.Compare(a.Namespace, b.Namespace) })
	return out
}
