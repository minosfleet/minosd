package intentview

import (
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// The forms of the texts the store keeps, as package intent names them.
const (
	FormSettings = core.FormSettings
	FormPatches  = core.FormPatches
	FormWhole    = core.FormWhole
)

// OldForm says whether an intent is of an old form.
func OldForm(in *server.ClusterIntent) bool { return in != nil && in.OldForm != nil && *in.OldForm }

// OldFormOf is the old form a kept text is of, or "".
func OldFormOf(form string) string { return core.OldFormOf(form) }

// ServesOldForm says whether this hub shows the text and every layer of an
// intent of an old form: judged by the checks they were saved under, as
// this hub's Talos knows the secret fields now, so that no text it would
// refuse as a secret is read back.
func ServesOldForm(form, text string, layers []string) bool {
	if text != "" && oldRefusal(form, text, false) != nil {
		return false
	}
	for _, l := range layers {
		// A layer of removals only has no text to judge.
		if l != "" && oldRefusal(form, l, true) != nil {
			return false
		}
	}
	return true
}

// oldRefusal are the refused parts of a text of an old form.
func oldRefusal(form, text string, layer bool) []core.Refusal {
	if form != FormWhole {
		_, refused := checkDetailed(text)
		return refused
	}
	check := core.CheckWholeDetailedWith
	if layer {
		check = core.CheckWholeLayerDetailedWith
	}
	_, refused := check(text, redaction)
	return refused
}

// OldIntentDetail is the detail of a 409 (problem old-intent) for a change
// of an intent of an old form.
const OldIntentDetail = "the cluster's intent is of an old form, which is read only: save a config import in its place (createConfigImport, saveConfigImport), or delete it"

// StoredRefusal are the refused parts of a kept text, the intent's own or a
// layer's, when this hub does not show it: judged by the checks of the form
// it was saved in. nil when it is shown, and for no text.
func StoredRefusal(form, text string, layer bool) []server.IntentRefusedPart {
	if text == "" {
		return nil
	}
	old := OldFormOf(form)
	if old == "" {
		return CheckSettingsText(text)
	}
	refused := oldRefusal(old, text, layer)
	if refused == nil {
		return nil
	}
	parts := make([]server.IntentRefusedPart, len(refused))
	for i, r := range refused {
		parts[i] = server.IntentRefusedPart{Line: r.Part.Line, Path: r.Part.Path, Reason: server.IntentRefusalReason(r.Part.Reason)}
	}
	return parts
}
