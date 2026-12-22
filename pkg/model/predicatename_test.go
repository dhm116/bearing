package model

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

func TestValidPredicateNameTakesCoreAndModuleNamesOnly(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"owned_by":                             true,
		"com.github:member_of":                 true,
		"io.k8s:labels":                        true,
		"k8s:labels":                           false, // a short name is config's, never stored
		"com.dougmccall.bearing.core:owned_by": false, // core terms are stored bare
		"com.acme.core:owned_by":               false, // would read as core:
		"com.github:Member":                    false,
		"com.github:":                          false,
		"com.github:a:b":                       false,
		"Owned_by":                             false,
		"":                                     false,
	} {
		if got := ValidPredicateName(name); got != want {
			t.Errorf("ValidPredicateName(%q) = %v, want %v", name, got, want)
		}
	}
}

// A module's namespaced attribute and relation names validate on the host:
// in an entity's attributes, an attribute claim, a snapshot and a
// declaration, through one rule.
func TestNamespacedPredicateNamesValidateOnTheHost(t *testing.T) {
	t.Parallel()
	const kind = "com.github:Team"
	reg, err := Core().Extend([]KindDef{{Name: kind}}, []Predicate{
		{Name: "com.github:slug", Type: tString, Cardinality: one, Conflict: noneC, Domain: []Kind{kind}},
		{Name: "com.github:member_of", Relation: true, Cardinality: many, Conflict: noneC, Range: []Kind{kind}},
	})
	if err != nil {
		t.Fatal(err)
	}
	o := NewObservation("adapter/github", time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC), &modelv1alpha1.ObservationData{
		Entity: &modelv1alpha1.Entity{Kind: kind, Key: "github:team/acme/payments", Attributes: map[string]*structpb.Value{
			"com.github:slug": structpb.NewStringValue("payments"),
			"com.github:url":  structpb.NewStringValue("https://example.test"), // unregistered: a declaration gives its shape
		}},
		AttributeClaims: []*modelv1alpha1.AttributeClaim{{Predicate: "com.github:topic", Value: structpb.NewStringValue("x")}},
		Relations:       []*modelv1alpha1.Relation{{Type: "com.github:member_of", End: &modelv1alpha1.Relation_From{From: "github:user/ada"}}},
		Snapshots: []*modelv1alpha1.SnapshotScope{{
			Direction: modelv1alpha1.Direction_DIRECTION_IN, Predicates: []string{"com.github:member_of"},
		}},
	})
	if err := ValidateObservation(reg, o); err != nil {
		t.Fatalf("got %v, want the namespaced names to validate", err)
	}
	d := &modelv1alpha1.AdapterDeclaration{Name: "github", IssuerType: "github", Kinds: []*modelv1alpha1.KindDeclaration{{
		Kind: kind,
		Keys: []*modelv1alpha1.KeyTypeDeclaration{{KeyType: "team", Class: modelv1alpha1.KeyClass_KEY_CLASS_ID}},
		Fields: []*modelv1alpha1.FieldDeclaration{
			{Predicate: "com.github:slug"},
			{Predicate: "com.github:url", Type: tString, Cardinality: one},
		},
	}}}
	if err := ValidateDeclaration(reg, d); err != nil {
		t.Fatalf("got %v, want the declaration's namespaced fields to validate", err)
	}
	d.Kinds[0].Fields = append(d.Kinds[0].Fields, &modelv1alpha1.FieldDeclaration{Predicate: "com.acme.core:url", Type: tString, Cardinality: one})
	wantCode(t, ValidateDeclaration(reg, d), codeMalformed)
}
