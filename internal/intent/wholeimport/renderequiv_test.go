package wholeimport

import (
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// randomLayer writes one layer's text from a small vocabulary that
// reaches every rule of Render: values set at, above and under each
// other, kept values, empty maps, lists with kept elements, removals of
// fields and of a document.
func randomLayer(r *rand.Rand) string {
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	var b strings.Builder
	b.WriteString("version: v1alpha1\nmachine:\n")
	if r.IntN(3) == 0 {
		b.WriteString("  token: " + pick("!kept", "t1", "{}") + "\n")
	}
	switch r.IntN(5) {
	case 0:
		b.WriteString("  sysctls: {}\n")
	case 1:
		b.WriteString("  sysctls:\n    $patch: delete\n")
	case 2:
		b.WriteString("  sysctls: " + pick("!kept", "null") + "\n")
	default:
		b.WriteString("  sysctls:\n")
		for _, k := range []string{"a", "b", "c"} {
			if r.IntN(2) == 0 {
				b.WriteString("    " + k + ": " + pick(`"1"`, `"2"`, "!kept", "{}") + "\n")
			}
		}
		if r.IntN(2) == 0 {
			b.WriteString("    d:\n      e: " + pick(`"x"`, "!kept") + "\n")
		}
	}
	switch r.IntN(4) {
	case 0:
		b.WriteString("  certSANs: []\n")
	case 1:
		b.WriteString("  certSANs:\n    - " + pick("a.example", "!kept") + "\n")
	case 2:
		b.WriteString("  certSANs: !kept\n")
	}
	if r.IntN(3) == 0 {
		b.WriteString("  network:\n    hostname: " + pick("h1", "h2", "!kept") + "\n")
	} else if r.IntN(4) == 0 {
		b.WriteString("  network: {}\n")
	}
	switch r.IntN(4) {
	case 0:
		b.WriteString("---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: " + pick("true", "false") + "\n")
	case 1:
		b.WriteString("---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n$patch: delete\n")
	}
	if r.IntN(3) == 0 {
		b.WriteString("---\napiVersion: v1alpha1\nkind: LinkConfig\nname: eth0\nmtu: " + pick("1500", "9000", "!kept") + "\n")
	}
	return b.String()
}

// Render made linear gives what it gave before, for every text of the
// vocabulary: the same text, sources, documents and refusals.
func TestRenderIsTheSameAsBeforeItWasLinear(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	differ, refused := 0, 0
	for i := range 20_000 {
		layers := make([]Layer, 1+r.IntN(3))
		for j := range layers {
			layers[j] = Layer{Name: []string{"", "workers", "m-1"}[j], Text: randomLayer(r)}
		}
		got, gerr := Render(layers)
		want, werr := renderOld(layers)
		if (gerr == nil) != (werr == nil) || (gerr != nil && gerr.Error() != werr.Error()) || !reflect.DeepEqual(got, want) {
			differ++
			if differ <= 3 {
				t.Errorf("case %d differs:\nlayers: %q\ngot  %v %+v\nwant %v %+v", i, layers, gerr, got, werr, want)
			}
		}
		if werr != nil {
			refused++
		}
	}
	if differ > 0 {
		t.Errorf("%d of 20000 cases differ", differ)
	}
	// The vocabulary reaches both outcomes.
	if refused == 0 || refused == 20_000 {
		t.Errorf("refused %d of 20000: the vocabulary does not reach both outcomes", refused)
	}
	t.Logf("refused %d of 20000", refused)
}
