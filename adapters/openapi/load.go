package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"

	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
)

// maxYAMLDepth bounds nesting, so a deep document cannot exhaust the stack.
const maxYAMLDepth = 32

// LoadError is a mistake in a mapping file, with where it is.
type LoadError struct {
	File string
	Line int
	Col  int
	Msg  string
}

func (e *LoadError) Error() string {
	return fmt.Sprintf("%s:%d:%d: %s", e.File, e.Line, e.Col, e.Msg)
}

// ParseMapping decodes a YAML adapter mapping. It walks the YAML tree
// against the AdapterMapping descriptor first, so an unknown field or a value
// of the wrong type is refused with its file and line, and only then lets
// protojson build the message. file is used in errors. Anchors and aliases
// are refused, and so is a second document.
func ParseMapping(file string, data []byte) (*configv1alpha1.AdapterMapping, error) {
	if len(data) > maxMappingBytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", file, maxMappingBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: the file is empty", file)
		}
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: want one YAML document", file)
	}
	m := &configv1alpha1.AdapterMapping{}
	w := walker{file: file}
	tree, err := w.message(doc.Content[0], m.ProtoReflect().Descriptor(), 0)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := (protojson.UnmarshalOptions{}).Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return m, nil
}

const maxMappingBytes = 1 << 20

// walker checks a yaml.Node against a descriptor and turns it into the value
// protojson reads, with proto field names.
type walker struct{ file string }

func (w walker) fail(n *yaml.Node, format string, args ...any) error {
	return &LoadError{File: w.file, Line: n.Line, Col: n.Column, Msg: fmt.Sprintf(format, args...)}
}

func (w walker) message(n *yaml.Node, md protoreflect.MessageDescriptor, depth int) (map[string]any, error) {
	if depth > maxYAMLDepth {
		return nil, w.fail(n, "nested more than %d levels", maxYAMLDepth)
	}
	if n.Kind != yaml.MappingNode {
		return nil, w.fail(n, "%s wants a mapping of fields", md.Name())
	}
	out := map[string]any{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Anchor != "" {
			return nil, w.fail(k, "a field name must be plain text, with no anchor")
		}
		fd := md.Fields().ByName(protoreflect.Name(k.Value))
		if fd == nil {
			fd = md.Fields().ByJSONName(k.Value) // apiVersion, as Source is written
		}
		if fd == nil {
			return nil, w.fail(k, "unknown field %q in %s", k.Value, md.Name())
		}
		name := string(fd.Name())
		if _, dup := out[name]; dup {
			return nil, w.fail(k, "field %q is set twice", k.Value)
		}
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			continue // an empty value is an unset field
		}
		val, err := w.field(v, fd, depth)
		if err != nil {
			return nil, err
		}
		out[name] = val
	}
	return out, nil
}

func (w walker) field(n *yaml.Node, fd protoreflect.FieldDescriptor, depth int) (any, error) {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return nil, w.fail(n, "anchors and aliases are not allowed")
	}
	switch {
	case fd.IsMap():
		if n.Kind != yaml.MappingNode {
			return nil, w.fail(n, "%s wants a mapping of keys to values", fd.Name())
		}
		out := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Anchor != "" {
				return nil, w.fail(k, "a key must be plain text, with no anchor")
			}
			if _, dup := out[k.Value]; dup {
				return nil, w.fail(k, "key %q is set twice", k.Value)
			}
			v, err := w.single(n.Content[i+1], fd.MapValue(), depth+1)
			if err != nil {
				return nil, err
			}
			out[k.Value] = v
		}
		return out, nil
	case fd.IsList():
		if n.Kind != yaml.SequenceNode {
			return nil, w.fail(n, "%s wants a list", fd.Name())
		}
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := w.single(c, fd, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	return w.single(n, fd, depth+1)
}

// single checks one value of fd's element type.
func (w walker) single(n *yaml.Node, fd protoreflect.FieldDescriptor, depth int) (any, error) {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return nil, w.fail(n, "anchors and aliases are not allowed")
	}
	if fd.Kind() == protoreflect.MessageKind {
		return w.message(n, fd.Message(), depth)
	}
	if n.Kind != yaml.ScalarNode {
		return nil, w.fail(n, "%s wants a single value", fd.Name())
	}
	switch fd.Kind() {
	case protoreflect.StringKind:
		if n.Tag != "!!str" {
			return nil, w.fail(n, "%s wants text; quote %q", fd.Name(), n.Value)
		}
		return n.Value, nil
	case protoreflect.BoolKind:
		if n.Tag != "!!bool" {
			return nil, w.fail(n, "%s wants true or false, not %q", fd.Name(), n.Value)
		}
		return n.Value == "true", nil
	case protoreflect.EnumKind:
		return w.enum(n, fd)
	case protoreflect.Int32Kind, protoreflect.Int64Kind, protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		i, err := strconv.ParseInt(n.Value, 10, 64)
		unsigned := fd.Kind() == protoreflect.Uint32Kind || fd.Kind() == protoreflect.Uint64Kind
		if n.Tag != "!!int" || err != nil || (unsigned && i < 0) ||
			((fd.Kind() == protoreflect.Int32Kind) && (i < math.MinInt32 || i > math.MaxInt32)) ||
			((fd.Kind() == protoreflect.Uint32Kind) && i > math.MaxUint32) {
			return nil, w.fail(n, "%s wants a whole number in range, not %q", fd.Name(), n.Value)
		}
		return i, nil
	}
	return nil, w.fail(n, "%s has a type the mapping format does not read", fd.Name())
}

// enum accepts a value's full proto name or its short form, in any case:
// "get" for HTTP_METHOD_GET.
func (w walker) enum(n *yaml.Node, fd protoreflect.FieldDescriptor) (any, error) {
	if n.Tag != "!!str" {
		return nil, w.fail(n, "%s wants a name, not %q", fd.Name(), n.Value)
	}
	vals := fd.Enum().Values()
	prefix := strings.TrimSuffix(string(vals.Get(0).Name()), "UNSPECIFIED")
	var short []string
	for i := 1; i < vals.Len(); i++ {
		name := string(vals.Get(i).Name())
		s := strings.TrimPrefix(name, prefix)
		if strings.EqualFold(n.Value, name) || strings.EqualFold(n.Value, s) {
			return name, nil
		}
		short = append(short, strings.ToLower(s))
	}
	return nil, w.fail(n, "%s is not one of %s", strconv.Quote(clip(n.Value)), strings.Join(short, ", "))
}

// clip shortens text echoed into an error.
func clip(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}
