package boot

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

// k8sService is an operator module in the com.acme namespace: a kind under
// Component with an attribute and a relation of its own.
const k8sService = `namespace: com.acme
version: 1.0.0
terms:
  - name: Service
    is: kind
    extends: Component
  - name: cluster_ip
    is: attribute
    type: string
    cardinality: one
    conflict: none
    domain: [com.acme:Service]
  - name: exposes
    is: relation
    cardinality: many
    conflict: none
    domain: [com.acme:Service]
    range: [Component]
`

// kindsSettings is settings with no files, and the operator module read from
// yaml, which Registry needs and Validate does not.
func kindsSettings() *Settings { return &Settings{} }

// registryOf is parse and Registry in one, for tests of what refuses.
func registryOf(s *Settings, yaml string) (*model.Registry, error) {
	m, err := vocab.ParseOperator([]byte(yaml))
	if err != nil {
		return nil, err
	}
	return s.Registry(&m)
}

func TestSettingsRegistryKeepsAnOperatorKindsIdentity(t *testing.T) {
	t.Parallel()
	for yaml, want := range map[string]bool{
		k8sService: false,
		strings.Replace(k8sService, "extends: Component", "extends: Component\n    identity: true", 1): true,
	} {
		reg, err := registryOf(kindsSettings(), yaml)
		if err != nil {
			t.Fatal(err)
		}
		if got := reg.Identity("com.acme:Service"); got != want {
			t.Errorf("got identity %v, want %v for\n%s", got, want, yaml)
		}
	}
}

func TestSettingsRegistryBuildsTheOperatorModulesTerms(t *testing.T) {
	t.Parallel()
	reg, err := registryOf(kindsSettings(), k8sService)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Valid("com.acme:Service") || !reg.IsA("com.acme:Service", model.KindComponent) {
		t.Fatalf("com.acme:Service is not a Component in %v", reg.Kinds())
	}
	if p, ok := reg.Predicate("com.acme:exposes"); !ok || !p.Relation || !reg.InDomain(p, "com.acme:Service") || reg.InDomain(p, model.KindTeam) {
		t.Errorf("com.acme:exposes = %+v, %v, want a relation with com.acme:Service in its domain", p, ok)
	}
	if p, ok := reg.Predicate("com.acme:cluster_ip"); !ok || p.Relation {
		t.Errorf("com.acme:cluster_ip = %+v, %v, want an attribute", p, ok)
	}
	if reg, _ := kindsSettings().Registry(nil); reg != model.Core() {
		t.Error("settings with no module should give the core registry itself")
	}
}

func TestSettingsRegistryRefusesWithTheCause(t *testing.T) {
	t.Parallel()
	edit := func(from, to string) string { return strings.Replace(k8sService, from, to, 1) }
	for _, tt := range []struct {
		name string
		yaml string
		want string
	}{
		{"a bare namespace", edit("namespace: com.acme", "namespace: k8s"), "reverse domain"},
		{"the core's namespace", edit("namespace: com.acme", "namespace: com.dougmccall.bearing.core"), "reserved"},
		{"a namespace ending in core", edit("namespace: com.acme", "namespace: com.acme.core"), "reserved"},
		{"an unknown short parent", edit("extends: Component", "extends: acme:Missing"), "unknown kind"},
		{"a parent in no loaded namespace", edit("extends: Component", "extends: vault:Policy"), `unknown namespace "vault"`},
		{"a missing parent", edit("extends: Component", "extends: Missing"), "unknown kind"},
		{"an own kind written bare", edit("extends: Component", "extends: Service"), "kind"},
		{"a relation without a range", edit("    range: [Component]\n", ""), "needs a range"},
		{"an attribute without a type", edit("    type: string\n", ""), "needs a type"},
		{"a name another term holds", edit("name: cluster_ip", "name: exposes"), "defined twice"},
		{"an unknown field", edit("extends:", "extend:"), "field extend"},
		{"a relation that extends", edit("    cardinality: many", "    extends: Component\n    cardinality: many"), "only a kind extends"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := registryOf(kindsSettings(), tt.yaml)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestSettingsRegistryAllowsAParentDefinedLater(t *testing.T) {
	t.Parallel()
	yaml := strings.Replace(k8sService, "terms:\n", "terms:\n  - name: Pod\n    is: kind\n    extends: com.acme:Service\n", 1)
	if _, err := registryOf(kindsSettings(), yaml); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsRegistryResolvesShortNamesAliasesAndCoreNames(t *testing.T) {
	t.Parallel()
	yaml := strings.NewReplacer("extends: Component", "extends: core:Component", "range: [Component]", "range: [core:Component, acme:Service, svc:Service]").Replace(k8sService) +
		"  - name: Pod\n    is: kind\n    extends: acme:Service\n"
	s := kindsSettings()
	s.Vocabulary.Aliases = map[string]string{"svc": "com.acme"}
	reg, err := registryOf(s, yaml)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Parent("com.acme:Pod"); got != "com.acme:Service" {
		t.Errorf("com.acme:Pod parent got %q, want com.acme:Service", got)
	}
	if p, _ := reg.Predicate("com.acme:exposes"); !slices.Equal(p.Range, []model.Kind{model.KindComponent, "com.acme:Service", "com.acme:Service"}) {
		t.Errorf("exposes range got %v, want [Component com.acme:Service com.acme:Service]", p.Range)
	}
	// An alias of a namespace not loaded yet waits for the adapters' modules
	// (Assemble refuses it if none loads it), so a name using it is unknown.
	s.Vocabulary.Aliases = map[string]string{"svc": "io.nowhere"}
	if _, err := registryOf(s, yaml); err == nil || !strings.Contains(err.Error(), `unknown namespace "svc"`) {
		t.Errorf("got %v, want svc unknown", err)
	}
}

func TestShortNameTurnedAmbiguousFailsNamingBothNamespaces(t *testing.T) {
	t.Parallel()
	// A pinned namespace is loaded, so its short name competes with the module's.
	s := &Settings{Adapters: []AdapterSettings{{Name: "kube"}}}
	s.Vocabulary.Namespaces = []NamespacePin{{Namespace: "com.example.acme", Adapter: "kube"}}
	yaml := strings.Replace(k8sService, "extends: Component", "extends: acme:Missing", 1)
	_, err := registryOf(s, yaml)
	if err == nil || !strings.Contains(err.Error(), "com.acme or com.example.acme") {
		t.Fatalf("got %v, want the short name acme refused, naming both namespaces", err)
	}
}

func TestSettingsValidateChecksTheVocabularyBlock(t *testing.T) {
	t.Parallel()
	with := func(block string) error {
		s, err := Parse([]byte(strings.Replace(goodSettings, `"sources"`, `"vocabulary": `+block+`, "sources"`, 1)))
		if err != nil {
			t.Fatal(err)
		}
		return s.Validate()
	}
	commit := strings.Repeat("a", 40)
	module := `{"operator_module": {"repo": "https://github.com/acme/vocab", "path": "acme.yaml", "commit": "` + commit + `", "file": "/etc/bearing/acme.yaml"}}`
	if err := with(module); err != nil {
		t.Fatalf("a pinned module: %v", err)
	}
	for _, tt := range []struct{ name, block, want string }{
		{"a branch", strings.Replace(module, commit, "main", 1), "full lower-case commit SHA"},
		{"a pin of an unknown adapter", `{"namespaces": [{"namespace": "com.acme", "adapter": "kube"}]}`, `adapter "kube" is not in adapters`},
		{"a pin of the core", `{"namespaces": [{"namespace": "com.acme.core", "adapter": "github"}]}`, "does not end in core"},
		{"a namespace pinned twice", `{"namespaces": [{"namespace": "com.acme", "adapter": "github"}, {"namespace": "com.acme", "adapter": "github"}]}`, "pinned twice"},
		{"an alias of core", `{"namespaces": [{"namespace": "com.acme", "adapter": "github"}], "aliases": {"core": "com.acme"}}`, "reserved"},
		{"an alias of nothing", `{"aliases": {"k8s": "com.acme"}}`, "not a loaded namespace"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := with(tt.block); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
	// With a module configured, half_life may name its kinds, which Validate has not read.
	s, err := Parse([]byte(strings.Replace(goodSettings, `"sources"`, `"vocabulary": `+module+`, "matching": {"half_life": {"com.acme:Service": "P30D"}}, "sources"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("half_life for the module's kind: %v", err)
	}
}

func decl(kinds ...*modelv1alpha1.KindDeclaration) *modelv1alpha1.AdapterDeclaration {
	return &modelv1alpha1.AdapterDeclaration{Name: "a", IssuerType: "a", Kinds: kinds}
}

func TestExtendDeclaredKeepsOneShapePerNameAcrossAdapters(t *testing.T) {
	t.Parallel()
	str, num := modelv1alpha1.ValueType_VALUE_TYPE_STRING, modelv1alpha1.ValueType_VALUE_TYPE_FLOAT
	one := modelv1alpha1.Cardinality_CARDINALITY_ONE
	mk := func(typ modelv1alpha1.ValueType) *modelv1alpha1.AdapterDeclaration {
		return decl(&modelv1alpha1.KindDeclaration{Kind: "Team", Fields: []*modelv1alpha1.FieldDeclaration{{Predicate: "zone", Type: typ, Cardinality: one}}})
	}
	s := &Settings{Adapters: []AdapterSettings{{Name: "a"}, {Name: "b"}}}
	for _, tt := range []struct {
		name string
		b    modelv1alpha1.ValueType
		want error
	}{
		{"the same shape", str, nil},
		{"another type", num, model.ErrShapeConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reg, err := extendDeclared(model.Core(), s, map[string]*modelv1alpha1.AdapterDeclaration{"a": mk(str), "b": mk(tt.b)})
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if tt.want != nil {
				return
			}
			if _, ok := reg.Predicate("zone"); !ok {
				t.Fatal("zone is not in the registry")
			}
		})
	}
	if reg, err := extendDeclared(model.Core(), s, nil); err != nil || reg != model.Core() {
		t.Errorf("no declared attributes: got %v, %v, want the core registry itself", reg, err)
	}
}

func TestExtendDeclaredSkipsAttributesUnderKindsTheRegistryLacks(t *testing.T) {
	t.Parallel()
	zone := func(kind string, typ modelv1alpha1.ValueType) *modelv1alpha1.AdapterDeclaration {
		return decl(&modelv1alpha1.KindDeclaration{Kind: kind, Optional: kind != "Team", Fields: []*modelv1alpha1.FieldDeclaration{
			{Predicate: "zone", Type: typ, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE},
		}})
	}
	s := &Settings{Adapters: []AdapterSettings{{Name: "a"}, {Name: "b"}}}
	// a's zone is a float under an inactive kind; it must not clash with b's string.
	reg, err := extendDeclared(model.Core(), s, map[string]*modelv1alpha1.AdapterDeclaration{
		"a": zone("com.acme:Service", modelv1alpha1.ValueType_VALUE_TYPE_FLOAT),
		"b": zone("Team", modelv1alpha1.ValueType_VALUE_TYPE_STRING),
	})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := reg.Predicate("zone"); !ok || p.Type != modelv1alpha1.ValueType_VALUE_TYPE_STRING {
		t.Errorf("zone = %+v, %v, want b's string", p, ok)
	}
}

type noRegistryStore struct{ store.Store }

func TestGiveRegistryRefusesAStoreThatCannotTakeAVocabularyBeyondCore(t *testing.T) {
	t.Parallel()
	reg, err := registryOf(kindsSettings(), k8sService)
	if err != nil {
		t.Fatal(err)
	}
	if err := giveRegistry(noRegistryStore{}, reg); err == nil || !strings.Contains(err.Error(), "cannot take a vocabulary") {
		t.Errorf("got %v, want a refusal", err)
	}
	if err := giveRegistry(noRegistryStore{}, model.Core()); err != nil {
		t.Errorf("core registry: got %v, want nil", err)
	}
}

// writeDecl rewrites the world's declaration (the github one) through mod.
func writeDecl(t *testing.T, w *world, mod func(*modelv1alpha1.AdapterDeclaration)) {
	t.Helper()
	b, err := os.ReadFile(w.settings.Adapters[0].Declaration)
	if err != nil {
		t.Fatal(err)
	}
	d := &modelv1alpha1.AdapterDeclaration{}
	if err := model.DecodeJSON(b, d); err != nil {
		t.Fatal(err)
	}
	mod(d)
	out, err := model.EncodeJSON(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.settings.Adapters[0].Declaration, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// svcDecl adds com.acme:Service to the world's declaration.
func svcDecl(optional bool) func(*modelv1alpha1.AdapterDeclaration) {
	return func(d *modelv1alpha1.AdapterDeclaration) {
		d.Kinds = append(d.Kinds, &modelv1alpha1.KindDeclaration{Kind: "com.acme:Service", Optional: optional})
	}
}

func TestAssembleComputesActiveKindsPerSource(t *testing.T) {
	t.Parallel()
	svc := svcDecl
	base := []model.Kind{"Repository", "Team", "Person"}
	for _, tt := range []struct {
		name    string
		edit    func(*modelv1alpha1.AdapterDeclaration)
		module  string
		want    []model.Kind
		wantErr string
		ran     bool
	}{
		{"core kinds only", func(*modelv1alpha1.AdapterDeclaration) {}, "", base, "", true},
		{"a required kind that is not enabled", svc(false), "", nil, `"com.acme:Service" is not a registered kind: define it in the operator module`, false},
		{"an optional kind that is not enabled", svc(true), "", base, "", true},
		{"an optional kind that is enabled", svc(true), k8sService, append(slices.Clone(base), "com.acme:Service"), "", true},
		{"a required kind that is enabled", svc(false), k8sService, append(slices.Clone(base), "com.acme:Service"), "", true},
		{"no active kinds", func(d *modelv1alpha1.AdapterDeclaration) {
			d.Kinds = []*modelv1alpha1.KindDeclaration{{Kind: "com.acme:Service", Optional: true}}
		}, "", []model.Kind{}, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, nil)
			if tt.module != "" {
				w.useOperator(t, tt.module)
			}
			writeDecl(t, w, tt.edit)
			r, err := Assemble(t.Context(), w.settings, w.boot(nil))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got %v, want an error containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			got, ok := r.ActiveKinds["github-acme"]
			if !ok || !slices.Equal(got, tt.want) {
				t.Errorf("active kinds got %v (present %v), want %v", got, ok, tt.want)
			}
			if has := r.srv.HasSource("github-acme"); has != tt.ran {
				t.Errorf("source is synced: got %v, want %v", has, tt.ran)
			}
			// The world's source has a webhook_secret, so a route exists only if it runs.
			if has := r.listen.Webhooks != nil; has != tt.ran {
				t.Errorf("source gets a webhook route: got %v, want %v", has, tt.ran)
			}
		})
	}
}

func TestCheckEmitsRefusesAKindTheDeclarationLacks(t *testing.T) {
	t.Parallel()
	d := decl(&modelv1alpha1.KindDeclaration{Kind: "Team"})
	if err := checkEmits("s", []model.Kind{"Team", "Person"}, d); err == nil || !strings.Contains(err.Error(), `emits "Person"`) {
		t.Errorf("got %v, want a refusal naming Person", err)
	}
	if err := checkEmits("s", []model.Kind{"Team"}, d); err != nil {
		t.Errorf("got %v, want nil", err)
	}
}

// A vocabulary the stored one forbids stops the start with the store's
// message; the same kinds on the next start do not.
func TestAssembleRefusesAVocabularyThatChangesAStoredKind(t *testing.T) {
	t.Parallel()
	url := "duckdb://" + filepath.Join(t.TempDir(), "bearing.duckdb")
	// The source's adapter declares com.acme:Service, optional, in every boot.
	boot := func(module string) (active []model.Kind, err error) {
		w := newWorld(t, func(s *Settings) { s.Store.URL = url })
		if module != "" {
			w.useOperator(t, module)
		}
		writeDecl(t, w, svcDecl(true))
		r, err := Assemble(t.Context(), w.settings, w.boot(nil))
		if err == nil {
			active = r.ActiveKinds["github-acme"]
			r.Close()
		}
		return active, err
	}
	active, err := boot(k8sService)
	if err != nil || !slices.Contains(active, "com.acme:Service") {
		t.Fatalf("first boot: got %v, %v, want com.acme:Service active", active, err)
	}
	if _, err := boot(k8sService); err != nil {
		t.Fatalf("the same vocabulary again: got %v, want a start", err)
	}
	_, err = boot(strings.Replace(k8sService, "cardinality: one\n    conflict: none", "cardinality: many\n    conflict: set", 1))
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "cluster_ip") {
		t.Fatalf("got %v, want a refusal naming cluster_ip", err)
	}
	// A new parent is not a change of shape: extends is a dated broader (ADR 13).
	if _, err := boot(strings.Replace(k8sService, "extends: Component", "extends: Repository", 1)); err != nil {
		t.Fatalf("a new parent: got %v, want a start", err)
	}
	// Without the kind the start succeeds and the retired kind is not active.
	active, err = boot("")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(active, "com.acme:Service") {
		t.Errorf("active kinds %v hold the retired com.acme:Service", active)
	}
}
