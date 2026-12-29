//go:build !linux

package talos

import (
	"errors"
	"testing"
)

// Elsewhere than on Linux the form does not keep its memory as it must,
// and says so.
func TestHardenFailsOffLinux(t *testing.T) {
	if err := Harden(); !errors.Is(err, ErrHarden) {
		t.Errorf("Harden off Linux: %v", err)
	}
}
