package compare

import (
	"errors"

	"github.com/minosfleet/minosd/internal/intent"
)

// ErrTalosKeeps says that a removal of the settings leaves the field on
// the machine (wholeimport.KeptElsewhere, KeptInRendering): the machine
// cannot be given its settings.
var ErrTalosKeeps = errors.New("compare: Talos keeps a field the settings remove")

// TalosKeepsError is ErrTalosKeeps with the places: the paths of the
// settings' removals Talos keeps.
type TalosKeepsError struct{ At []intent.Path }

func (e *TalosKeepsError) Error() string { return ErrTalosKeeps.Error() }

func (e *TalosKeepsError) Is(target error) bool { return target == ErrTalosKeeps }
