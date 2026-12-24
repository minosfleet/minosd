package intent

// The revert of an apply saves the settings of an earlier version again, as
// they were: a setting no part says is Talos's default, so nothing is
// computed from the machines and nothing is asked.

// RevertPart is a part of a version: its text (Layer "") or a layer.
type RevertPart struct {
	Layer string
	// Target is a layer's kept target as JSON; "" for the text.
	Target   string
	Position int64
	Patches  string
}

// PartPath is a path of one part of a version.
type PartPath struct {
	Layer string
	Path
}

// RevertError says why a revert cannot be made; Path names the path or
// layer when there is one.
type RevertError struct {
	Reason string
	Path   *PartPath
}

func (e *RevertError) Error() string { return "intent: the revert cannot be made: " + e.Reason }

// RevertTargetChanged is the one reason of a RevertError: a layer reaches
// other machines now than at the version.
const RevertTargetChanged = "targetChanged"
