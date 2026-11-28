package openapi

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
)

const loadHead = `apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata:
  name: t
spec:
  namespace: io.test.load
  version: 0.1.0
  key_namespace: t
`

const loadKind = `  kinds:
    - name: Thing
      routes:
        - path: /things
      key:
        key_type: thing
        parts:
          - field: id
`

func TestParseMappingRefusesWhatTheDescriptorDoesNotAllowWithFileAndLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, yaml string
		line       int
		msg        string
	}{
		{"an unknown field", loadHead + loadKind + "      fields:\n        - path: id\n          colour: red\n", 19, `unknown field "colour" in Field`},
		{"an unknown top-level field", "bogus: 1\n" + loadHead, 1, `unknown field "bogus"`},
		{"a number where text goes", strings.Replace(loadHead, "0.1.0", "1.5", 1) + loadKind, 7, "version wants text"},
		{"text where a number goes", loadHead + strings.Replace(loadKind, "- path: /things", "- path: /things\n          paging:\n            size: many", 1), 14, "wants a whole number"},
		{"a list where a field goes", loadHead + loadKind + "      fields: name\n", 17, "fields wants a list"},
		{"a mapping where text goes", strings.Replace(loadHead, "key_namespace: t", "key_namespace: {a: b}", 1) + loadKind, 8, "wants a single value"},
		{"a value that is not a method", loadHead + strings.Replace(loadKind, "- path: /things", "- method: delete\n          path: /things", 1), 12, "is not one of get, query, post"},
		{"a field set twice", loadHead + "  version: 0.2.0\n" + loadKind, 9, "set twice"},
		{"an anchored list", loadHead + strings.Replace(loadKind, "  kinds:", "  kinds: &f", 1), 9, "anchors and aliases"},
		{"an anchored map key", strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels:\n    &k a: b\n", 1) + loadKind, 6, "no anchor"},
		{"an anchored key", strings.Replace(loadHead, "  version:", "  &x version:", 1) + loadKind, 7, "plain text, with no anchor"},
		{"an alias", strings.Replace(loadHead, "key_namespace: t", "key_namespace: &x t", 1) + loadKind, 8, "anchors and aliases"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseMapping("m.yaml", []byte(c.yaml))
			var le *LoadError
			if !errors.As(err, &le) {
				t.Fatalf("ParseMapping error = %v, want a *LoadError", err)
			}
			if le.File != "m.yaml" || le.Line != c.line || !strings.Contains(le.Msg, c.msg) {
				t.Errorf("error = %v\nwant m.yaml, line %d, %q", err, c.line, c.msg)
			}
			if want := "m.yaml:" + itoa(c.line) + ":"; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("error text %q does not start with %q", err, want)
			}
		})
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestParseMappingReadsBothNameFormsAndShortEnumNames(t *testing.T) {
	t.Parallel()
	in := loadHead + strings.Replace(loadKind, "- path: /things", "- method: Query\n          path: /things\n          paging: {style: LINK_HEADER}", 1)
	m, err := ParseMapping("m.yaml", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	r := m.GetSpec().GetKinds()[0].GetRoutes()[0]
	if m.GetApiVersion() != "bearing/v1alpha1" || m.GetSpec().GetKeyNamespace() != "t" ||
		r.GetMethod() != configv1alpha1.HttpMethod_HTTP_METHOD_QUERY || r.GetPaging().GetStyle() != configv1alpha1.PagingStyle_PAGING_STYLE_LINK_HEADER {
		t.Errorf("parsed %v, want camelCase apiVersion, snake_case key_namespace, method QUERY and Link paging", m)
	}
}

func TestParseMappingRefusesAFileThatIsNotOneDocument(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"empty":         "",
		"two documents": loadHead + loadKind + "---\n" + loadHead,
		"not YAML":      "a: [",
		"too large":     "# " + strings.Repeat("x", maxMappingBytes) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseMapping("m.yaml", []byte(in)); err == nil || !strings.Contains(err.Error(), "m.yaml") {
				t.Errorf("ParseMapping(%s) error = %v, want one naming m.yaml", name, err)
			}
		})
	}
}

func TestCompileRefusesAMappingThatCouldEmitACoreTermOrCannotWork(t *testing.T) {
	t.Parallel()
	good := loadHead + loadKind
	for _, c := range []struct{ name, yaml, want string }{
		{"the core namespace", strings.Replace(good, "io.test.load", "com.dougmccall.bearing.core", 1), "never the core's"},
		{"a namespace ending in core", strings.Replace(good, "io.test.load", "io.acme.core", 1), "never the core's"},
		{"a bare namespace", strings.Replace(good, "io.test.load", "k8s", 1), "reverse domain"},
		{"a kind with a colon", strings.Replace(good, "name: Thing", "name: core:Thing", 1), "must start with a capital"},
		{"a POST with no reason", strings.Replace(good, "- path: /things", "- method: post\n          path: /things", 1), "needs a reason"},
		{"a POST whose reason is TODO", strings.Replace(good, "- path: /things", "- method: post\n          reason: TODO\n          path: /things", 1), "needs a reason"},
		{"a path with a query", strings.Replace(good, "/things", "/things?x=1", 1), "no query"},
		{"a path that climbs", strings.Replace(good, "/things", "/things/../x", 1), "dot segments"},
		{"a parameter nobody sets", strings.Replace(good, "/things", "/things/{id}", 1), "has no param"},
		{"a key with two sources", strings.Replace(good, "- field: id", "- field: id\n            value: x", 1), "exactly one"},
		{"a reference to nothing", good + "      references:\n        - name: owner\n          field: o\n          target_kind: Nope\n", "not a kind of this mapping"},
		{"a guessed reference whose key is not a field", good + "      references:\n        - name: owner\n          field: o\n          style: guessed\n          target_kind: Cfg\n    - name: Cfg\n      routes: [{path: /c}]\n      key: {key_type: cfg, parts: [{config: id}]}\n", "key is one field"},
		{"a guessed reference to a key of two parts", strings.Replace(good, "- field: id", "- field: id\n          - field: ns", 1) + "      references:\n        - name: owner\n          field: o\n          style: guessed\n          target_kind: Thing\n", "key is one field"},
		{"a name with a shape twice", good + "      fields:\n        - path: a\n          name: x\n        - path: b\n          name: x\n", "listed twice"},
		{"a suggestion for nothing", good + "  suggestions:\n    - term: Nope\n      predicate: broader\n      object: Component\n", "not a term of this mapping"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pb, err := ParseMapping("m.yaml", []byte(c.yaml))
			if err != nil {
				t.Fatalf("ParseMapping: %v", err)
			}
			if _, err := compile("m.yaml", pb); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("compile error = %v, want one containing %q", err, c.want)
			}
		})
	}
}

func TestParsePathHandlesEscapedDotsAndLists(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   string
		want []seg
		bad  bool
	}{
		{in: "metadata.labels.team", want: []seg{{"metadata", false}, {"labels", false}, {"team", false}}},
		{in: `metadata.annotations.github\.com/project-slug`, want: []seg{{"metadata", false}, {"annotations", false}, {"github.com/project-slug", false}}},
		{in: "spec.containers[].image", want: []seg{{"spec", false}, {"containers", true}, {"image", false}}},
		{in: "tags[]", want: []seg{{"tags", true}}},
		{in: "", bad: true},
		{in: "a..b", bad: true},
		{in: ".a", bad: true},
		{in: "a.", bad: true},
		{in: "a[", bad: true},
		{in: "a[]b", bad: true},
		{in: `a\x`, bad: true},
	} {
		got, err := parsePath(c.in)
		if (err != nil) != c.bad {
			t.Errorf("parsePath(%q) error = %v, want error %v", c.in, err, c.bad)
			continue
		}
		if !c.bad && !equalJSON(got, fieldPath(c.want)) {
			t.Errorf("parsePath(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestTheKubernetesFixtureMappingLoads(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("testdata", "k8s", "adapter_mapping.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	pb, err := ParseMapping("adapter_mapping.yaml", b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compile("adapter_mapping.yaml", pb); err != nil {
		t.Fatal(err)
	}
}

func TestAnEmbeddedReferenceMayPointAtAKindWhoseKeyStartsWithAConfigPart(t *testing.T) {
	t.Parallel()
	in := loadHead + loadKind + "      references:\n        - name: owner\n          field: o\n          target_kind: Cfg\n" +
		"    - name: Cfg\n      routes: [{path: /c}]\n      key: {key_type: cfg, parts: [{config: cluster}, {field: id}]}\n"
	pb, err := ParseMapping("m.yaml", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compile("m.yaml", pb); err != nil {
		t.Errorf("compile = %v, want an embedded reference to a config-keyed kind accepted", err)
	}
}
