package linkclient

import (
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// An offer's acknowledgement is read as known words, each once, in the
// list's order; an unknown word and anything past the bound are dropped,
// so an offer can only acknowledge too little.
func TestAnAcknowledgementIsReadAsKnownWords(t *testing.T) {
	long := make([]string, maxAcknowledged)
	for i := range long {
		long[i] = "unknown"
	}
	for _, c := range []struct {
		name string
		in   []string
		want []livelist.Word
	}{
		{"none", nil, nil},
		{"in the list's order", []string{"notUndone", "mayCutNetwork"}, []livelist.Word{livelist.MayCutNetwork, livelist.NotUndone}},
		{"twice", []string{"noEffect", "noEffect"}, []livelist.Word{livelist.NoEffect}},
		{"unknown", []string{"rebootsTheWorld", "nextBoot"}, []livelist.Word{livelist.NextBoot}},
		{"past the bound", append(long, "nextBoot"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := acknowledgedWords(&linkv1alpha1.ApplyOffer{AcknowledgedWarnings: c.in}); !slices.Equal(got, c.want) {
				t.Errorf("read %v, want %v", got, c.want)
			}
		})
	}
}
