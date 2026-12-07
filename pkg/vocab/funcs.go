package vocab

// Copied from Sprig v3.2.3 (github.com/Masterminds/sprig), MIT licensed:
// see SPRIG-LICENSE. Only deterministic functions are here: no environment,
// clock, randomness or key generation (ADR 13). Each keeps Sprig's name and
// argument order (the piped value comes last). Where Sprig has a must form,
// the must form is copied under the plain name, so a bad regex or a list
// function on a non-list is an error, not a panic. Add a function when a rule
// needs one, copied the same way.
//
// Every function is wrapped (capped) so that a string argument or result, or
// a string element of a list argument or result, over MaxFieldBytes is an
// error: without that, replace "" s s grows as |s|², and template variables
// chain such calls. A template stops at the first oversized result, so one
// call's result is the most it allocates beyond its input.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"text/template"
)

var funcs = cappedAll(template.FuncMap{
	// strings.go and functions.go
	"lower":      strings.ToLower,
	"upper":      strings.ToUpper,
	"trim":       strings.TrimSpace,
	"trimPrefix": func(a, b string) string { return strings.TrimPrefix(b, a) },
	"trimSuffix": func(a, b string) string { return strings.TrimSuffix(b, a) },
	"contains":   func(substr string, str string) bool { return strings.Contains(str, substr) },
	"hasPrefix":  func(substr string, str string) bool { return strings.HasPrefix(str, substr) },
	"hasSuffix":  func(substr string, str string) bool { return strings.HasSuffix(str, substr) },
	"replace":    replace,
	"trunc":      trunc,
	"quote":      quote,
	"toString":   strval,
	"splitList":  func(sep, orig string) []string { return strings.Split(orig, sep) },
	"join":       join,
	"b64enc":     base64encode,
	"b64dec":     base64decode,
	// crypto.go
	"sha256sum": sha256sum,
	// defaults.go
	"default":  dfault,
	"empty":    empty,
	"coalesce": coalesce,
	"toJson":   mustToJson,
	// list.go
	"first": mustFirst,
	"last":  mustLast,
	"has":   mustHas,
	// regex.go
	"regexMatch":      mustRegexMatch,
	"regexFind":       mustRegexFind,
	"regexReplaceAll": mustRegexReplaceAll,
})

// MaxFieldBytes caps each string a template function takes or returns, and
// each string in a list it takes or returns: 8 KiB, beyond any label or
// name a rule keys on. A rule that meets a longer one makes no fact; it is
// logged and counted as too_long.
const MaxFieldBytes = 8 << 10

// ErrTooLong is a template value over MaxFieldBytes, or output over
// MaxKeyBytes.
var ErrTooLong = errors.New("over the size limit")

func cappedAll(m template.FuncMap) template.FuncMap {
	for name, f := range m {
		m[name] = capped(name, f)
	}
	return m
}

// capped wraps f so an argument or result over MaxFieldBytes fails the call.
// text/template turns the panic into the call's error.
func capped(name string, f any) any {
	v := reflect.ValueOf(f)
	return reflect.MakeFunc(v.Type(), func(args []reflect.Value) []reflect.Value {
		for _, a := range args {
			tooLong(name, a)
		}
		var out []reflect.Value
		if v.Type().IsVariadic() {
			out = v.CallSlice(args)
		} else {
			out = v.Call(args)
		}
		for _, r := range out {
			tooLong(name, r)
		}
		return out
	}).Interface()
}

// tooLong panics with ErrTooLong when v is, or lists, a string over
// MaxFieldBytes.
func tooLong(name string, v reflect.Value) {
	for v.Kind() == reflect.Interface && !v.IsNil() {
		v = v.Elem()
	}
	switch v.Kind() { //nolint:exhaustive // only strings and lists of them grow
	case reflect.String:
		if v.Len() > MaxFieldBytes {
			panic(fmt.Errorf("%s: %w: %d bytes, over %d", name, ErrTooLong, v.Len(), MaxFieldBytes))
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := range v.Len() {
			tooLong(name, v.Index(i))
		}
	}
}

func replace(old, repl, src string) string {
	return strings.ReplaceAll(src, old, repl)
}

func trunc(c int, s string) string {
	if c < 0 && len(s)+c > 0 {
		return s[len(s)+c:]
	}
	if c >= 0 && len(s) > c {
		return s[:c]
	}
	return s
}

func quote(str ...any) string {
	out := make([]string, 0, len(str))
	for _, s := range str {
		if s != nil {
			out = append(out, fmt.Sprintf("%q", strval(s)))
		}
	}
	return strings.Join(out, " ")
}

func strval(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case error:
		return v.Error()
	case fmt.Stringer:
		return v.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func strslice(v any) []string {
	switch v := v.(type) {
	case []string:
		return v
	case []any:
		b := make([]string, 0, len(v))
		for _, s := range v {
			if s != nil {
				b = append(b, strval(s))
			}
		}
		return b
	default:
		val := reflect.ValueOf(v)
		switch val.Kind() {
		case reflect.Array, reflect.Slice:
			l := val.Len()
			b := make([]string, 0, l)
			for i := range l {
				value := val.Index(i).Interface()
				if value != nil {
					b = append(b, strval(value))
				}
			}
			return b
		default:
			if v == nil {
				return []string{}
			}
			return []string{strval(v)}
		}
	}
}

func join(sep string, v any) string {
	return strings.Join(strslice(v), sep)
}

func base64encode(v string) string {
	return base64.StdEncoding.EncodeToString([]byte(v))
}

// base64decode differs from Sprig's, which renders the error text as the
// value: here a bad input is an error, so it never becomes a key.
func base64decode(v string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func sha256sum(input string) string {
	hash := sha256.Sum256([]byte(input))
	return hex.EncodeToString(hash[:])
}

func dfault(d any, given ...any) any {
	if empty(given) || empty(given[0]) {
		return d
	}
	return given[0]
}

func empty(given any) bool {
	g := reflect.ValueOf(given)
	if !g.IsValid() {
		return true
	}
	switch g.Kind() { //nolint:exhaustive // copied as Sprig has it
	default:
		return g.IsNil()
	case reflect.Array, reflect.Slice, reflect.Map, reflect.String:
		return g.Len() == 0
	case reflect.Bool:
		return !g.Bool()
	case reflect.Complex64, reflect.Complex128:
		return g.Complex() == 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return g.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return g.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return g.Float() == 0
	case reflect.Struct:
		return false
	}
}

func coalesce(v ...any) any {
	for _, val := range v {
		if !empty(val) {
			return val
		}
	}
	return nil
}

func mustToJson(v any) (string, error) { //nolint:revive // Sprig's name
	output, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(output), nil
}

// listKind is reflect.TypeOf(list).Kind(), which Sprig calls directly and
// which panics on nil.
func listKind(list any) reflect.Kind {
	if list == nil {
		return reflect.Invalid
	}
	return reflect.TypeOf(list).Kind()
}

func mustFirst(list any) (any, error) {
	tp := listKind(list)
	switch tp { //nolint:exhaustive // copied as Sprig has it
	case reflect.Slice, reflect.Array:
		l2 := reflect.ValueOf(list)
		l := l2.Len()
		if l == 0 {
			return nil, nil
		}
		return l2.Index(0).Interface(), nil
	default:
		return nil, fmt.Errorf("Cannot find first on type %s", tp) //nolint:staticcheck // Sprig's text
	}
}

func mustLast(list any) (any, error) {
	tp := listKind(list)
	switch tp { //nolint:exhaustive // copied as Sprig has it
	case reflect.Slice, reflect.Array:
		l2 := reflect.ValueOf(list)
		l := l2.Len()
		if l == 0 {
			return nil, nil
		}
		return l2.Index(l - 1).Interface(), nil
	default:
		return nil, fmt.Errorf("Cannot find last on type %s", tp) //nolint:staticcheck // Sprig's text
	}
}

func mustHas(needle any, haystack any) (bool, error) {
	if haystack == nil {
		return false, nil
	}
	tp := listKind(haystack)
	switch tp { //nolint:exhaustive // copied as Sprig has it
	case reflect.Slice, reflect.Array:
		l2 := reflect.ValueOf(haystack)
		var item any
		l := l2.Len()
		for i := range l {
			item = l2.Index(i).Interface()
			if reflect.DeepEqual(needle, item) {
				return true, nil
			}
		}
		return false, nil
	default:
		return false, fmt.Errorf("Cannot find has on type %s", tp) //nolint:staticcheck // Sprig's text
	}
}

func mustRegexMatch(regex string, s string) (bool, error) {
	return regexp.MatchString(regex, s)
}

func mustRegexFind(regex string, s string) (string, error) {
	r, err := regexp.Compile(regex)
	if err != nil {
		return "", err
	}
	return r.FindString(s), nil
}

func mustRegexReplaceAll(regex string, s string, repl string) (string, error) {
	r, err := regexp.Compile(regex)
	if err != nil {
		return "", err
	}
	return r.ReplaceAllString(s, repl), nil
}
