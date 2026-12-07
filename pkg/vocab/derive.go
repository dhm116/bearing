package vocab

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"text/template/parse"
)

// Ref names one version of a mapping or rule: id@version, the form
// fact_source.rule stores.
func (m Mapping) Ref() string { return fmt.Sprintf("%s@%d", m.ID, m.Version) }

// KeyTemplate is a derives rule's parsed key template (ADR 13).
type KeyTemplate struct{ t *template.Template }

// noValue is what text/template prints for a missing map entry reached
// through index, or a null field. A key never holds it.
const noValue = "<no value>"

// MaxKeyTemplate is the longest key template, in bytes, and MaxKeyBytes the
// longest output a template may write: keys are short. Neither bounds what
// functions build in template variables; MaxFieldBytes does (funcs.go).
const (
	MaxKeyTemplate = 4 << 10
	MaxKeyBytes    = 2 << 10
)

// ParseKey parses rule's key template with the deterministic functions in
// funcs.go and nothing else, so env, now and randAlpha fail to parse. It
// refuses what could run long, grow or differ between runs: range (which
// loops over a plain int), template, define and block (recursion), printf
// (%p prints an address), the uncapped built-ins that build strings (print,
// println, html, js, urlquery) and call, and text over MaxKeyTemplate. The
// error names the rule.
func ParseKey(rule, text string) (*KeyTemplate, error) {
	if len(text) > MaxKeyTemplate {
		return nil, fmt.Errorf("key template %s: %d bytes, over the limit of %d", rule, len(text), MaxKeyTemplate)
	}
	t, err := template.New(rule).Funcs(funcs).Option("missingkey=error").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("key template: %w", err) // text/template names the rule
	}
	if len(t.Templates()) > 1 {
		return nil, fmt.Errorf("key template %s: define and block are not allowed", rule)
	}
	if t.Tree != nil {
		if err := bounded(t.Root); err != nil {
			return nil, fmt.Errorf("key template %s: %w", rule, err)
		}
	}
	return &KeyTemplate{t: t}, nil
}

// bounded refuses the nodes ParseKey does not allow anywhere under n.
func bounded(n parse.Node) error {
	switch x := n.(type) {
	case *parse.RangeNode:
		return errors.New("range is not allowed")
	case *parse.TemplateNode:
		return errors.New("template is not allowed")
	case *parse.IdentifierNode:
		switch x.Ident {
		case "printf", "print", "println", "html", "js", "urlquery", "call":
			return fmt.Errorf("%s is not allowed", x.Ident)
		}
	case *parse.ListNode:
		if x == nil {
			return nil
		}
		for _, c := range x.Nodes {
			if err := bounded(c); err != nil {
				return err
			}
		}
	case *parse.ActionNode:
		return bounded(x.Pipe)
	case *parse.PipeNode:
		if x == nil {
			return nil
		}
		for _, c := range x.Cmds {
			if err := bounded(c); err != nil {
				return err
			}
		}
	case *parse.CommandNode:
		for _, a := range x.Args {
			if err := bounded(a); err != nil {
				return err
			}
		}
	case *parse.ChainNode:
		return bounded(x.Node)
	case *parse.IfNode:
		return branch(&x.BranchNode)
	case *parse.WithNode:
		return branch(&x.BranchNode)
	}
	return nil
}

func branch(b *parse.BranchNode) error {
	for _, n := range []parse.Node{b.Pipe, b.List, b.ElseList} {
		if err := bounded(n); err != nil {
			return err
		}
	}
	return nil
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
// Any other failure (a function's error, a field of the wrong type, a value
// or output over its cap, which wraps ErrTooLong) is returned, and also
// means no key.
func (k *KeyTemplate) Render(fields map[string]any) (string, error) {
	b := &capWriter{}
	if err := k.t.Execute(b, fields); err != nil {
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

// capWriter is a buffer that fails a write past MaxKeyBytes.
type capWriter struct{ bytes.Buffer }

func (w *capWriter) Write(p []byte) (int, error) {
	if w.Len()+len(p) > MaxKeyBytes {
		return 0, fmt.Errorf("key output: %w: over %d bytes", ErrTooLong, MaxKeyBytes)
	}
	return w.Buffer.Write(p)
}
