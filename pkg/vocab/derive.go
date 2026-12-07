package vocab

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"text/template"
)

// Ref names one version of a mapping or rule: id@version, the form
// fact_source.rule stores.
func (m Mapping) Ref() string { return fmt.Sprintf("%s@%d", m.ID, m.Version) }

// KeyTemplate is a derives rule's parsed key template (ADR 13).
type KeyTemplate struct{ t *template.Template }

// noValue is what text/template prints for a missing map entry reached
// through index, or a null field. A key never holds it.
const noValue = "<no value>"

// ParseKey parses rule's key template with the deterministic functions in
// funcs.go and nothing else, so env, now and randAlpha fail to parse. The
// error names the rule.
func ParseKey(rule, text string) (*KeyTemplate, error) {
	t, err := template.New(rule).Funcs(funcs).Option("missingkey=error").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("key template: %w", err) // text/template names the rule
	}
	return &KeyTemplate{t: t}, nil
}

// Fields is everything a rule's template may read from an observation:
// .kind, .key and the entity's attributes, which are the fields the adapter
// let leave its process. An attribute in the kind's namespace is also there
// by its term name (.labels for io.k8s:labels). Nothing else is: no
// relations, evidence URL, source or other records.
func Fields(kind, key string, attrs map[string]any) map[string]any {
	out := make(map[string]any, 2*len(attrs)+2)
	ns, _, namespaced := strings.Cut(kind, ":")
	for k, v := range attrs {
		out[k] = v
		if t, ok := strings.CutPrefix(k, ns+":"); ok && namespaced {
			out[t] = v
		}
	}
	out["kind"], out["key"] = kind, key
	return out
}

// Render renders the key for fields, trimmed. An empty string with a nil
// error means no key: the template rendered nothing or read a missing field.
// Any other failure (a function's error, a field of the wrong type) is
// returned, and also means no key.
func (k *KeyTemplate) Render(fields map[string]any) (string, error) {
	var b bytes.Buffer
	if err := k.t.Execute(&b, fields); err != nil {
		var ee template.ExecError
		if errors.As(err, &ee) && strings.Contains(err.Error(), "map has no entry for key") {
			return "", nil
		}
		return "", err
	}
	s := strings.TrimSpace(b.String())
	if strings.Contains(s, noValue) {
		return "", nil
	}
	return s, nil
}
