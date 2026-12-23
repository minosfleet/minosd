package apiserver

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// The settings of a cluster are derived here from its published snapshot:
// per field the manage mode may change, the values the machines have, each
// in clear only where the link's check let one stand (its kind is safe by
// type and the text has the kind's form), and otherwise known only by the
// agent's keyed digest, which is used to count and never shown.

// What one view of the settings holds at most.
const (
	maxSettingsKept        = 4096
	maxSettingVariants     = 8
	maxVariantMachineIDs   = 16
	maxSettingsNotReadKept = 64
)

// settingAcc gathers one setting across the machines.
type settingAcc struct {
	document, path string
	names          []string
	variants       map[string]*variantAcc
}

type variantAcc struct {
	key      string
	kind     string
	value    *string
	machines []string
}

// variantKey tells values apart: a clear text by itself, a digest by its
// bytes, a withheld value by its reason.
func variantKey(v *linkv1alpha1.ObservedValue) (string, *string) {
	switch f := v.GetForm().(type) {
	case *linkv1alpha1.ObservedValue_Clear:
		s := f.Clear
		return "c" + s, &s
	case *linkv1alpha1.ObservedValue_Digest:
		return "d" + hex.EncodeToString(f.Digest), nil
	case *linkv1alpha1.ObservedValue_Withheld:
		return "w" + f.Withheld.String(), nil
	}
	return "-", nil
}

// sectionOf names the section of a setting: its document and the first two
// names of its path (one for a document other than the machine
// configuration).
func sectionOf(document string, names []string) string {
	n := 2
	if document != "v1alpha1" {
		n = 1
	}
	return document + " " + strings.Join(names[:min(n, len(names))], ".")
}

// SettingsOf derives the settings of a cluster from its view. Every value
// in it passed content.Check. machines give the role of each machine.
func SettingsOf(clusterID string, v View, machines []ObservedMachine) server.ClusterSettings {
	out := server.ClusterSettings{ClusterId: clusterID, Read: server.SettingsReadNotReported, NotRead: []string{}, Sections: []server.SettingsSection{}}
	read, notRead := map[string]bool{}, map[string]bool{}
	accs := map[[2]string]*settingAcc{}
	for _, p := range v.Problems {
		if p.GetWhat() != content.WhatSettings {
			continue
		}
		out.Read = server.SettingsReadReported
		if p.GetCode() == "too-many" {
			out.TooMany = true
			continue
		}
		if p.GetMachine() != "" {
			notRead[p.GetMachine()] = true
		}
	}
	for _, o := range v.Objects {
		document, ok := strings.CutPrefix(o.GetKind(), content.SettingsKindPrefix)
		if !ok {
			continue
		}
		out.Read = server.SettingsReadReported
		read[o.GetMachine()] = true
		id := MachineID(clusterID, o.GetMachine())
		for _, f := range o.GetFields() {
			k := [2]string{document, f.GetPath()}
			a := accs[k]
			if a == nil {
				if len(accs) >= maxSettingsKept {
					out.TooMany = true
					continue
				}
				names, ok := content.SettingPath(f.GetPath())
				if !ok {
					continue
				}
				a = &settingAcc{document: document, path: f.GetPath(), names: names, variants: map[string]*variantAcc{}}
				accs[k] = a
			}
			key, value := variantKey(f.GetValue())
			key = f.GetSetting() + "\x00" + key
			va := a.variants[key]
			if va == nil {
				va = &variantAcc{key: key, kind: f.GetSetting(), value: value}
				a.variants[key] = va
			}
			va.machines = append(va.machines, id)
		}
	}
	for m := range notRead {
		if !read[m] {
			out.NotRead = append(out.NotRead, MachineID(clusterID, m))
		}
	}
	slices.Sort(out.NotRead)
	if len(out.NotRead) > maxSettingsNotReadKept {
		out.NotRead = out.NotRead[:maxSettingsNotReadKept]
	}
	out.Machines = int32(len(read))
	roles := map[string]server.MachineRole{}
	inRole := map[server.MachineRole]int{}
	for _, m := range machines {
		if read[m.UID] {
			roles[MachineID(clusterID, m.UID)] = m.Machine.Role
			inRole[m.Machine.Role]++
		}
	}

	sections := map[string][]server.Setting{}
	for _, a := range accs {
		vs := make([]*variantAcc, 0, len(a.variants))
		total := 0
		for _, va := range a.variants {
			vs = append(vs, va)
			total += len(va.machines)
		}
		// The most common first; among as common, shown values by their
		// text, then the rest by their key, which shows nothing.
		slices.SortFunc(vs, func(x, y *variantAcc) int {
			if c := cmp.Compare(len(y.machines), len(x.machines)); c != 0 {
				return c
			}
			return cmp.Compare(x.key, y.key)
		})
		s := server.Setting{Document: a.document, Path: a.path, Kind: server.SettingKind(vs[0].kind), Machines: int32(total),
			Differs: int32(total - len(vs[0].machines)), MoreVariants: len(vs) > maxSettingVariants, Variants: []server.SettingVariant{}}
		for _, va := range vs[:min(len(vs), maxSettingVariants)] {
			sv := server.SettingVariant{Value: va.value, Machines: int32(len(va.machines)), MachineIds: []string{}}
			// The first variant's machines are named only when it is not the
			// value of every machine read: most settings are.
			if len(va.machines) < len(read) {
				sv.Role = roleHolding(va.machines, roles, inRole)
				ids := slices.Clone(va.machines)
				slices.Sort(ids)
				sv.MachineIds = ids[:min(len(ids), maxVariantMachineIDs)]
			}
			s.Variants = append(s.Variants, sv)
		}
		name := sectionOf(a.document, a.names)
		sections[name] = append(sections[name], s)
	}
	for name, ss := range sections {
		slices.SortFunc(ss, func(x, y server.Setting) int { return cmp.Compare(x.Path, y.Path) })
		out.Sections = append(out.Sections, server.SettingsSection{Name: name, Settings: ss})
	}
	slices.SortFunc(out.Sections, func(x, y server.SettingsSection) int { return cmp.Compare(x.Name, y.Name) })
	return out
}

// roleHolding is the role whose every machine read is among ids, when ids
// hold no other machine; nil otherwise. One edit for that role then changes
// the machines that have a value and no other.
func roleHolding(ids []string, roles map[string]server.MachineRole, inRole map[server.MachineRole]int) *server.MachineRole {
	role, ok := roles[ids[0]]
	if !ok || inRole[role] != len(ids) {
		return nil
	}
	for _, id := range ids {
		if roles[id] != role {
			return nil
		}
	}
	return &role
}

// nodeRoleSetting is where a machine's settings name the control plane's
// role label in its KubeNodeConfig.
const nodeRoleSetting = "labels{=node-role.kubernetes.io/control-plane}"

// RewriteFactsOf draws from a cluster's view what a rewrite of the intent's
// text decides on: every machine whose KubeNodeConfig holds the control
// plane's role label, by id, and whether the view can say so of every
// machine. A settings problem of any machine, or a view without settings,
// leaves the holders unknown; a problem of the member list (unreadable,
// cut at the bound on machines, a member without an address the agent may
// send) says a machine may be missing from the view altogether.
func RewriteFactsOf(clusterID string, v View) intent.RewriteFacts {
	f := intent.RewriteFacts{RoleHolders: []string{}, HoldersKnown: true, MembersRead: true}
	reported := false
	for _, p := range v.Problems {
		switch p.GetWhat() {
		case content.KindMember:
			f.MembersRead = false
		case content.WhatSettings:
			reported = true
			f.HoldersKnown = false
		}
	}
	for _, o := range v.Objects {
		document, ok := strings.CutPrefix(o.GetKind(), content.SettingsKindPrefix)
		if !ok {
			continue
		}
		reported = true
		if document != "KubeNodeConfig" {
			continue
		}
		for _, fl := range o.GetFields() {
			if fl.GetPath() == nodeRoleSetting {
				if id := MachineID(clusterID, o.GetMachine()); !slices.Contains(f.RoleHolders, id) {
					f.RoleHolders = append(f.RoleHolders, id)
				}
			}
		}
	}
	if !reported {
		f.HoldersKnown = false
	}
	slices.Sort(f.RoleHolders)
	f.Documents = documentsOf(clusterID, v)
	return f
}

// documentsOf are the kinds of the documents of each machine's
// configuration in a view, by machine id; a machine whose configuration
// the agent could not send whole has none.
func documentsOf(clusterID string, v View) map[string][]string {
	cut := map[string]bool{}
	for _, p := range v.Problems {
		if p.GetWhat() == content.WhatConfig {
			cut[p.GetMachine()] = true
		}
	}
	out := map[string][]string{}
	for _, o := range v.Objects {
		kind, ok := strings.CutPrefix(o.GetKind(), content.ConfigKindPrefix)
		if !ok || cut[o.GetMachine()] {
			continue
		}
		id := MachineID(clusterID, o.GetMachine())
		if !slices.Contains(out[id], kind) {
			out[id] = append(out[id], kind)
		}
	}
	for _, ks := range out {
		slices.Sort(ks)
	}
	return out
}

// GetClusterSettings reads the settings of a cluster.
func (s *Server) GetClusterSettings(ctx context.Context, req server.GetClusterSettingsRequestObject) (resp server.GetClusterSettingsResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !ok {
			resp = server.GetClusterSettings404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		doc, err := q.GetClusterSettings(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetClusterSettings200JSONResponse(server.ClusterSettings{
				ClusterId: req.ClusterId, Read: server.SettingsReadNotReported, NotRead: []string{}, Sections: []server.SettingsSection{},
			})
			return nil
		}
		if err != nil {
			return err
		}
		var c server.ClusterSettings
		if err := json.Unmarshal([]byte(doc.Doc), &c); err != nil {
			return fmt.Errorf("settings of cluster %s: %w", req.ClusterId, err)
		}
		resp = server.GetClusterSettings200JSONResponse(c)
		return nil
	})
	return resp, err
}

// maxImportValues is the most machine positions the facts of an import
// hold over all settings: 128 settings a machine at 256 machines (a
// machine of the stands sets about 50 of the fields the manage mode may
// change).
const maxImportValues = 128 * MaxViewMachines

// maxImportClearBytes is the most bytes of values in clear the facts of an
// import hold: the stored settings document stays a few MiB (measured in
// TestTheWorstSettingsDocumentFitsTheHub).
const maxImportClearBytes = 1 << 20

// ImportFactsOf draws from a cluster's view what an import of its
// configuration is made from: by setting, which machine has which value,
// each in clear only where the link's check let it stand. A machine with a
// settings problem is not read, and a problem of the member list says a
// machine may be missing; past the bounds the facts say TooMany.
func ImportFactsOf(clusterID string, v View) intent.ImportFacts {
	f := intent.ImportFacts{Machines: []string{}, NotRead: []string{}, MembersRead: true, Settings: []intent.ImportSetting{}}
	notRead := map[string]bool{}
	for _, p := range v.Problems {
		switch p.GetWhat() {
		case content.KindMember:
			f.MembersRead = false
		case content.WhatSettings:
			if p.GetMachine() == "" {
				f.TooMany = true
				continue
			}
			notRead[MachineID(clusterID, p.GetMachine())] = true
		}
	}
	read := map[string]bool{}
	for _, o := range v.Objects {
		if strings.HasPrefix(o.GetKind(), content.SettingsKindPrefix) {
			if id := MachineID(clusterID, o.GetMachine()); !notRead[id] {
				read[id] = true
			}
		}
	}
	for id := range read {
		f.Machines = append(f.Machines, id)
	}
	slices.Sort(f.Machines)
	for id := range notRead {
		f.NotRead = append(f.NotRead, id)
	}
	slices.Sort(f.NotRead)
	at := make(map[string]int, len(f.Machines))
	for i, id := range f.Machines {
		at[id] = i
	}
	type vkey struct{ kind, key string }
	settings := map[[2]string]*intent.ImportSetting{}
	values := map[[2]string]map[vkey]int{}
	held, clearBytes := 0, 0
	for _, o := range v.Objects {
		document, ok := strings.CutPrefix(o.GetKind(), content.SettingsKindPrefix)
		if !ok {
			continue
		}
		m, ok := at[MachineID(clusterID, o.GetMachine())]
		if !ok {
			continue
		}
		for _, fl := range o.GetFields() {
			k := [2]string{document, fl.GetPath()}
			s := settings[k]
			if s == nil {
				if len(settings) >= maxSettingsKept {
					f.TooMany = true
					continue
				}
				names, ok := content.SettingPath(fl.GetPath())
				if !ok {
					continue
				}
				s = &intent.ImportSetting{Document: document, Path: fl.GetPath(), Values: []intent.ImportValue{}}
				if !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "#") }) {
					s.Names = names
				}
				settings[k] = s
				values[k] = map[vkey]int{}
			}
			if held++; held > maxImportValues {
				f.TooMany = true
				continue
			}
			key, value := variantKey(fl.GetValue())
			vk := vkey{fl.GetSetting(), key}
			i, ok := values[k][vk]
			if !ok && value != nil {
				if clearBytes += len(*value); clearBytes > maxImportClearBytes {
					f.TooMany = true
					continue
				}
			}
			if !ok {
				i = len(s.Values)
				values[k][vk] = i
				s.Values = append(s.Values, intent.ImportValue{Kind: fl.GetSetting(), Clear: value, Machines: []int{}})
			}
			s.Values[i].Machines = append(s.Values[i].Machines, m)
		}
	}
	// Past a bound the facts are of no use to an import, which needs all of
	// them: only that is kept.
	if f.TooMany {
		return f
	}
	for _, s := range settings {
		f.Settings = append(f.Settings, *s)
	}
	slices.SortFunc(f.Settings, func(a, b intent.ImportSetting) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Path, b.Path))
	})
	return f
}
