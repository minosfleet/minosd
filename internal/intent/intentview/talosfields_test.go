package intentview

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

func TestTalosLineFieldsAnswer(t *testing.T) {
	out, ok, err := TalosLineFields("1.14")
	if err != nil || !ok || out.Line != "1.14" || len(out.Documents) == 0 {
		t.Fatalf("1.14: ok %v, err %v, %d documents", ok, err, len(out.Documents))
	}
	var typ *server.TalosField
	for _, d := range out.Documents {
		if (d.Kind == "v1alpha1") != (d.ApiVersion == nil) {
			t.Errorf("%s: apiVersion %v", d.Kind, d.ApiVersion)
		}
		for i, f := range d.Fields {
			if d.Kind == "v1alpha1" && f.Path == "machine.type" {
				typ = &d.Fields[i]
			}
			// Absent, never empty: the contract's optional fields.
			if (f.Type != nil && *f.Type == "") || (f.Values != nil && len(*f.Values) == 0) || (f.Description != nil && *f.Description == "") {
				t.Errorf("%s %s: an empty optional field", d.Kind, f.Path)
			}
		}
	}
	if typ == nil || typ.Type == nil || *typ.Type != "string" || typ.Values == nil || len(*typ.Values) != 2 {
		t.Errorf("machine.type: %+v", typ)
	}
	if _, ok, err := TalosLineFields("1.12"); ok || err != nil {
		t.Errorf("1.12: ok %v, err %v", ok, err)
	}
}
