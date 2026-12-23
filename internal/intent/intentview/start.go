package intentview

import (
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// Why a cluster's first intent is refused: it starts in the settings form
// alone. The refusal names the ways to start.
const (
	StartNeedsContract = "a new intent is of the settings form: import the cluster's configuration (createConfigImport), or send contract, the Talos version whose defaults the text is a difference from"
	LayerNeedsIntent   = "the cluster has no intent to add a layer to: import its configuration (createConfigImport), or create the intent with its contract (createClusterIntent)"
	UseConfigImport    = "the hub no longer proposes patches from the agent's report: import the cluster's configuration (createConfigImport)"
)

// ProposeImportAs is an import's proposal in the form asked for. With ""
// it is the settings form's; a read that gives no settings for some machine
// is then proposed in the whole form, and its settings say why.
func ProposeImportAs(form server.IntentForm, importID, clusterID string, readAt time.Time, r ImportReading) (server.ConfigImportProposal, []wholeimport.Part, error) {
	if form == server.IntentFormWhole {
		return ProposeImport(importID, clusterID, readAt, r)
	}
	view, parts, err := ProposeSettingsImport(importID, clusterID, readAt, r)
	if form != "" || err == nil && view.Settings.State == server.ConfigImportSettingsReady {
		return view, parts, err
	}
	// Settings the hub cannot place are no reason to refuse the whole form:
	// it is proposed without a word on them.
	why := view.Settings
	if view, parts, err = ProposeImport(importID, clusterID, readAt, r); err == nil {
		view.Settings = why
	}
	return view, parts, err
}
