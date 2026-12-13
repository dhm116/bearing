package model_test

import (
	"os"
	"path/filepath"
	"testing"

	"bearing.example/adapters/authentik"
	"bearing.example/adapters/github"
	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
)

// The reference declarations validate against the vocabulary boot builds for
// their adapter: the core, and the module the adapter publishes.
func TestReferenceDeclarationsValidate(t *testing.T) {
	modules := map[string]*adapterv1alpha1.VocabularyModule{"github": github.Module(), "authentik": authentik.Module()}
	files, err := filepath.Glob("../../testdata/declarations/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("got %d declaration fixtures (%v), want some", len(files), err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			b, err := os.ReadFile(file) //nolint:gosec // a fixed test fixture
			if err != nil {
				t.Fatal(err)
			}
			d := &modelv1alpha1.AdapterDeclaration{}
			if err := model.DecodeJSON(b, d); err != nil {
				t.Fatal(err)
			}
			reg := model.Core()
			if pb := modules[d.GetName()]; pb != nil {
				m, err := adapter.ModuleOf(d.GetName(), pb)
				if err != nil {
					t.Fatal(err)
				}
				if reg, err = reg.WithModule(m); err != nil {
					t.Fatal(err)
				}
			}
			if err := model.ValidateDeclaration(reg, d); err != nil {
				t.Fatal(err)
			}
		})
	}
}
