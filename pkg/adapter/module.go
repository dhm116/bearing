package adapter

import (
	"strings"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

// Term is one term of an adapter's module (ADR 13), and the core term it
// suggests it maps onto: broader for a kind, exact_match for a predicate.
// An empty Core suggests nothing.
type Term struct {
	*adapterv1alpha1.VocabularyTerm
	Core string
}

// Kind is a kind of the module named name.
func Kind(name, core string) Term {
	return Term{&adapterv1alpha1.VocabularyTerm{Name: name, Type: modelv1alpha1.TermType_TERM_TYPE_KIND}, core}
}

// Attribute is an attribute of the module, of the kinds domain names by full
// name. Its shape must be the core term's for the suggestion to be accepted.
func Attribute(name string, vt modelv1alpha1.ValueType, card modelv1alpha1.Cardinality, conflict modelv1alpha1.ConflictPolicy, domain []string, core string) Term {
	return Term{&adapterv1alpha1.VocabularyTerm{
		Name: name, Type: modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE, ValueType: vt, Cardinality: card, Conflict: conflict, Domain: domain,
	}, core}
}

// Relation is a relation of the module, from the kinds domain to the kinds
// rng, by full name.
func Relation(name string, card modelv1alpha1.Cardinality, conflict modelv1alpha1.ConflictPolicy, domain, rng []string, core string) Term {
	return Term{&adapterv1alpha1.VocabularyTerm{
		Name: name, Type: modelv1alpha1.TermType_TERM_TYPE_RELATION, Cardinality: card, Conflict: conflict, Domain: domain, Range: rng,
	}, core}
}

// Module is the module an adapter publishes in Describe, in namespace ns at
// version, and the suggestions its terms carry: each "<term>-is-<core>",
// lower case, at version 1.
func Module(ns, version string, terms ...Term) (*adapterv1alpha1.VocabularyModule, []*adapterv1alpha1.MappingSuggestion) {
	m := &adapterv1alpha1.VocabularyModule{Namespace: ns, Version: version}
	var sgs []*adapterv1alpha1.MappingSuggestion
	for _, t := range terms {
		m.Terms = append(m.Terms, t.VocabularyTerm)
		if t.Core == "" {
			continue
		}
		pred := "exact_match"
		if t.GetType() == modelv1alpha1.TermType_TERM_TYPE_KIND {
			pred = "broader"
		}
		sgs = append(sgs, &adapterv1alpha1.MappingSuggestion{
			Id: strings.ToLower(t.GetName() + "-is-" + t.Core), Version: 1, Subject: ns + ":" + t.GetName(), Predicate: pred, Object: t.Core,
			Justification: "the " + ns + " term means the core's " + t.Core,
		})
	}
	return m, sgs
}
