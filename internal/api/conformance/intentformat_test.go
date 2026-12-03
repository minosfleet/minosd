package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

// formatReasons are the reasons of a format's refusals.
func formatReasons(f *client.IntentFormat) []client.IntentFormatRefusalReason {
	var out []client.IntentFormatRefusalReason
	for _, r := range f.Refusals {
		out = append(out, r.Reason)
	}
	return out
}

// settingsWith is a settings report of every machine of a cluster that has
// the given v1alpha1 paths set.
func settingsWith(machines int32, paths ...string) *server.ClusterSettings {
	s := &server.ClusterSettings{Read: server.SettingsReadReported, Machines: machines, NotRead: []string{}, Sections: []server.SettingsSection{}}
	for _, p := range paths {
		s.Sections = append(s.Sections, server.SettingsSection{Name: "v1alpha1 " + p, Settings: []server.Setting{{Document: "v1alpha1", Path: p, Kind: server.SettingKindLabel, Machines: machines,
			Variants: []server.SettingVariant{{Value: ptr("x"), Machines: machines, MachineIds: []string{}}}}}})
	}
	return s
}

// withRole adds to a report the control planes' role label in their
// KubeNodeConfig, as Talos 1.14 writes it, on n machines.
func withRole(s *server.ClusterSettings, n int32) *server.ClusterSettings {
	s.Sections = append(s.Sections, server.SettingsSection{Name: "KubeNodeConfig labels", Settings: []server.Setting{{Document: "KubeNodeConfig",
		Path: "labels{=node-role.kubernetes.io/control-plane}", Kind: server.SettingKindLabel, Machines: n,
		Variants: []server.SettingVariant{{Value: ptr(""), Machines: n, MachineIds: []string{}}}}}})
	return s
}

func testIntentFormat(t *testing.T, h *harness) {
	ctx := context.Background()
	booted := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	// observed attaches a cluster whose machines are on the Talos versions
	// given (control planes first), with the settings given.
	// holders are the agent's machines (uuid-cp-1, uuid-cp-2, uuid-w-1)
	// whose KubeNodeConfig holds the control plane's role label; nil gives
	// no facts at all.
	type facts struct {
		holders      []string
		membersShort bool
	}
	observedWith := func(t *testing.T, name string, settings *server.ClusterSettings, f *facts, talos ...string) client.Cluster {
		t.Helper()
		cl := attach(t, h, name)
		o := observation(cl.Id, booted)
		o.Machines = o.Machines[:len(talos)]
		for i := range o.Machines {
			o.Machines[i].Machine.Versions.Talos = talos[i]
		}
		o.Settings = settings
		if f != nil {
			o.Rewrite = &intentview.RewriteFacts{RoleHolders: []string{}, HoldersKnown: true, MembersRead: !f.membersShort}
			for _, uid := range f.holders {
				o.Rewrite.RoleHolders = append(o.Rewrite.RoleHolders, memory.MachineID(cl.Id, uid))
			}
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
		return cl
	}
	bothControlPlanes := &facts{holders: []string{"uuid-cp-1", "uuid-cp-2"}}
	observed := func(t *testing.T, name string, settings *server.ClusterSettings, talos ...string) client.Cluster {
		t.Helper()
		return observedWith(t, name, settings, bothControlPlanes, talos...)
	}
	format := func(t *testing.T, clusterID string, req client.IntentFormatRequest) *client.FormatIntentTextResponse {
		t.Helper()
		resp, err := h.c.FormatIntentTextWithResponse(ctx, clusterID, req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	empty := attach(t, h, "formatted-empty")
	mixed := observed(t, "formatted-mixed", settingsWith(3), "v1.14.5", "v1.14.5", "v1.13.12")
	clean := observed(t, "formatted-clean", withRole(settingsWith(3, "machine.kubelet.extraArgs{=max-pods}"), 2), "v1.14.5", "v1.14.5", "v1.14.5")
	// Neither the old fields nor a KubeNodeConfig on its control planes:
	// first configured on Talos 1.7, or nodeLabels removed by the owner.
	bare := observedWith(t, "formatted-bare", settingsWith(3), &facts{}, "v1.14.5", "v1.14.5", "v1.14.5")
	half := observedWith(t, "formatted-half", withRole(settingsWith(3), 1), &facts{holders: []string{"uuid-cp-1"}}, "v1.14.5", "v1.14.5", "v1.14.5")
	// As many holders as control planes, but one is the worker: cp-2 is bare.
	hidden := observedWith(t, "formatted-hidden", withRole(settingsWith(3), 2), &facts{holders: []string{"uuid-cp-1", "uuid-w-1"}}, "v1.14.5", "v1.14.5", "v1.14.5")
	short := observedWith(t, "formatted-short", withRole(settingsWith(3), 2), &facts{holders: []string{"uuid-cp-1", "uuid-cp-2"}, membersShort: true}, "v1.14.5", "v1.14.5", "v1.14.5")
	nofacts := observedWith(t, "formatted-nofacts", withRole(settingsWith(3), 2), nil, "v1.14.5", "v1.14.5", "v1.14.5")
	carrying := observed(t, "formatted-carrying", settingsWith(3, "machine.nodeLabels{=node.kubernetes.io/exclude-from-external-load-balancers}"), "v1.14.5", "v1.14.5", "v1.14.5")
	unreported := observed(t, "formatted-unreported", nil, "v1.14.5", "v1.14.5", "v1.14.5")
	old := observed(t, "formatted-old", settingsWith(3), "v1.13.12", "v1.13.12", "v1.13.12")
	beta := observed(t, "formatted-beta", settingsWith(2), "v1.14.5", "v1.14.0-beta.1")

	const labels = "machine:\n  nodeLabels:\n    tier: web # the web tier\n"

	t.Run("layout and schema order answer the new text and its changes", func(t *testing.T) {
		resp := format(t, empty.Id, client.IntentFormatRequest{Action: client.IntentFormatLayout, Patches: "machine:\n    sysctls:\n        a: '1' # one\n"})
		wantStatus(t, "layout", resp.StatusCode(), http.StatusOK, resp.Body)
		f := resp.JSON200
		if f.Patches == nil || *f.Patches != "machine:\n  sysctls:\n    a: \"1\" # one\n" || len(f.Refusals) != 0 || len(f.Changes) != 1 || f.Changes[0].Kind != client.IntentFormatChangeLayout {
			t.Errorf("layout: %s", resp.Body)
		}
		resp = format(t, empty.Id, client.IntentFormatRequest{Action: client.IntentFormatSchemaOrder, Patches: "cluster:\n  apiServer:\n    extraArgs:\n      a: \"1\"\nmachine:\n  sysctls:\n    a: \"1\"\n"})
		wantStatus(t, "schema order", resp.StatusCode(), http.StatusOK, resp.Body)
		f = resp.JSON200
		if f.Patches == nil || !strings.HasPrefix(*f.Patches, "machine:") || len(f.Changes) != 1 || f.Changes[0].Kind != client.IntentFormatChangeFieldOrdered {
			t.Errorf("schema order: %s", resp.Body)
		}
	})

	t.Run("a text that needs nothing comes back as it was sent, with no change", func(t *testing.T) {
		const text = "machine:\n  sysctls:\n    a: \"1\"\n"
		resp := format(t, empty.Id, client.IntentFormatRequest{Action: client.IntentFormatLayout, Patches: text})
		wantStatus(t, "layout", resp.StatusCode(), http.StatusOK, resp.Body)
		if f := resp.JSON200; f.Patches == nil || *f.Patches != text || len(f.Changes) != 0 {
			t.Errorf("unchanged: %s", resp.Body)
		}
	})

	t.Run("a rewrite on one line of 1.14 that no machine carries the old fields on moves them and is validated", func(t *testing.T) {
		resp := format(t, clean.Id, client.IntentFormatRequest{Action: client.IntentFormatRewrite, Patches: labels})
		wantStatus(t, "rewrite", resp.StatusCode(), http.StatusOK, resp.Body)
		f := resp.JSON200
		want := "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web # the web tier\n"
		if f.Patches == nil || *f.Patches != want || len(f.Refusals) != 0 {
			t.Fatalf("rewrite: %s", resp.Body)
		}
		if f.TalosLine == nil || *f.TalosLine != "1.14" || f.Validation == nil || len(f.Validation.Lines) != 1 || !f.Validation.Lines[0].Validated {
			t.Errorf("rewrite: no validation for 1.14: %s", resp.Body)
		}
		var ks []client.IntentFormatChangeKind
		for _, c := range f.Changes {
			ks = append(ks, c.Kind)
		}
		if !slices.Contains(ks, client.IntentFormatChangeFieldMoved) || !slices.Contains(ks, client.IntentFormatChangeNote) {
			t.Errorf("rewrite: changes %q", ks)
		}
	})

	t.Run("a rewrite is refused with its reason", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			cluster string
			text    string
			want    client.IntentFormatRefusalReason
		}{
			{"mixed lines", mixed.Id, labels, client.IntentFormatMixedLines},
			{"a line before 1.14", old.Id, labels, client.IntentFormatLineTooOld},
			{"a pre-release of 1.14.0", beta.Id, labels, client.IntentFormatLineTooOld},
			{"no machines", empty.Id, labels, client.IntentFormatNoMachines},
			{"machines that carry an old field", carrying.Id, labels, client.IntentFormatUpgradedMachines},
			{"settings not reported", unreported.Id, labels, client.IntentFormatUpgradedMachines},
			{"control planes whose role label Talos adds itself", bare.Id, labels, client.IntentFormatNodeRoleImplicit},
			{"one control plane of two with the label in a KubeNodeConfig", half.Id, labels, client.IntentFormatNodeRoleImplicit},
			{"a worker holding the label beside a bare control plane", hidden.Id, labels, client.IntentFormatNodeRoleImplicit},
			{"a member list not read whole", short.Id, labels, client.IntentFormatNodeRoleImplicit},
			{"no facts of the label", nofacts.Id, labels, client.IntentFormatNodeRoleImplicit},
			{"a change of meaning", clean.Id, "cluster:\n  allowSchedulingOnControlPlanes: true\n" + labels, client.IntentFormatChangesMeaning},
			{"a key set two ways", clean.Id, labels + "---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: db\n", client.IntentFormatConflictingValues},
			{"a result Talos refuses", clean.Id, "machine:\n  nodeTaints:\n    dedicated: \"web:NoSuchEffect\"\n", client.IntentFormatInvalidResult},
		} {
			resp := format(t, c.cluster, client.IntentFormatRequest{Action: client.IntentFormatRewrite, Patches: c.text})
			wantStatus(t, c.name, resp.StatusCode(), http.StatusOK, resp.Body)
			f := resp.JSON200
			if got := formatReasons(f); !slices.Equal(got, []client.IntentFormatRefusalReason{c.want}) || f.Patches != nil || len(f.Changes) != 0 {
				t.Errorf("%s: %s", c.name, resp.Body)
			}
		}
	})

	t.Run("a rewrite follows the agent's state as the API shows it", func(t *testing.T) {
		m, ok := h.srv.(*memory.Server)
		if !ok {
			t.Skip("the hub's state goes stale with time: internal/hub/apiserver tests it with its clock")
		}
		for _, state := range []server.AttachmentState{server.AttachmentStateStale, server.AttachmentStateDisconnected} {
			cl := observed(t, "formatted-"+string(state), withRole(settingsWith(3), 2), "v1.14.5", "v1.14.5", "v1.14.5")
			if err := m.SetAttachmentState(cl.Id, state); err != nil {
				t.Fatal(err)
			}
			resp := format(t, cl.Id, client.IntentFormatRequest{Action: client.IntentFormatRewrite, Patches: labels})
			wantStatus(t, string(state), resp.StatusCode(), http.StatusOK, resp.Body)
			if got := formatReasons(resp.JSON200); !slices.Equal(got, []client.IntentFormatRefusalReason{client.IntentFormatAgentNotConnected}) {
				t.Errorf("%s: %s", state, resp.Body)
			}
		}
	})

	t.Run("a text a save refuses is refused the same way", func(t *testing.T) {
		resp := format(t, clean.Id, client.IntentFormatRequest{Action: client.IntentFormatLayout, Patches: "cluster:\n  secret: c2VjcmV0LXZhbHVl\n"})
		wantStatus(t, "refused", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		if r := resp.ApplicationproblemJSON422.Refused; r == nil || len(*r) != 1 || (*r)[0].Reason != client.RedactedPath {
			t.Errorf("refused: %s", resp.Body)
		}
		if strings.Contains(string(resp.Body), "c2VjcmV0") {
			t.Errorf("the refusal repeats the value: %s", resp.Body)
		}
		resp = format(t, clean.Id, client.IntentFormatRequest{Action: client.IntentFormatRewrite, Patches: "machine:\n  nodeLabels: &l\n    a: b\n  nodeAnnotations: *l\n"})
		wantStatus(t, "an alias", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
	})

	t.Run("a machine target that names no machine of the cluster, and a cluster that does not exist", func(t *testing.T) {
		resp := format(t, clean.Id, client.IntentFormatRequest{Action: client.IntentFormatRewrite, Patches: labels, Target: ptr(machineTarget(t, "m-nowhere"))})
		wantStatus(t, "a machine of no cluster", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		resp = format(t, "cl-nowhere", client.IntentFormatRequest{Action: client.IntentFormatLayout, Patches: labels})
		wantStatus(t, "no cluster", resp.StatusCode(), http.StatusNotFound, resp.Body)
	})

	t.Run("nothing is kept", func(t *testing.T) {
		got, err := h.c.GetClusterIntentWithResponse(ctx, clean.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the intent after formats", got.StatusCode(), http.StatusNotFound, got.Body)
	})
}
