package intent

// The forms of the texts the store keeps. Every write is FormSettings; the
// two others were saved by releases before 0.2.0-alpha.23, and are shown,
// given to no agent and written no more: patches laid over whatever a
// machine had, and a machine's whole configuration.
const (
	FormSettings = "settings"
	FormPatches  = "patches"
	FormWhole    = "whole"
)

// OldFormOf is the old form a kept text is of, or "": a row without a form
// is of the first releases, which had patches alone.
func OldFormOf(form string) string {
	switch form {
	case FormSettings:
		return ""
	case FormWhole:
		return FormWhole
	}
	return FormPatches
}
