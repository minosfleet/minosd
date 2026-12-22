package apiserver

import (
	"fmt"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
)

// A machine that joined the cluster after its settings were imported is
// taken into the intent from an import's read of it. The agent rendered
// each machine it read from the current version: Talos's base and the parts
// that reach the machine. What the machine holds otherwise goes into its own
// layer, so the version made changes nothing on it; no other part's text
// changes, and the version covers it besides the machines it covered.

// The words of a machine an import did not render, by the agent's reason
// (linkclient.Rendered*).
var notRenderedWords = map[string]string{
	"notReached": "no part of the configuration reaches it",
	"unknown":    "the configuration has layers by labels or by a machine's keys, which an import does not render: import the whole cluster again, or describe the machine",
	"noCluster":  "the read gave no control plane to make Talos's defaults from: import again with a control plane",
}

// planAdd computes a resolution of an intent of the settings form: only
// machines to add. set and the reading are of one read of the store.
func planAdd(set intentSet, machines []server.Machine, reading intent.ImportReading, readAt int64, body server.ConfigImportResolution) (*resolution, *server.ConfigImportProblem, int, error) {
	refuse := func(detail string, why server.ConfigImportConflict) (*resolution, *server.ConfigImportProblem, int, error) {
		p := configImportProblem(detail, why)
		return nil, &p, 409, nil
	}
	if len(listOf(body.Take)) > 0 {
		return refuse("a value is taken from a read only into an intent of the whole form: in settings, edit the text or a layer, or save the import", server.ConfigImportConflictNotWhole)
	}
	if set.CoversBy == store.CoversMatch {
		// Its machines are found by their keys at each read: a list of ids
		// would drop those that are not matched now.
		return refuse("the version covers its machines by the keys a description gave them: describe the machine, or save a new import", server.ConfigImportConflictNotResolved)
	}
	kept := set.heldKept()
	if checkSettings(set.Patches) != nil || slices.ContainsFunc(kept, func(l intent.SetLayer) bool { return checkSettings(l.Patches) != nil }) {
		return refuse("the intent holds a text this hub refuses: save it again first", server.ConfigImportConflictNotResolved)
	}
	covered := set.covered()
	r := &resolver{texts: map[string]string{"": set.Patches}, order: []string{""}, own: map[string]string{}, machines: map[string]*resolveMachine{}}
	out := &resolution{version: set.Version, digest: set.digest, text: set.Patches, readAt: readAt, form: server.IntentFormSettings, r: r, layers: map[string]store.IntentLayer{}}
	for _, l := range set.layers {
		out.layers[l.ID] = l
		r.texts[l.ID] = l.Patches
		r.order = append(r.order, l.ID)
		if isMatch(l) {
			continue
		}
		if m, one, err := set.machineOf(l); err != nil {
			return nil, nil, 0, err
		} else if one {
			r.own[m] = l.ID
		}
	}
	reach := intent.NewSetReach(kept, machines)
	for _, id := range listOf(body.AddMachines) {
		if slices.Contains(covered, id) || slices.Contains(out.added, id) {
			return refuse("machine "+id+" is in the configuration already, or named twice", server.ConfigImportConflictMachineCovered)
		}
		i := slices.IndexFunc(reading.Machines, func(m intent.ImportMachine) bool { return m.ID == id })
		k := slices.IndexFunc(machines, func(m server.Machine) bool { return m.Id == id })
		if i < 0 || k < 0 {
			return refuse("the import did not read machine "+id, server.ConfigImportConflictMachineNotRead)
		}
		m := reading.Machines[i]
		switch {
		case m.RenderedReason != "":
			why, ok := notRenderedWords[m.RenderedReason]
			if !ok {
				why = "the agent said " + m.RenderedReason
			}
			return refuse("machine "+id+" was not rendered in this import: "+why, server.ConfigImportConflictNotResolved)
		case m.Rendered == "":
			return refuse("the agent did not render machine "+id+" in this import: update the agent, or import again once it holds the current version", server.ConfigImportConflictNotCompared)
		case m.RenderedVersion != set.Version:
			return refuse(fmt.Sprintf("the import rendered version %d and the intent is at version %d: import again", m.RenderedVersion, set.Version), server.ConfigImportConflictIntentChanged)
		}
		own, err := wholeimport.SettingsOwn(m.Rendered, m.Text)
		if err != nil {
			// The error may quote the configuration: it is not passed on.
			return refuse("no layer of its own gives machine "+id+" what it holds: save a new import instead", server.ConfigImportConflictNotResolved)
		}
		if own != "" {
			if err := putOwn(r, kept, reach, machines[k], m, own); err != nil {
				return refuse("machine "+id+"'s own values do not stand beside the layers that reach it: save a new import instead", server.ConfigImportConflictNotResolved)
			}
		}
		out.added = append(out.added, id)
	}
	out.covers = slices.Sorted(slices.Values(append(slices.Clone(covered), out.added...)))
	for _, p := range out.changed() {
		if bad := checkSettings(p.Text); bad != nil {
			out.refused = bad
			return out, nil, 422, nil
		}
	}
	return out, nil, 0, nil
}

// errOwn says that a machine's own settings do not merge with the parts
// that reach it as they stand alone.
var errOwn = fmt.Errorf("apiserver: a machine's own settings do not merge")

// putOwn puts a machine's own settings into its layer, over what the layer
// says already, and holds the parts that then reach the machine, merged as
// the agent merges them, to what the machine holds.
func putOwn(r *resolver, kept []intent.SetLayer, reach intent.SetReach, m server.Machine, read intent.ImportMachine, own string) error {
	part, has := r.own[m.Id]
	if has {
		merged, err := settingsmerge.Merge([]settingsmerge.Part{{Text: r.texts[part]}, {Text: own}})
		if err != nil || merged.Made != "" {
			return errOwn
		}
		own = merged.Merged
	} else {
		part = madeID(m.Id)
	}
	parts := []settingsmerge.Part{{Text: r.texts[""]}}
	for _, l := range kept {
		switch {
		case l.ID == part:
			parts = append(parts, settingsmerge.Part{Layer: part, Text: own})
		case reach.Reaches(l.ID, m):
			parts = append(parts, settingsmerge.Part{Layer: l.ID, Text: r.texts[l.ID]})
		}
	}
	if !has {
		parts = append(parts, settingsmerge.Part{Layer: part, Text: own})
	}
	all, err := settingsmerge.Merge(parts)
	if err != nil {
		return errOwn
	}
	if !wholeimport.SettingsGive(read.Rendered, all.Merged, read.Text) {
		return errOwn
	}
	if !has {
		r.own[m.Id] = part
		r.made = append(r.made, m.Id)
	}
	r.texts[part] = own
	return nil
}
