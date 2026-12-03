package apiserver

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// importCluster is a cluster of three control planes and nine workers as
// its agent reports their settings: values in clear equal on every
// machine, on a role, on some machines of a role and on one machine;
// digests; an image; a map key held only as a digest.
func importCluster() (View, []server.Machine, map[string]bool) {
	const clusterID = "cl-import"
	var objects []*linkv1alpha1.ObservedObject
	var machines []server.Machine
	cps := map[string]bool{}
	for i := 1; i <= 12; i++ {
		addr := fmt.Sprintf("10.0.0.%d", i)
		cp := i <= 3
		role := server.Worker
		if cp {
			role, cps[addr] = server.Controlplane, true
		}
		machines = append(machines, server.Machine{Id: MachineID(clusterID, addr), Role: role})
		zone := []string{"a", "b", "c"}[i%3]
		legacy := []*linkv1alpha1.ObservedField{
			settingField("machine.features.hostDNS.enabled", "bool", clearValue("true")),
			settingField("machine.features.kubePrism.port", "number", clearValue("7445")),
			settingField("machine.kubelet.extraArgs{=max-pods}", "text", digestOf(1)),
			settingField("machine.kubelet.image", "enum", clearValue("ghcr.io/siderolabs/kubelet:v1.35.1")),
			settingField("machine.nodeLabels{=topology.kubernetes.io/zone}", "label", clearValue(zone)),
		}
		if cp {
			legacy = append(legacy, settingField("machine.features.nodeAddressSortAlgorithm", "enum", clearValue("v2")))
		} else {
			legacy = append(legacy, settingField("machine.nodeTaints{=dedicated}", "taint", clearValue("batch:NoSchedule")))
		}
		// One worker differs from the others: a machine of its own.
		if i == 12 {
			legacy = append(legacy, settingField("machine.nodeLabels{#0123456789abcdef0123456789abcdef}", "label", clearValue("x")))
		}
		disabled := "false"
		if i == 7 {
			disabled = "true"
		}
		legacy = append(legacy, settingField("machine.time.disabled", "bool", clearValue(disabled)))
		sortFields(legacy)
		objects = append(objects, &linkv1alpha1.ObservedObject{Machine: addr, Kind: "settings/v1alpha1", Fields: legacy})
		if cp {
			objects = append(objects, &linkv1alpha1.ObservedObject{Machine: addr, Kind: "settings/KubeNodeConfig", Fields: []*linkv1alpha1.ObservedField{
				settingField("labels{=node-role.kubernetes.io/control-plane}", "label", clearValue("")),
			}})
		}
	}
	return View{Objects: objects}, machines, cps
}

func sortFields(fs []*linkv1alpha1.ObservedField) {
	for i := range fs {
		for j := i + 1; j < len(fs); j++ {
			if fs[j].GetPath() < fs[i].GetPath() {
				fs[i], fs[j] = fs[j], fs[i]
			}
		}
	}
}

// ownValues are a machine's values in clear as the report has them, by
// document and field names, less what an import leaves out.
func ownValues(t *testing.T, v View, addr string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, o := range v.Objects {
		if o.GetMachine() != addr {
			continue
		}
		document := strings.TrimPrefix(o.GetKind(), "settings/")
		for _, f := range o.GetFields() {
			c, ok := f.GetValue().GetForm().(*linkv1alpha1.ObservedValue_Clear)
			if !ok || strings.Contains(f.GetPath(), "{#") || strings.HasSuffix(f.GetPath(), ".image") {
				continue
			}
			out[document+" "+strings.NewReplacer("{=", ".", "}", "").Replace(f.GetPath())] = c.Clear
		}
	}
	return out
}

// TestTheProposalGivesEveryMachineItsOwnValues: the parts of a proposal,
// taken together as the agent takes an intent (compare.Effective, in the
// order the parts take effect), give every machine exactly its own values
// in clear: none missing, none of another machine.
func TestTheProposalGivesEveryMachineItsOwnValues(t *testing.T) {
	const clusterID = "cl-import"
	v, machines, cps := importCluster()
	facts := ImportFactsOf(clusterID, v)
	got, why := intent.Proposal(clusterID, &facts, machines, time.Now())
	if why != "" {
		t.Fatalf("no proposal: %s", why)
	}
	if len(got.RefusedParts) != 0 {
		t.Fatalf("refused parts: %+v", got.RefusedParts)
	}
	addrOf := map[string]string{}
	for i := 1; i <= 12; i++ {
		addr := fmt.Sprintf("10.0.0.%d", i)
		addrOf[MachineID(clusterID, addr)] = addr
	}
	var in linkclient.Intent
	roleLayers, machineLayers := 0, 0
	for i, p := range got.Parts {
		if p.Target == nil {
			in.Patches = p.Patches
			continue
		}
		l := linkclient.Layer{ID: fmt.Sprintf("ly-%03d", i), Patches: p.Patches}
		kind, _ := p.Target.Discriminator()
		switch kind {
		case string(server.IntentLayerTargetRole):
			r, _ := p.Target.AsIntentLayerRoleTarget()
			l.Rank, l.Role = linkclient.RankRole, string(r.Role)
			roleLayers++
		case string(server.IntentLayerTargetMachine):
			m, _ := p.Target.AsIntentLayerMachineTarget()
			l.Rank, l.Machine = linkclient.RankMachine, addrOf[m.MachineId]
			machineLayers++
		default:
			t.Fatalf("a part with the target %s", kind)
		}
		in.Layers = append(in.Layers, l)
	}
	// The zone differs inside each role, and machine.time.disabled among
	// the workers: every machine has a layer of its own.
	if in.Patches == "" || roleLayers != 2 || machineLayers != 12 {
		t.Fatalf("a text: %v, %d role layers, %d machine layers", in.Patches != "", roleLayers, machineLayers)
	}
	parts, err := compare.Parts(in)
	if err != nil {
		t.Fatalf("the agent cannot read the proposal: %v", err)
	}
	for _, addr := range addrOf {
		leaves, _, err := compare.Effective(parts, compare.Facts{Address: addr, ControlPlane: cps[addr], RoleKnown: true})
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		effective := map[string]string{}
		for _, l := range leaves {
			document := l.Kind
			if document == "" {
				document = "v1alpha1"
			}
			effective[document+" "+strings.Join(l.Names, ".")] = fmt.Sprint(l.Value)
		}
		if want := ownValues(t, v, addr); !maps.Equal(effective, want) {
			t.Errorf("%s gets\n %v\nwant\n %v", addr, effective, want)
		}
	}
	left := map[string]server.IntentImportLeftOutReason{}
	for _, l := range got.LeftOut {
		left[l.Path] = l.Reason
	}
	if left["machine.kubelet.extraArgs{=max-pods}"] != server.IntentImportLeftOutReasonDigest || left["machine.kubelet.image"] != server.IntentImportLeftOutReasonImage ||
		left["machine.nodeLabels{#0123456789abcdef0123456789abcdef}"] != server.IntentImportLeftOutReasonDigest || len(left) != 3 {
		t.Errorf("left out: %v", left)
	}
}

// TestImportFactsSayWhatWasNotRead: a machine with a problem of its
// settings is not read, and a problem of the member list says a machine
// may be missing.
func TestImportFactsSayWhatWasNotRead(t *testing.T) {
	v, _, _ := importCluster()
	v.Problems = []*linkv1alpha1.Problem{{Machine: "10.0.0.4", What: "settings", Code: "too-many"}}
	f := ImportFactsOf("cl-import", v)
	if len(f.Machines) != 11 || len(f.NotRead) != 1 || f.NotRead[0] != MachineID("cl-import", "10.0.0.4") || !f.MembersRead {
		t.Fatalf("machines %d, not read %v, members read %v", len(f.Machines), f.NotRead, f.MembersRead)
	}
	v.Problems = []*linkv1alpha1.Problem{{What: "talos/member", Code: "read-failed"}}
	if f := ImportFactsOf("cl-import", v); f.MembersRead {
		t.Fatal("a member list not read is not said")
	}
}
