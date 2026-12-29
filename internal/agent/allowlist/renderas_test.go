package allowlist

import (
	"math"
	"reflect"
	"testing"
)

// An integer of the other sign is rendered as the number it is, and only
// when the list's format can hold it.
func TestRenderAsKeepsTheNumber(t *testing.T) {
	for _, tc := range []struct {
		f              Format
		listed, walked Shape
		v              any
		want           string
		ok             bool
	}{
		{FormatInt, ShapeInt, ShapeUint, uint32(1000), "1000", true},
		{FormatInt, ShapeInt, ShapeUint, uint64(math.MaxInt64), "9223372036854775807", true},
		{FormatInt, ShapeInt, ShapeUint, uint64(math.MaxInt64) + 1, "", false},
		{FormatUint, ShapeUint, ShapeInt, int32(7), "7", true},
		{FormatUint, ShapeUint, ShapeInt, int32(-1), "", false},
		{FormatInt, ShapeInt, ShapeString, "10", "", false},
		{FormatInt, ShapeInt, ShapeInt, int64(-3), "-3", true},
	} {
		got, ok := RenderAs(tc.f, tc.listed, tc.walked, reflect.ValueOf(tc.v))
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s/%s %v: %q %v, want %q %v", tc.listed, tc.walked, tc.v, got, ok, tc.want, tc.ok)
		}
	}
}
