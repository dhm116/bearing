package vocab

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// The copied helpers keep Sprig's behavior for every value a template can
// hand them, not only the ones protobuf attributes produce.
func TestSprigHelpersKeepSprigsBehavior(t *testing.T) {
	t.Parallel()
	var nilPtr *int
	for _, tt := range []struct {
		name string
		got  any
		want any
	}{
		{"strval of bytes", strval([]byte("b")), "b"},
		{"strval of an error", strval(errors.New("e")), "e"},
		{"strval of a Stringer", strval(time.Second), "1s"},
		{"strval of an int", strval(7), "7"},
		{"strslice of strings", strslice([]string{"a"}), []string{"a"}},
		{"strslice of any, skipping nil", strslice([]any{"a", nil, 1}), []string{"a", "1"}},
		{"strslice of another slice", strslice([]int{1, 2}), []string{"1", "2"}},
		{"strslice of a scalar", strslice(3), []string{"3"}},
		{"strslice of nil", strslice(nil), []string{}},
		{"quote skips nil", quote("a", nil, 2), `"a" "2"`},
		{"empty nil", empty(nil), true},
		{"empty nil pointer", empty(nilPtr), true},
		{"empty false", empty(false), true},
		{"empty zero int", empty(0), true},
		{"empty zero uint", empty(uint(0)), true},
		{"empty zero float", empty(0.0), true},
		{"empty zero complex", empty(complex(0, 0)), true},
		{"empty struct", empty(struct{}{}), false},
		{"empty map", empty(map[string]any{}), true},
		{"empty one", empty(1), false},
		{"default with nothing given", dfault("d"), "d"},
		{"default with a value", dfault("d", "v"), "v"},
		{"coalesce of empties", coalesce("", 0, nil), nil},
	} {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s: got %#v, want %#v", tt.name, tt.got, tt.want)
		}
	}
	if v, err := mustFirst([]any{}); v != nil || err != nil {
		t.Errorf("first of an empty list: got %v, %v; want nil", v, err)
	}
	if v, err := mustLast([]any{}); v != nil || err != nil {
		t.Errorf("last of an empty list: got %v, %v; want nil", v, err)
	}
	if ok, err := mustHas("x", nil); ok || err != nil {
		t.Errorf("has in nil: got %v, %v; want false", ok, err)
	}
	if ok, err := mustHas("x", []any{"y"}); ok || err != nil {
		t.Errorf("has in a list without it: got %v, %v; want false", ok, err)
	}
	if _, err := mustToJson(func() {}); err == nil {
		t.Errorf("toJson of a func: got no error")
	}
}
