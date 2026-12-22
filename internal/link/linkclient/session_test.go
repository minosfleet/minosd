package linkclient

import (
	"reflect"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// TestEveryWordOfASessionReachesTheAgent: each yes or no the hub says of a
// session sets one field of the client's Session, and each a field of its
// own. A word that is lost makes the agent treat the hub as an older one,
// with no error anywhere.
func TestEveryWordOfASessionReachesTheAgent(t *testing.T) {
	yes := func(s Session) (out []string) {
		v := reflect.ValueOf(s)
		for i := range v.NumField() {
			if v.Field(i).Kind() == reflect.Bool && v.Field(i).Bool() {
				out = append(out, v.Type().Field(i).Name)
			}
		}
		return out
	}
	if got := yes(sessionOf(&linkv1alpha1.Session{})); len(got) != 0 {
		t.Fatalf("a session that says nothing sets %v", got)
	}
	by := map[string]protoreflect.Name{}
	fields := (&linkv1alpha1.Session{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		if f.Kind() != protoreflect.BoolKind {
			continue
		}
		s := &linkv1alpha1.Session{}
		s.ProtoReflect().Set(f, protoreflect.ValueOfBool(true))
		got := yes(sessionOf(s))
		if len(got) != 1 {
			t.Errorf("%s sets %v, want one field", f.Name(), got)
			continue
		}
		if other, ok := by[got[0]]; ok {
			t.Errorf("%s and %s set the same field %s", f.Name(), other, got[0])
		}
		by[got[0]] = f.Name()
	}
	if len(by) < 15 {
		t.Errorf("%d words were looked at", len(by))
	}
}
