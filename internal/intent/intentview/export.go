package intentview

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// The export renders a cluster's intent as description files, the inverse
// of DescribedTarget's rendering: the intent's own text as a layer `to:
// all`, a role layer as `to: {role}`, a layer for one machine (by its id
// or by keys the agent matched) as `to: {machine}`, every machine the hub
// sees listed and matched by its host name, or its address when the name
// did not leave the cluster in clear or is shared. An intent of the
// settings form is a description over a generated base: its contract, the
// machines it covers and no other, and its texts with their tags; the
// cluster's endpoint is not among what a hub knows, so none is named. What
// has no place in the format (the whole form, a labels layer, removals, a
// text the hub now refuses, a layer whose machine cannot be named) is left
// out and said, never guessed.

// ExportFile is the description file's path among an export's files.
const ExportFile = "cluster.yaml"

// ErrNoVersions is returned when no machine of the cluster reports a
// released Talos version, or none a released kubelet version: the files
// would name none.
var ErrNoVersions = errors.New("no machine of the cluster reports a released Talos version, or none a released kubelet version (vX.Y.Z), which the description names")

// Export is a cluster's intent as description files.
type Export struct {
	// Files are the description file first, then the layer files it
	// names, each with its text.
	Files   []server.DescriptionFile
	Omitted []server.DescriptionExportOmitted
	// IntentVersion is the intent's version; 0 when there is none.
	IntentVersion int64
}

// ExportOf renders the intent in (nil for none) with its layers, for the
// cluster named name whose machines are machines. The layers are as the
// API lists them, Matched given for a match layer; their order is the
// order they take effect, whatever order they come in.
func ExportOf(name string, in *server.ClusterIntent, layers []server.IntentLayer, machines []server.Machine) (Export, error) {
	from := "Exported by the hub from the cluster's intent"
	if in != nil && in.Version > 0 {
		from += fmt.Sprintf(", version %d", in.Version)
	}
	return exportFrom(from, name, in, layers, machines)
}

// ErrNoSettings is returned for an import whose read gives no settings, or
// some this hub refuses: the proposal says which.
var ErrNoSettings = errors.New("the read gives no settings to describe: the proposal in the settings form says why")

// ExportOfImport renders the settings an import proposes (its proposal in
// that form) as the export of an intent of those settings would be: over a
// generated base, with the machines read. version is the intent's version a
// push replaces; 0 when there is none.
func ExportOfImport(name string, p server.ConfigImportProposal, version int64, machines []server.Machine) (Export, error) {
	if p.Form != server.IntentFormSettings || p.Contract == nil || p.Settings == nil || p.Settings.State != server.ConfigImportSettingsReady || len(p.RefusedParts) > 0 {
		return Export{}, ErrNoSettings
	}
	in := &server.ClusterIntent{Version: version, Form: p.Form, Contract: p.Contract, MachineIds: &p.MachineIds}
	var layers []server.IntentLayer
	for i, part := range p.Parts {
		text := part.Patches
		if part.Target == nil {
			in.Patches = &text
			continue
		}
		layers = append(layers, server.IntentLayer{Id: fmt.Sprintf("part-%d", i), Target: *part.Target, Patches: &text, Position: int32(i)})
	}
	return exportFrom("Written by the hub from its read of the machines at "+p.ReadAt.UTC().Format("2006-01-02 15:04 UTC"), name, in, layers, machines)
}

// exportFrom is the export, its first line saying what it is made from.
func exportFrom(from, name string, in *server.ClusterIntent, layers []server.IntentLayer, machines []server.Machine) (Export, error) {
	var out Export
	talos, kube := newest(machines)
	if talos == "" || kube == "" {
		return out, ErrNoVersions
	}
	omit := func(o server.DescriptionExportOmission, layerID, machineID, detail string) {
		v := server.DescriptionExportOmitted{Omission: o, Detail: detail}
		if layerID != "" {
			v.LayerId = &layerID
		}
		if machineID != "" {
			v.MachineId = &machineID
		}
		out.Omitted = append(out.Omitted, v)
	}

	settings := in != nil && in.Form == server.IntentFormSettings
	refuses, lists := refusesPatches, func(string) bool { return true }
	gone := "is not one the hub sees in the cluster now, or has no name to export"
	if settings {
		refuses = func(text string) bool { return text != "" && CheckSettingsText(text) != nil }
		gone = "is not one the settings cover and the hub sees in the cluster now, or has no name to export"
		var covered []string
		if in.MachineIds != nil {
			covered = *in.MachineIds
		}
		lists = func(id string) bool { return slices.Contains(covered, id) }
		if !slices.ContainsFunc(machines, func(m server.Machine) bool { return lists(m.Id) }) {
			omit(server.ExportOmittedNoMachineCovered, "", "", "the settings cover no machine of the cluster, and a description over a generated base names each machine it covers")
		}
	}
	listed, names := exportMachines(machines, lists, omit)
	f := exportDoc{APIVersion: "minosd.io/v1alpha1", Kind: "Cluster"}
	f.Metadata.Name = nameOf(name, "cluster")
	f.Spec.Versions = exportVersions{Talos: talos, Kubernetes: kube, Contract: semver.MajorMinor(talos)}
	f.Spec.Base = "imported"
	if settings {
		f.Spec.Base = "generated"
		if in.Contract != nil {
			f.Spec.Versions.Contract = "v" + string(*in.Contract)
		}
	}
	f.Spec.Machines = listed

	var texts []server.DescriptionFile
	used := map[string]bool{}
	add := func(to any, base, text string) {
		path := "patches/" + base + ".yaml"
		for n := 2; used[path]; n++ {
			path = fmt.Sprintf("patches/%s-%d.yaml", base, n)
		}
		used[path] = true
		f.Spec.Layers = append(f.Spec.Layers, exportLayer{To: to, File: path})
		texts = append(texts, server.DescriptionFile{Path: path, Text: &text})
	}

	if in != nil {
		out.IntentVersion = in.Version
		switch in.Form {
		case server.IntentFormWhole:
			omit(server.ExportOmittedWholeForm, "", "", "the intent is the machines' whole configuration; a description renders the patches form, so nothing of it is exported")
			layers = nil
		default:
			text := ""
			if in.Patches != nil {
				text = *in.Patches
			}
			switch {
			case in.Removals != nil && len(*in.Removals) > 0:
				omit(server.ExportOmittedRemovals, "", "", "the intent's own text removes fields (the revert of an apply), which a description cannot say: its text is not exported")
			case refuses(text):
				omit(server.ExportOmittedRefusedText, "", "", "this hub now refuses the intent's own text: replace it in the intent first")
			case strings.TrimSpace(text) != "":
				add(exportAll, "all", text)
			}
		}
	}

	type ordered struct {
		l    server.IntentLayer
		t    LayerTarget
		rank int
	}
	var ls []ordered
	for _, l := range layers {
		t, problem := ReadTarget(l.Target)
		if problem != "" {
			// A kept target is read before it is kept: one that cannot be
			// read now is said, never guessed.
			omit(server.ExportOmittedRefusedText, l.Id, "", "this hub cannot read the layer's target")
			continue
		}
		ls = append(ls, ordered{l, t, t.Rank})
	}
	slices.SortStableFunc(ls, func(a, b ordered) int {
		switch {
		case a.rank != b.rank:
			return a.rank - b.rank
		case a.l.Position != b.l.Position:
			return int(a.l.Position) - int(b.l.Position)
		}
		return strings.Compare(a.l.Id, b.l.Id)
	})
	for _, o := range ls {
		l := o.l
		text := ""
		if l.Patches != nil {
			text = *l.Patches
		}
		switch {
		case l.Removals != nil && len(*l.Removals) > 0:
			omit(server.ExportOmittedRemovals, l.Id, "", "the layer removes fields (the revert of an apply), which a description cannot say")
			continue
		case l.Refused != nil || refuses(text):
			omit(server.ExportOmittedRefusedText, l.Id, "", "this hub now refuses the layer's text: replace it in the intent first")
			continue
		}
		switch {
		case o.rank == RankRole:
			r, _ := l.Target.AsIntentLayerRoleTarget()
			// Not controlplane.yaml or worker.yaml: repositories that keep
			// talosctl's outputs out of git ignore those names anywhere.
			add(map[string]string{"role": string(r.Role)}, "role-"+string(r.Role), text)
		case o.rank == RankLabels:
			omit(server.ExportOmittedLabelsLayer, l.Id, "", "a layer for node labels: a description has no group by labels yet")
		case o.t.Match != nil:
			id := ""
			if l.Matched != nil && l.Matched.State == server.IntentMatchMatched && len(l.Matched.MachineIds) == 1 {
				id = l.Matched.MachineIds[0]
			}
			if id == "" {
				omit(server.ExportOmittedMatchUnresolved, l.Id, "", "the layer names its machine by keys that the agent has not matched to one machine of the cluster")
				continue
			}
			if n, ok := names[id]; ok {
				add(map[string]string{"machine": n}, "machines/"+n, text)
			} else {
				omit(server.ExportOmittedMachineGone, l.Id, "", "the machine the layer's keys matched "+gone)
			}
		default:
			if n, ok := names[o.t.MachineID]; ok {
				add(map[string]string{"machine": n}, "machines/"+n, text)
			} else {
				omit(server.ExportOmittedMachineGone, l.Id, "", "the layer's machine "+gone)
			}
		}
	}

	head := "# " + from + ". Review it before you push.\n"
	if len(out.Omitted) > 0 {
		head += "# Partial: what was left out is listed in the export's answer.\n"
	}
	if settings {
		head += "# Only the machines the settings cover are listed. Set spec.endpoint before you\n# render it: the hub does not know the cluster's endpoint, and a push needs none.\n"
	}
	doc, err := yaml.Marshal(&f)
	if err != nil {
		return Export{}, err
	}
	text := head + string(doc)
	out.Files = append([]server.DescriptionFile{{Path: ExportFile, Text: &text}}, texts...)
	if out.Omitted == nil {
		out.Omitted = []server.DescriptionExportOmitted{}
	}
	return out, nil
}

// exportAll is the target `all`.
const exportAll = "all"

type (
	exportDoc struct {
		APIVersion string `yaml:"apiVersion"`
		Kind       string `yaml:"kind"`
		Metadata   struct {
			Name string `yaml:"name"`
		} `yaml:"metadata"`
		Spec exportSpec `yaml:"spec"`
	}
	exportSpec struct {
		Versions exportVersions  `yaml:"versions"`
		Base     string          `yaml:"base"`
		Machines []exportMachine `yaml:"machines,omitempty"`
		Layers   []exportLayer   `yaml:"layers,omitempty"`
	}
	exportVersions struct {
		Talos      string `yaml:"talos"`
		Kubernetes string `yaml:"kubernetes"`
		Contract   string `yaml:"contract"`
	}
	exportMachine struct {
		Name  string            `yaml:"name"`
		Match map[string]string `yaml:"match,flow"`
		Role  string            `yaml:"role"`
	}
	exportLayer struct {
		To   any    `yaml:"to"`
		File string `yaml:"file"`
	}
)

// refusesPatches says whether the hub refuses a text of the patches form.
func refusesPatches(text string) bool {
	if text == "" {
		return false
	}
	_, refused := core.Check(text)
	return len(refused) > 0
}

// newest gives the newest Talos and Kubernetes versions the machines run,
// in the form vX.Y.Z; empty when none reports one.
func newest(machines []server.Machine) (talos, kube string) {
	pick := func(cur, v string) string {
		if !releaseForm.MatchString(v) {
			return cur
		}
		if cur == "" || semver.Compare(v, cur) > 0 {
			return v
		}
		return cur
	}
	for _, m := range machines {
		talos = pick(talos, m.Versions.Talos)
		if m.Versions.Kubelet != nil {
			kube = pick(kube, *m.Versions.Kubelet)
		}
	}
	return talos, kube
}

var (
	releaseForm = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	// exportName is the description's rule for a name.
	exportName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)
	notName    = regexp.MustCompile(`[^a-z0-9.-]+`)
)

// nameOf makes s a name the description takes, or fallback.
func nameOf(s, fallback string) string {
	s = notName.ReplaceAllString(strings.ToLower(s), "-")
	if len(s) > 63 {
		s = s[:63]
	}
	s = strings.Trim(s, ".-")
	if !exportName.MatchString(s) {
		return fallback
	}
	return s
}

// exportMachines lists the machines under unique names, each matched by
// its host name, or by its address where the hub shows it by its address
// (realHost) or the name is shared, also as another machine's first label;
// names maps a machine's id to its name. A machine with neither is said.
// Only the machines lists takes are listed; a name is shared also with one
// that is not, since the agent matches among all.
func exportMachines(machines []server.Machine, lists func(id string) bool, omit func(server.DescriptionExportOmission, string, string, string)) ([]exportMachine, map[string]string) {
	hosts := map[string]int{}
	for _, m := range machines {
		// Counted without case: two names that differ only in it are
		// both matched by address, the safer way.
		full := strings.ToLower(m.Hostname)
		hosts[full]++
		// A key of the short name matches a machine of the full name too.
		if short, _, more := strings.Cut(full, "."); more {
			hosts[short]++
		}
	}
	sorted := slices.Clone(machines)
	slices.SortStableFunc(sorted, func(a, b server.Machine) int {
		if a.Role != b.Role {
			// Control planes first, as an owner reads a cluster.
			if a.Role == server.Controlplane {
				return -1
			}
			if b.Role == server.Controlplane {
				return 1
			}
		}
		return strings.Compare(a.Hostname+"\x00"+a.Id, b.Hostname+"\x00"+b.Id)
	})
	var out []exportMachine
	names := map[string]string{}
	taken := map[string]bool{}
	for i, m := range sorted {
		if !lists(m.Id) {
			continue
		}
		match := map[string]string{}
		if k, problem := machinekeys.Check(machinekeys.Keys{Hostname: m.Hostname}); realHost(m) && hosts[strings.ToLower(m.Hostname)] == 1 && problem == "" {
			match["hostname"] = k.Hostname
		} else if len(m.Addresses) > 0 {
			if k, problem := machinekeys.Check(machinekeys.Keys{Address: m.Addresses[0]}); problem == "" {
				match["address"] = k.Address
			}
		}
		if len(match) == 0 {
			omit(server.ExportOmittedMachineWithoutKey, "", m.Id, "the machine has no host name and no address the hub could name it by: it is not listed")
			continue
		}
		role := "worker"
		if m.Role == server.Controlplane {
			role = "controlplane"
		}
		named := match["hostname"]
		if named == "" {
			named = match["address"]
		}
		base := nameOf(named, fmt.Sprintf("machine-%d", i+1))
		n := base
		for k := 2; taken[n]; k++ {
			// Room for the suffix: a cut name would come back taken.
			n = nameOf(fmt.Sprintf("%s-%d", strings.TrimRight(base[:min(len(base), 56)], ".-"), k), fmt.Sprintf("machine-%d-%d", i+1, k))
		}
		taken[n] = true
		names[m.Id] = n
		out = append(out, exportMachine{Name: n, Match: match, Role: role})
	}
	return out, names
}

// realHost says whether a machine's host name is one Talos gave it: the
// hub shows a machine whose name did not leave its cluster in clear by
// its address, which no machine has as its host name.
func realHost(m server.Machine) bool {
	if m.Hostname == "" || slices.Contains(m.Addresses, m.Hostname) {
		return false
	}
	_, err := netip.ParseAddr(m.Hostname)
	return err != nil
}
