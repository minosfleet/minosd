package linkclient

import (
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// An offer's acknowledgement is read up to its bound, as named: past it the
// rest is dropped, so an offer can only acknowledge too little.
func TestAnAcknowledgementIsReadUpToItsBound(t *testing.T) {
	long := make([]string, maxAcknowledged)
	for i := range long {
		long[i] = "noEffect"
	}
	for _, c := range []struct {
		name     string
		in, want []string
	}{
		{"none", nil, nil},
		{"as named", []string{"notUndone", "x"}, []string{"notUndone", "x"}},
		{"past the bound", append(slices.Clone(long), "nextBoot"), long},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := acknowledgedWords(&linkv1alpha1.ApplyOffer{AcknowledgedWarnings: c.in}); !slices.Equal(got, c.want) {
				t.Errorf("read %v, want %v", got, c.want)
			}
		})
	}
}
