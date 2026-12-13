package boot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

const stubNS = "com.example.stub"

func TestAssembleTakesTheModuleFromDescribeAndStoresItsSuggestionsProposed(t *testing.T) {
	w := newWorld(t, nil)
	w.env[moduleEnv] = stubNS
	r := w.assemble(t)
	defer r.Close()
	if !r.st.Graph().Vocabulary().Valid(stubNS + ":Thing") {
		t.Error("got the module's kind missing from the vocabulary")
	}
	if len(r.ActiveKinds["github-acme"]) == 0 {
		t.Error("got the source idle, want it run")
	}
	ms, err := r.st.Graph().Mappings(t.Context(), graph.MappingFilter{Status: graph.Proposed})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].ID != "github/thing-is-component" || ms[0].Author != "github" || ms[0].Subject != stubNS+":Thing" || ms[0].Object != "Component" {
		t.Fatalf("got %+v, want the suggestion proposed under the adapter's name", ms)
	}
}

// A module that defines core terms is refused, naming its source, and Bearing
// boots without that source.
func TestAssembleRefusesAModuleDefiningCoreTermsAndBootsWithoutItsSource(t *testing.T) {
	installCapture()
	w := newWorld(t, nil)
	w.env[moduleEnv] = vocab.CoreNamespace
	r := w.assemble(t)
	defer r.Close()
	if len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("got %v active, want the source idle", r.ActiveKinds["github-acme"])
	}
	if r.st.Graph().Vocabulary().Valid(model.Kind(vocab.CoreNamespace + ":Thing")) {
		t.Error("got the refused module's kind in the vocabulary")
	}
	got := logs.all()
	if !strings.Contains(got, "source github-acme: adapter github's module refused") || !strings.Contains(got, "may not define core terms") {
		t.Errorf("the log does not name the source and why:\n%s", got)
	}
}

// Names config may write come from the loaded modules, so a module with no
// kinds yet can still be aliased.
func TestNewNamesTakesItsNamespacesFromTheLoadedModules(t *testing.T) {
	w := newWorld(t, func(s *Settings) { s.Vocabulary.Aliases = map[string]string{"stubby": stubNS} })
	w.env[moduleEnv], w.env[bareEnv] = stubNS, "1"
	w.assemble(t).Close()
}

// twoAdapters is w with a second adapter, ghes, running the same stub (and so
// publishing the same module) for a source of its own.
func twoAdapters(t *testing.T, pins ...NamespacePin) *world {
	t.Helper()
	w := newWorld(t, func(s *Settings) {
		ghes := s.Adapters[0]
		ghes.Name = "ghes"
		b, err := os.ReadFile(ghes.Declaration)
		if err != nil {
			t.Fatal(err)
		}
		ghes.Declaration = filepath.Join(filepath.Dir(ghes.Declaration), "ghes.json")
		if err := os.WriteFile(ghes.Declaration, []byte(strings.Replace(string(b), `"name": "github"`, `"name": "ghes"`, 1)), 0o600); err != nil { //nolint:gosec // G703: a path under the test directory
			t.Fatal(err)
		}
		s.Adapters = append(s.Adapters, ghes)
		src, err := json.Marshal(map[string]any{
			"apiVersion": "bearing/v1alpha1", "kind": "Source", "metadata": map[string]any{"name": "ghes-acme"},
			"spec": map[string]any{"adapter": "ghes", "schedule": "PT1H", "settings": map[string]any{"org": "acme"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.Sources = append(s.Sources, src)
		s.Vocabulary.Namespaces = pins
	})
	w.env[moduleEnv] = stubNS
	return w
}

func TestASecondAdapterClaimingANamespaceIsRefusedAtBootUnlessPinned(t *testing.T) {
	installCapture()
	r := twoAdapters(t).assemble(t)
	idle := len(r.ActiveKinds["ghes-acme"]) == 0
	ran := len(r.ActiveKinds["github-acme"]) > 0
	r.Close()
	if !idle || !ran {
		t.Errorf("unpinned: got ghes idle %v and github running %v, want both", idle, ran)
	}
	if got := logs.all(); !strings.Contains(got, "source ghes-acme") || !strings.Contains(got, "adapter github claimed it first") {
		t.Errorf("the log does not name the refused source and the first claimant:\n%s", got)
	}
	r = twoAdapters(t, NamespacePin{Namespace: stubNS, Adapter: "ghes"}).assemble(t)
	defer r.Close()
	if len(r.ActiveKinds["ghes-acme"]) == 0 || len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("pinned to ghes: got %v, want ghes running and github idle", r.ActiveKinds)
	}
}
