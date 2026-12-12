package history

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// MaxUpgradeChanges is the most of its own changes an upgrade's entry
// lists; the rest are counted.
const MaxUpgradeChanges = 100

// moves are the configuration fields an upgrade of each kind changes, as
// the observed changes name them: the 1.14 document's field and the
// v1alpha1 field.
var moves = map[server.UpgradeKind][]string{
	server.UpgradeKindKubernetes: {
		"KubeAPIServerConfig.image", "cluster.apiServer.image",
		"KubeControllerManagerConfig.image", "cluster.controllerManager.image",
		"KubeSchedulerConfig.image", "cluster.scheduler.image",
		"KubeProxyConfig.image", "cluster.proxy.image",
		"KubeletConfig.image", "machine.kubelet.image",
	},
	server.UpgradeKindTalos: {"machine.install.image"},
}

// ownChanges maps the id of each observed change that is an upgrade
// request's own to that request's id. A change is a request's own when it
// is of a machine the request reported, was observed in that machine's
// step (CoverBefore before it began to CoverAfter after it ended, or now),
// modified or added a field the request's kind moves, and its new value is
// an image whose tag is the request's version, or begins with it and a
// hyphen. A Kubernetes request's try taken back is its own too: on a
// machine whose step failed, a modification of such a field from an image
// of the request's version to any other value. Of several requests, the
// latest made.
func ownChanges(changes []server.Change, upgrades []server.UpgradeRequest, now time.Time) map[string]string {
	out := map[string]string{}
	for _, c := range changes {
		if c.MachineId == nil || c.Kind == server.Removed || c.After == nil {
			continue
		}
		best, bestAt := "", time.Time{}
		for _, r := range upgrades {
			if !slices.Contains(moves[r.Kind], c.Path) || !(imageOf(*c.After, r.ToVersion) || takenBack(r, c)) || !inStep(r, *c.MachineId, c.ObservedAt, now) {
				continue
			}
			if best == "" || r.CreatedAt.After(bestAt) {
				best, bestAt = r.Id, r.CreatedAt
			}
		}
		if best != "" {
			out[c.Id] = best
		}
	}
	return out
}

// takenBack says whether c undoes a Kubernetes request's try on a machine
// whose step failed: Talos, or the agent, set the field back from the
// request's version once the try did not pass its gates. The rollback of a
// Talos upgrade boots the previous system and changes no field.
func takenBack(r server.UpgradeRequest, c server.Change) bool {
	if r.Kind != server.UpgradeKindKubernetes || c.Kind != server.Modified || c.Before == nil || !imageOf(*c.Before, r.ToVersion) || imageOf(*c.After, r.ToVersion) {
		return false
	}
	for _, m := range r.Machines {
		if m.MachineId != nil && *m.MachineId == *c.MachineId && m.State == server.MachineUpgradeFailed {
			return true
		}
	}
	return false
}

// imageOf says whether an observed value is, in clear, an image whose tag
// is version or begins with version and a hyphen. An image pinned by digest
// says nothing of its version.
func imageOf(v server.ObservedValue, version string) bool {
	if d, err := v.Discriminator(); err != nil || d != "clear" || version == "" {
		return false
	}
	c, err := v.AsClearValue()
	if err != nil || strings.Contains(c.Text, "@") {
		return false
	}
	image := c.Text
	i := strings.LastIndex(image, ":")
	if i <= 0 || i < strings.LastIndex(image, "/") {
		return false
	}
	tag := image[i+1:]
	return tag == version || strings.HasPrefix(tag, version+"-")
}

// inStep says whether at is in the time of the machine's step of the
// request.
func inStep(r server.UpgradeRequest, machine string, at, now time.Time) bool {
	for _, m := range r.Machines {
		if m.MachineId == nil || *m.MachineId != machine || m.StartedAt == nil {
			continue
		}
		end := now
		switch {
		case m.EndedAt != nil:
			end = *m.EndedAt
		case r.EndedAt != nil:
			end = *r.EndedAt
		}
		if !at.Before(m.StartedAt.Add(-CoverBefore)) && !at.After(end.Add(CoverAfter)) {
			return true
		}
	}
	return false
}

// upgradeEntries are the upgrade requests' entries, each with its own
// changes and a count of the entries of changes in its time that are not.
func upgradeEntries(upgrades []server.UpgradeRequest, changes []server.Change, owner map[string]string, groups []changeGroup, n Namer, now time.Time) ([]Entry, error) {
	mine := map[string][]server.Change{}
	for _, c := range changes {
		if id := owner[c.Id]; id != "" {
			mine[id] = append(mine[id], c)
		}
	}
	out := make([]Entry, 0, len(upgrades))
	for _, r := range upgrades {
		cs := mine[r.Id]
		slices.SortFunc(cs, func(a, b server.Change) int {
			return cmp.Or(a.ObservedAt.Compare(b.ObservedAt), cmp.Compare(*a.MachineId, *b.MachineId), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Id, b.Id))
		})
		e := server.HistoryUpgradeEntry{Kind: server.HistoryEntryUpgrade, Id: r.Id, At: r.CreatedAt, Request: r, Changes: []server.HistoryUpgradeChange{}}
		for _, c := range cs {
			if len(e.Changes) == MaxUpgradeChanges {
				e.ChangesLeftOut++
				continue
			}
			e.Changes = append(e.Changes, server.HistoryUpgradeChange{MachineId: *c.MachineId, At: c.ObservedAt.UTC(), Path: c.Path, Name: n.path(c.Path)})
		}
		for _, g := range groups {
			if g.upgrade == "" && g.machine != "" && inStep(r, g.machine, g.At, now) {
				e.NotItsOwn++
			}
		}
		var item server.HistoryEntry
		if err := item.FromHistoryUpgradeEntry(e); err != nil {
			return nil, err
		}
		out = append(out, Entry{ID: r.Id, At: r.CreatedAt, Kind: server.HistoryKindUpgrade, Item: item})
	}
	return out, nil
}
