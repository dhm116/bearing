package openapi

import (
	"fmt"
	"strings"
)

// seg is one step of a field path: a key, and whether it reads each element
// of a list ("key[]").
type seg struct {
	key  string
	each bool
}

// fieldPath is a parsed path such as "spec.containers[].image".
type fieldPath []seg

// parsePath splits a path at dots. A backslash escapes a dot (or itself) in a
// key, and "[]" after a key reads each element of a list.
func parsePath(s string) (fieldPath, error) {
	rs := []rune(s)
	var out fieldPath
	i := 0
	for {
		var key strings.Builder
		for i < len(rs) && rs[i] != '.' && rs[i] != '[' {
			if rs[i] == '\\' {
				if i+1 == len(rs) || (rs[i+1] != '.' && rs[i+1] != '\\') {
					return nil, fmt.Errorf("path %q: a backslash escapes only a dot or a backslash", s)
				}
				i++
			}
			key.WriteRune(rs[i])
			i++
		}
		if key.Len() == 0 {
			return nil, fmt.Errorf("path %q has an empty segment", s)
		}
		each := false
		if i < len(rs) && rs[i] == '[' {
			if i+1 == len(rs) || rs[i+1] != ']' {
				return nil, fmt.Errorf("path %q: want [] to read each element", s)
			}
			each = true
			i += 2
		}
		out = append(out, seg{key: key.String(), each: each})
		if i == len(rs) {
			return out, nil
		}
		if rs[i] != '.' {
			return nil, fmt.Errorf("path %q: [] must end a segment", s)
		}
		i++
	}
}

// many reports whether the path reads a list.
func (p fieldPath) many() bool {
	for _, s := range p {
		if s.each {
			return true
		}
	}
	return false
}

// keys returns the path's keys, without the list markers: the form a leaf of
// an item is compared in.
func (p fieldPath) keys() []string {
	out := make([]string, len(p))
	for i, s := range p {
		out[i] = s.key
	}
	return out
}

// get returns every value the path reaches in v, in order. A segment that
// meets a value of the wrong shape reaches nothing.
func (p fieldPath) get(v any) []any {
	vals, _ := p.getn(v)
	return vals
}

// getn is get, and the number of lists a "[]" segment met, empty ones too, so a
// present but empty list can be told from a path that reaches nothing.
func (p fieldPath) getn(v any) (vals []any, lists int) {
	vals = []any{v}
	for _, s := range p {
		var next []any
		for _, cur := range vals {
			m, ok := cur.(map[string]any)
			if !ok {
				continue
			}
			child, ok := m[s.key]
			if !ok || child == nil {
				continue
			}
			if !s.each {
				next = append(next, child)
				continue
			}
			if list, ok := child.([]any); ok {
				lists++
				next = append(next, list...)
			}
		}
		vals = next
	}
	return vals, lists
}
