package vocab

import (
	"strings"
	"testing"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

func TestModuleCheckRefusesCoreTermsAndMalformedTerms(t *testing.T) {
	t.Parallel()
	kind := Term{Name: "Repository", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}
	attr := Term{
		Name: "topics", Type: modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE, ValueType: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}
	rel := attr
	rel.Name, rel.Type, rel.ValueType = "member_of", modelv1alpha1.TermType_TERM_TYPE_RELATION, 0
	mod := func(ns string, terms ...Term) Module { return Module{Namespace: ns, Version: "0.1.0", Terms: terms} }
	with := func(t Term, f func(*Term)) Term { f(&t); return t }
	if err := mod("com.github", kind, attr, rel).Check(); err != nil {
		t.Fatalf("a good module: got %v", err)
	}
	for _, tt := range []struct {
		name string
		m    Module
		want string
	}{
		{"the core namespace", mod(CoreNamespace, kind), "may not define core terms"},
		{"a namespace ending in core", mod("com.github.core", kind), "may not define core terms"},
		{"a short namespace", mod("github", kind), "reverse domain"},
		{"no version", Module{Namespace: "com.github"}, "version is required"},
		{"a name with a namespace", mod("com.github", with(kind, func(t *Term) { t.Name = "core:Team" })), "capital letter"},
		{"a term twice", mod("com.github", kind, kind), "defined twice"},
		{"a kind with a shape", mod("com.github", with(kind, func(t *Term) { t.Cardinality = attr.Cardinality })), "a kind has no type"},
		{"a kind with identity", mod("com.github", with(kind, func(t *Term) { t.Identity = true })), "set identity"},
		{"an attribute without a type", mod("com.github", with(attr, func(t *Term) { t.ValueType = 0 })), "needs a value type"},
		{"a relation with a type", mod("com.github", with(rel, func(t *Term) { t.ValueType = attr.ValueType })), "needs a value type"},
		{"no conflict policy", mod("com.github", with(rel, func(t *Term) { t.Conflict = 0 })), "conflict policy"},
		{"no term type", mod("com.github", with(kind, func(t *Term) { t.Type = 0 })), "type must be"},
		{"a source with a moving ref", Module{Namespace: "com.github", Version: "1", Source: Source{Repo: "https://example.test/r", Path: "m.yaml", Commit: "main"}}, "full lower-case commit SHA"},
		{"a source with userinfo", Module{Namespace: "com.github", Version: "1", Source: Source{Repo: "https://" + "u:p" + "@example.test/r", Path: "m.yaml", Commit: strings.Repeat("a", 40)}}, "never a password"},
		{"a long namespace", mod(strings.Repeat("a.", 127)+"io", kind), "reverse domain"},
		{"a long name", mod("com.github", with(kind, func(t *Term) { t.Name = "R" + strings.Repeat("e", 64) })), "at most 64 bytes"},
		{"a long domain", mod("com.github", with(attr, func(t *Term) { t.Domain = make([]string, 65) })), "at most 64 kinds"},
	} {
		if err := tt.m.Check(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error containing %q", tt.name, err, tt.want)
		}
	}
}
