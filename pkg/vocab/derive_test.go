package vocab

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestParseKeyRefusesWhatIsNotDeterministicNamingTheRule(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		`{{ now }}`,
		`{{ env "HOME" }}`,
		`{{ randAlpha 8 }}`,
		`{{ uuidv4 }}`,
		`{{ genPrivateKey "rsa" }}`,
		`github:team/{{ .team`,
		`{{ range 1000000000000 }}x{{ end }}`,
		`{{ if .team }}{{ range .topics }}{{ . }}{{ end }}{{ end }}`,
		`{{ with .team }}{{ else }}{{ range $i := 9 }}{{ end }}{{ end }}`,
		`{{ define "x" }}a{{ end }}{{ template "x" }}`,
		`{{ define "x" }}a{{ end }}b`,
		`{{ block "x" . }}a{{ end }}`,
		`{{ printf "%p" .labels }}`,
		`{{ .team | lower | printf "%s" }}`,
		`{{ lower (printf "%v" .team) }}`,
		`{{ print .team .team }}`,
		`{{ println .team }}`,
		`{{ html .team }}`,
		`{{ js .team }}`,
		`{{ urlquery .team }}`,
		`{{ call .team }}`,
		strings.Repeat("x", MaxKeyTemplate+1),
	} {
		t.Run(text[:min(len(text), 40)], func(t *testing.T) {
			t.Parallel()
			_, err := ParseKey("team-label@1", text)
			if err == nil || !strings.Contains(err.Error(), "team-label@1") {
				t.Errorf("got %v, want a parse error naming team-label@1", err)
			}
		})
	}
}

func TestParseKeyTakesATemplateAtTheLimitWithIfAndWith(t *testing.T) {
	t.Parallel()
	text := `{{ if .a }}{{ with .b }}{{ . }}{{ else }}{{ .c | lower }}{{ end }}{{ else if .d }}{{ (first .e) }}{{ end }}{{/* note */}}`
	text += strings.Repeat(" ", MaxKeyTemplate-len(text))
	if _, err := ParseKey("r@1", text); err != nil {
		t.Errorf("got %v, want it parsed", err)
	}
}

func TestRenderMakesNoKeyForAnEmptyRenderOrAMissingField(t *testing.T) {
	t.Parallel()
	fields := Fields("Component", "catalog:component/pay", map[string]any{
		"labels": map[string]any{"tier": "1"},
		"team":   "",
		"gone":   nil,
	})
	for _, tt := range []struct{ name, text string }{
		{"a missing field", `catalog:team/{{ .owner }}`},
		{"a missing map entry", `catalog:team/{{ .labels.team }}`},
		{"a missing entry through index", `catalog:team/{{ index .labels "team" }}`},
		{"a null field", `catalog:team/{{ .gone }}`},
		{"an empty render", `{{ with .team }}catalog:team/{{ . }}{{ end }}`},
		{"only spaces", `  `},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			k, err := ParseKey("r@1", tt.text)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := k.Render(fields); got != "" || err != nil {
				t.Errorf("got %q, %v; want no key and no error", got, err)
			}
		})
	}
}

// A template sees the entity's kind, key and attributes, and nothing else of
// the observation; an attribute in the kind's namespace is there by its term
// name too.
func TestFieldsHoldOnlyTheKindKeyAndAttributes(t *testing.T) {
	t.Parallel()
	fields := Fields("io.k8s:Deployment", "k8s:deployment/prod/pay", map[string]any{
		"io.k8s:labels":   map[string]any{"team": "payments"},
		"com.other:owner": "x",
	})
	for _, tt := range []struct{ text, want string }{
		{`{{ .kind }} {{ .key }}`, "io.k8s:Deployment k8s:deployment/prod/pay"},
		{`{{ .labels.team }}`, "payments"},
		{`{{ index . "io.k8s:labels" "team" }}`, "payments"},
		{`{{ index . "com.other:owner" }}`, "x"},
		{`{{ .owner }}`, ""},
		{`{{ .evidence }}`, ""},
		{`{{ .relations }}`, ""},
		{`{{ .source }}`, ""},
	} {
		k, err := ParseKey("r@1", tt.text)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := k.Render(fields); got != tt.want || err != nil {
			t.Errorf("%s: got %q, %v; want %q", tt.text, got, err, tt.want)
		}
	}
}

// Attribute lists arrive as []any from protobuf, so the list functions take
// them as Sprig's do.
func TestSprigFunctionsRenderAsSprigsDo(t *testing.T) {
	t.Parallel()
	fields := map[string]any{
		"topics": []any{"team-payments", "go", 3.0},
		"none":   []any{},
		"name":   "Payments API",
		"text":   "a/b/c",
	}
	for _, tt := range []struct{ text, want string }{
		{`{{ first .topics }}`, "team-payments"},
		{`{{ last .topics }}`, "3"},
		{`{{ join "," .topics }}`, "team-payments,go,3"},
		{`{{ has "go" .topics }}`, "true"},
		{`{{ first .none | default "none" }}`, "none"},
		{`{{ .name | lower | replace " " "-" }}`, "payments-api"},
		{`{{ .name | upper | trunc 3 }}`, "PAY"},
		{`{{ trunc -3 .name }}`, "API"},
		{`{{ .text | splitList "/" | last }}`, "c"},
		{`{{ .name | trimPrefix "Payments " | trimSuffix "I" }}`, "AP"},
		{`{{ contains "API" .name }} {{ hasPrefix "Pay" .name }} {{ hasSuffix "x" .name }}`, "true true false"},
		{`{{ quote .name }}`, `"Payments API"`},
		{`{{ toString 3.5 }}`, "3.5"},
		{`{{ .name | b64enc }} {{ "UGF5" | b64dec }}`, "UGF5bWVudHMgQVBJ Pay"},
		{`{{ "x" | sha256sum | trunc 8 }}`, "2d711642"},
		{`{{ toJson .topics }}`, `["team-payments","go",3]`},
		{`{{ empty .none }} {{ coalesce .none "" .name }}`, "true Payments API"},
		{`{{ regexMatch "^team-" (first .topics) }}`, "true"},
		{`{{ regexFind "[a-z]+$" (first .topics) }}`, "payments"},
		{`{{ regexReplaceAll "^team-(.*)" (first .topics) "${1}" }}`, "payments"},
		{`{{ trim "  x  " }}`, "x"},
	} {
		k, err := ParseKey("r@1", tt.text)
		if err != nil {
			t.Fatalf("%s: %v", tt.text, err)
		}
		if got, err := k.Render(fields); got != tt.want || err != nil {
			t.Errorf("%s: got %q, %v; want %q", tt.text, got, err, tt.want)
		}
	}
}

// Where Sprig would panic or render an error's text, the copy returns an
// error, so it never becomes a key.
func TestSprigFunctionsReturnErrorsInsteadOfKeys(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		`{{ first .name }}`,
		`{{ last .missingList }}`,
		`{{ has "x" .name }}`,
		`{{ b64dec "not base64!" }}`,
		`{{ regexFind "(" .name }}`,
		`{{ regexMatch "(" .name }}`,
		`{{ regexReplaceAll "(" .name "" }}`,
	} {
		k, err := ParseKey("r@1", text)
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{"name": "x", "missingList": nil}
		if got, err := k.Render(fields); err == nil || got != "" {
			t.Errorf("%s: got %q, %v; want an error and no key", text, got, err)
		}
	}
}

func TestTheSprigLicenseIsCopied(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("SPRIG-LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "Copyright (C) 2013-2020 Masterminds") {
		t.Errorf("SPRIG-LICENSE does not hold Sprig's copyright notice")
	}
}

func TestRenderRefusesNestedReplaceThatWouldGrowWithoutBound(t *testing.T) {
	t.Parallel()
	under := strings.Repeat("x", MaxFieldBytes-100)
	for _, tt := range []struct {
		name, text, x string
	}{
		{"one replace on an argument just under the cap, at its result", `{{ $a := replace "" .x .x }}k:t/a`, under},
		{"replace chained through variables", `{{ $a := replace "" .x .x }}{{ $b := replace "" $a $a }}{{ $c := replace "" $b $b }}k:t/{{ len $c }}`, "abcdefgh"},
		{"regexReplaceAll on an empty pattern", `{{ $a := regexReplaceAll "" .x .x }}k:t/a`, under},
		{"join over a split", `{{ $a := join .x (splitList "" .x) }}k:t/a`, under},
		{"nested b64enc", `{{ $a := b64enc .x }}{{ $b := b64enc $a }}k:t/a`, strings.Repeat("x", 5000)},
		{"nested quote", `{{ $a := quote .x }}{{ $b := quote $a }}{{ $c := toJson $b }}k:t/a`, strings.Repeat(`"`, 3000)},
		{"an argument over the cap", `k:t/{{ lower .x }}`, under + strings.Repeat("x", 200)},
		{"a list argument with an element over the cap", `k:t/{{ first .l }}`, under + strings.Repeat("x", 200)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			k, err := ParseKey("team-label@1", tt.text)
			if err != nil {
				t.Fatal(err)
			}
			got, err := k.Render(map[string]any{"x": tt.x, "l": []any{tt.x}})
			if !errors.Is(err, ErrTooLong) || got != "" || !strings.Contains(err.Error(), "team-label@1") {
				t.Errorf("got %d bytes, %v; want ErrTooLong naming team-label@1 and no key", len(got), err)
			}
		})
	}
}

func TestRenderRefusesAnOutputOverTheCap(t *testing.T) {
	t.Parallel()
	k, err := ParseKey("team-label@1", `k:t/{{ .x }}{{ .x }}`)
	if err != nil {
		t.Fatal(err)
	}
	half := MaxKeyBytes / 2
	if got, err := k.Render(map[string]any{"x": strings.Repeat("x", half-4)}); err != nil || len(got) != MaxKeyBytes-4 {
		t.Errorf("at the cap: got %d bytes, %v; want %d bytes", len(got), err, MaxKeyBytes-4)
	}
	// A field over MaxKeyBytes written straight out, with no function to cap it.
	got, err := k.Render(map[string]any{"x": strings.Repeat("x", half)})
	if !errors.Is(err, ErrTooLong) || got != "" {
		t.Errorf("over the cap: got %d bytes, %v; want ErrTooLong and no key", len(got), err)
	}
}
