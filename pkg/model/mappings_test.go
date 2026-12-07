package model_test

import (
	"slices"
	"testing"

	"bearing.example/pkg/model"
)

func TestWithMappingsSetsParentsAndLeavesOutACycle(t *testing.T) {
	t.Parallel()
	reg, err := model.Core().Extend([]model.KindDef{{Name: "io.k8s:Namespace"}, {Name: "com.acme:Stage", Parent: model.KindEnvironment}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := reg.WithMappings(map[model.Kind]model.Kind{
		"com.acme:Stage":   "io.k8s:Namespace", // replaces the Stage's parent
		"io.k8s:Namespace": "com.acme:Stage",   // then would close a cycle: left out
		"io.k8s:Unknown":   model.KindComponent,
	}, map[string]string{"ns_region": "region"})
	if m.Parent("com.acme:Stage") != "io.k8s:Namespace" || m.Parent("io.k8s:Namespace") != "" {
		t.Errorf("got parents %q and %q, want the Stage under the Namespace, and no cycle", m.Parent("com.acme:Stage"), m.Parent("io.k8s:Namespace"))
	}
	if m.Valid("io.k8s:Unknown") {
		t.Error("got a kind the registry lacks added by a mapping")
	}
	if got := m.Descendants("io.k8s:Namespace"); !slices.Contains(got, "com.acme:Stage") {
		t.Errorf("got descendants %v, want the Stage", got)
	}
	if got := m.Matching("region"); !slices.Equal(got, []string{"ns_region", "region"}) {
		t.Errorf("got %v, want region and its exact_match", got)
	}
	if reg.Parent("com.acme:Stage") != model.KindEnvironment || len(reg.Matching("region")) != 1 {
		t.Error("got the original registry changed")
	}
}
