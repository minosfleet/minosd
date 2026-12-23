package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// wantImportConflict holds a 409 of an import to the rule it names.
func wantImportConflict(t *testing.T, what string, status int, body []byte, why client.ConfigImportConflict) {
	t.Helper()
	wantStatus(t, what, status, http.StatusConflict, body)
	var p client.ConfigImportProblem
	if err := json.Unmarshal(body, &p); err != nil || p.Conflict != why {
		t.Errorf("%s: the conflict is not %s: %s", what, why, body)
	}
}

// importAddresses are the addresses of the machines of observation(), in
// its order: two control planes and a worker.
var importAddresses = []string{"10.5.0.2", "10.5.0.3", "10.5.0.4"}

// importedMachine is a machine's configuration as an agent sends it:
// the token and the machine's type stay on the machine.
func importedMachine(id, role, host, team string) intent.ImportMachine {
	text := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  network:\n    hostname: " + host +
		"\n  features:\n    hostDNS:\n      enabled: true\n  nodeLabels:\n    team: " + team + "\n"
	return intent.ImportMachine{ID: id, Role: role, Text: text}
}

// testConfigImports: an import is read by the agent, proposed as the whole
// configuration by part, and saved as one version of the whole form; an
// agent that does not read imports, or whose owner forbade them, fails it
// at once.
func testConfigImports(t *testing.T, h *harness) {
	ctx := context.Background()
	booted := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	observed := func(t *testing.T, name, setting string) client.Cluster {
		t.Helper()
		cl := attach(t, h, name)
		// The link names a machine by its address, which its id is made
		// of: each machine has its own.
		o := observation(cl.Id, booted)
		for i := range o.Machines {
			a := importAddresses[i]
			o.Machines[i].UID, o.Machines[i].Machine.Addresses = a, []string{a}
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SayConfigImport(cl.Id, setting); err != nil {
			t.Fatal(err)
		}
		return cl
	}
	create := func(t *testing.T, clusterID string, body client.ConfigImportCreate, key *string) *client.CreateConfigImportResponse {
		t.Helper()
		var params *client.CreateConfigImportParams
		if key != nil {
			params = &client.CreateConfigImportParams{IdempotencyKey: key}
		}
		resp, err := h.c.CreateConfigImportWithResponse(ctx, clusterID, params, body)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	t.Run("an agent that does not read imports, or is forbidden to, fails it at once", func(t *testing.T) {
		for setting, want := range map[string]client.ConfigImportFailure{"": client.ConfigImportFailureAgentTooOld, "forbidden": client.ConfigImportFailureImportForbidden} {
			cl := observed(t, "cfgimport-"+strings.ToLower(string(want)), setting)
			r := create(t, cl.Id, client.ConfigImportCreate{}, nil)
			wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
			if r.JSON201.State != client.ConfigImportStateFailed || r.JSON201.Failure == nil || *r.JSON201.Failure != want {
				t.Errorf("setting %q: the import is %+v, want failed %s", setting, r.JSON201, want)
			}
			if err := h.srv.ReadConfigImport(r.JSON201.Id, nil, nil); err == nil {
				t.Errorf("setting %q: a failed import was given to the agent", setting)
			}
		}
	})

	t.Run("the attachment says the agent's setting, and nothing for an agent that did not say", func(t *testing.T) {
		for setting, want := range map[string]*client.ConfigImportPermission{"": nil, "allowed": ptr(client.ConfigImportPermissionAllowed), "forbidden": ptr(client.ConfigImportPermissionForbidden)} {
			cl := observed(t, "cfgimport-attach-"+map[string]string{"": "none"}[setting]+setting, setting)
			got, err := h.c.GetClusterWithResponse(ctx, cl.Id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "get the cluster", got.StatusCode(), http.StatusOK, got.Body)
			have := got.JSON200.Attachment.ConfigImport
			if (have == nil) != (want == nil) || (have != nil && *have != *want) {
				t.Errorf("setting %q: the attachment says %v", setting, have)
			}
		}
	})

	t.Run("machines that are not of the cluster, or named twice, are refused", func(t *testing.T) {
		cl := observed(t, "cfgimport-bad-machines", "allowed")
		cp1 := memory.MachineID(cl.Id, importAddresses[0])
		empty := []string{}
		r := create(t, cl.Id, client.ConfigImportCreate{MachineIds: &empty}, nil)
		wantStatus(t, "create with no machine", r.StatusCode(), http.StatusBadRequest, r.Body)
		for _, ids := range [][]string{{cp1, cp1}, {"no-such-machine"}} {
			r := create(t, cl.Id, client.ConfigImportCreate{MachineIds: &ids}, nil)
			wantStatus(t, "create with machineIds", r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
		}
	})

	t.Run("read, proposed by part, saved whole", func(t *testing.T) {
		cl := observed(t, "cfgimport-ok", "allowed")
		cp1, cp2, w1 := memory.MachineID(cl.Id, importAddresses[0]), memory.MachineID(cl.Id, importAddresses[1]), memory.MachineID(cl.Id, importAddresses[2])
		key := "import-key-1"
		r := create(t, cl.Id, client.ConfigImportCreate{}, &key)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		ci := *r.JSON201
		if ci.State != client.ConfigImportStatePending || len(ci.Machines) != 0 || ci.MachineIds != nil {
			t.Fatalf("a new import: %+v", ci)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); !strings.HasSuffix(loc, "/config-imports/"+ci.Id) {
			t.Errorf("Location %q", loc)
		}
		again := create(t, cl.Id, client.ConfigImportCreate{}, &key)
		wantStatus(t, "replay", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != ci.Id {
			t.Errorf("a replay made another import: %s, %s", ci.Id, again.JSON201.Id)
		}
		other := create(t, cl.Id, client.ConfigImportCreate{MachineIds: &[]string{cp1}}, &key)
		wantStatus(t, "the same key with another body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)

		p, err := h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ci.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantImportConflict(t, "a proposal before the read", p.StatusCode(), p.Body, client.ConfigImportConflictNotReady)

		err = h.srv.ReadConfigImport(ci.Id, []intent.ImportMachine{
			importedMachine(cp1, "controlplane", "cp-1", "payments"),
			importedMachine(cp2, "controlplane", "cp-2", "payments"),
		}, map[string]server.ConfigImportMachineReason{w1: server.ConfigImportMachineReasonUnreachable})
		if err != nil {
			t.Fatal(err)
		}
		got, err := h.c.GetConfigImportWithResponse(ctx, cl.Id, ci.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", got.StatusCode(), http.StatusOK, got.Body)
		read := map[string]bool{}
		for _, m := range got.JSON200.Machines {
			read[m.MachineId] = m.Read
			if m.MachineId == w1 && (m.Reason == nil || *m.Reason != client.ConfigImportMachineReasonUnreachable) {
				t.Errorf("the worker is not said unreachable: %+v", m)
			}
		}
		if got.JSON200.State != client.ConfigImportStateReady || !read[cp1] || !read[cp2] || read[w1] || len(read) != 3 ||
			got.JSON200.ReadAt == nil || got.JSON200.ExpiresAt == nil {
			t.Fatalf("a read import: %s", got.Body)
		}

		p, err = h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ci.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "proposal", p.StatusCode(), http.StatusOK, p.Body)
		prop := *p.JSON200
		// What both control planes hold alike is the text; each hostname is
		// its machine's.
		if len(prop.Parts) != 3 || prop.Parts[0].Target != nil || len(prop.RefusedParts) != 0 || prop.ReplacesVersion != nil {
			t.Fatalf("the proposal: %s", p.Body)
		}
		if !strings.Contains(prop.Parts[0].Patches, "team: payments") || strings.Contains(prop.Parts[0].Patches, "hostname") ||
			!strings.Contains(prop.Parts[1].Patches+prop.Parts[2].Patches, "hostname: cp-1") {
			t.Errorf("the parts: %s", p.Body)
		}
		kept := map[string]client.ConfigImportKeptReason{}
		for _, k := range prop.Kept {
			kept[k.Path] = k.Reason
		}
		if kept["machine.token"] != client.ConfigImportKeptReasonSecret || kept["machine.type"] != client.ConfigImportKeptReasonIdentity {
			t.Errorf("kept: %+v", prop.Kept)
		}
		if strings.Join(prop.MachineIds, ",") != strings.Join(sortedStrings(cp1, cp2), ",") {
			t.Errorf("machineIds %v", prop.MachineIds)
		}

		stale := int64(7)
		s, err := h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.Id, nil, client.ConfigImportSave{IntentVersion: &stale})
		if err != nil {
			t.Fatal(err)
		}
		wantImportConflict(t, "a save that names a version the cluster does not have", s.StatusCode(), s.Body, client.ConfigImportConflictIntentChanged)
		saveKey := "save-key-1"
		s, err = h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.Id, &client.SaveConfigImportParams{IdempotencyKey: &saveKey}, client.ConfigImportSave{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "save", s.StatusCode(), http.StatusCreated, s.Body)
		if s.JSON201.Form != client.IntentFormWhole || s.JSON201.Patches == nil || *s.JSON201.Patches != prop.Parts[0].Patches {
			t.Errorf("the saved intent: %s", s.Body)
		}
		// The version covers the machines the import read, and no other.
		covered := slices.Sorted(slices.Values(prop.MachineIds))
		covers := func(what string, got *[]string) {
			t.Helper()
			if got == nil || !slices.Equal(slices.Sorted(slices.Values(*got)), covered) {
				t.Errorf("%s covers %v, want %v", what, got, covered)
			}
		}
		covers("the saved intent", s.JSON201.MachineIds)
		if slices.Contains(covered, w1) {
			t.Errorf("the version covers the machine the import did not read: %v", covered)
		}
		replay, err := h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.Id, &client.SaveConfigImportParams{IdempotencyKey: &saveKey}, client.ConfigImportSave{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "save replayed", replay.StatusCode(), http.StatusCreated, replay.Body)
		if replay.JSON201.Version != s.JSON201.Version {
			t.Errorf("a replayed save made version %d after %d", replay.JSON201.Version, s.JSON201.Version)
		}

		in, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "intent", in.StatusCode(), http.StatusOK, in.Body)
		if in.JSON200.Form != client.IntentFormWhole || in.JSON200.Patches == nil || in.JSON200.Refused != nil {
			t.Errorf("the intent read after the save: %s", in.Body)
		}
		layers, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "layers", layers.StatusCode(), http.StatusOK, layers.Body)
		if len(layers.JSON200.Items) != 2 {
			t.Errorf("layers after the save: %s", layers.Body)
		}
		for _, l := range layers.JSON200.Items {
			if l.Patches == nil || l.Refused != nil {
				t.Errorf("a layer of the whole form read as refused: %+v", l)
			}
		}
		version, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, s.JSON201.Version)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "version", version.StatusCode(), http.StatusOK, version.Body)
		if version.JSON200.Form != client.IntentFormWhole || version.JSON200.Patches == nil || version.JSON200.Layers == nil || len(*version.JSON200.Layers) != 2 {
			t.Errorf("the saved version: %s", version.Body)
		}
		covers("the saved version", version.JSON200.MachineIds)

		// A proposal now replaces that version; saving it again needs it.
		p, err = h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ci.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "proposal after the save", p.StatusCode(), http.StatusOK, p.Body)
		if p.JSON200.ReplacesVersion == nil || *p.JSON200.ReplacesVersion != s.JSON201.Version {
			t.Errorf("replacesVersion after the save: %s", p.Body)
		}
		s2, err := h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.Id, nil, client.ConfigImportSave{})
		if err != nil {
			t.Fatal(err)
		}
		wantImportConflict(t, "a save without the version the cluster has", s2.StatusCode(), s2.Body, client.ConfigImportConflictIntentChanged)
		s2, err = h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.Id, nil, client.ConfigImportSave{IntentVersion: &s.JSON201.Version})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a save of the current version", s2.StatusCode(), http.StatusCreated, s2.Body)
		if s2.JSON201.Version != s.JSON201.Version+1 {
			t.Errorf("the second save is version %d, want %d", s2.JSON201.Version, s.JSON201.Version+1)
		}

		// The whole form is edited in it: a text and a layer are read as the
		// whole form, and the intent keeps it.
		text := strings.Replace(prop.Parts[0].Patches, "team: payments", "team: other", 1)
		rep, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(s2.JSON201.Etag)}, client.ClusterIntentReplace{Patches: &text})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a text of the whole form edited", rep.StatusCode(), http.StatusOK, rep.Body)
		if rep.JSON200.Version != s2.JSON201.Version+1 || rep.JSON200.Form != client.IntentFormWhole {
			t.Errorf("the edited intent: %s", rep.Body)
		}
		covers("the intent after its text was edited", rep.JSON200.MachineIds)
		// A resolution and its plan name the current version. A path that is
		// no difference of the machines named, or a machine already in the
		// configuration, resolves nothing: 409 with its word (the in-memory
		// stand-in resolves nothing, notResolved), and the intent stays.
		conflictIn := func(what string, status int, body []byte, words ...client.ConfigImportConflict) {
			t.Helper()
			var p struct {
				Conflict client.ConfigImportConflict `json:"conflict"`
			}
			if status != http.StatusConflict || json.Unmarshal(body, &p) != nil || !slices.Contains(append(words, client.ConfigImportConflictNotResolved), p.Conflict) {
				t.Errorf("%s: %d %s, want 409 of %v", what, status, body, words)
			}
		}
		for _, c := range []struct {
			what  string
			res   client.ConfigImportResolution
			words []client.ConfigImportConflict
		}{
			{"a path that is no difference", client.ConfigImportResolution{IntentVersion: rep.JSON200.Version,
				Take: &[]client.ConfigImportTake{{Document: "v1alpha1", Path: "machine.nodeLabels.none", MachineIds: []string{cp1}}}},
				[]client.ConfigImportConflict{client.ConfigImportConflictNotADifference, client.ConfigImportConflictNotCompared}},
			{"a machine in the configuration", client.ConfigImportResolution{IntentVersion: rep.JSON200.Version, AddMachines: &[]string{cp2}},
				[]client.ConfigImportConflict{client.ConfigImportConflictMachineCovered}},
		} {
			pl, err := h.c.PlanConfigImportResolutionWithResponse(ctx, cl.Id, ci.Id, c.res)
			if err != nil {
				t.Fatal(err)
			}
			conflictIn("a plan of "+c.what, pl.StatusCode(), pl.Body, c.words...)
			rs, err := h.c.ResolveConfigImportWithResponse(ctx, cl.Id, ci.Id, nil, c.res)
			if err != nil {
				t.Fatal(err)
			}
			conflictIn("a resolution of "+c.what, rs.StatusCode(), rs.Body, c.words...)
		}
		if after, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id); err != nil || after.JSON200 == nil || after.JSON200.Version != rep.JSON200.Version {
			t.Errorf("a refused resolution changed the intent: %v", err)
		}
		// The text itself removes nothing: only a layer removes.
		removes := text + "---\napiVersion: v1alpha1\nkind: HostnameConfig\n$patch: delete\n"
		bad, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(rep.JSON200.Etag)}, client.ClusterIntentReplace{Patches: &removes})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a removal in the text of the whole form", bad.StatusCode(), http.StatusUnprocessableEntity, bad.Body)
		layers, err = h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		var first client.IntentLayer
		for _, l := range layers.JSON200.Items {
			if l.Patches != nil && strings.Contains(*l.Patches, "hostname: cp-1") {
				first = l
			}
		}
		if first.Id == "" {
			t.Fatalf("no layer of cp-1: %s", layers.Body)
		}
		removal := strings.Replace(*first.Patches, "machine:\n", "machine:\n  nodeLabels:\n    team:\n      $patch: delete\n", 1)
		lr, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, first.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(first.Etag)},
			client.IntentLayerWrite{Target: first.Target, Patches: removal})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a layer of the whole form that removes", lr.StatusCode(), http.StatusOK, lr.Body)
		in, err = h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		if in.JSON200.Version != rep.JSON200.Version+1 || in.JSON200.Form != client.IntentFormWhole {
			t.Errorf("the intent after a layer's edit: %s", in.Body)
		}
		covers("the intent after a layer's edit", in.JSON200.MachineIds)

		// Each machine's configuration, rendered from the parts that reach
		// it, each field with its part.
		render := func(machineID string) *client.RenderClusterIntentResponse {
			r, err := h.c.RenderClusterIntentWithResponse(ctx, cl.Id, machineID, nil)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		r1 := render(cp1)
		wantStatus(t, "the rendering of cp-1", r1.StatusCode(), http.StatusOK, r1.Body)
		got1 := *r1.JSON200
		if got1.MachineId != cp1 || got1.Version != in.JSON200.Version || !strings.Contains(got1.Text, "hostname: cp-1") ||
			strings.Contains(got1.Text, "team:") || len(got1.LabelLayerIds) != 0 {
			t.Errorf("the rendering of cp-1: %s", r1.Body)
		}
		from := map[string]string{}
		for _, f := range got1.Fields {
			from[f.Path] = ""
			if f.LayerId != nil {
				from[f.Path] = *f.LayerId
			}
		}
		if host, ok := from["machine.network.hostname"]; !ok || host != first.Id {
			t.Errorf("the hostname's part: %q (fields %+v)", host, got1.Fields)
		}
		// Each field names the line of the text that holds its key.
		textLines := strings.Split(got1.Text, "\n")
		for _, f := range got1.Fields {
			if f.Line == nil || int(*f.Line) > len(textLines) || !strings.Contains(textLines[*f.Line-1], ":") {
				t.Errorf("the line of %s %s: %v", f.Document, f.Path, f.Line)
			} else if f.Path == "machine.network.hostname" && strings.TrimSpace(textLines[*f.Line-1]) != "hostname: cp-1" {
				t.Errorf("the hostname is on line %d: %q", *f.Line, textLines[*f.Line-1])
			}
		}
		r2 := render(cp2)
		wantStatus(t, "the rendering of cp-2", r2.StatusCode(), http.StatusOK, r2.Body)
		if !strings.Contains(r2.JSON200.Text, "team: other") || strings.Contains(r2.JSON200.Text, "cp-1") {
			t.Errorf("the rendering of cp-2: %s", r2.Body)
		}
		wantStatus(t, "the rendering of no machine of the cluster", render("m-nowhere").StatusCode(), http.StatusNotFound, nil)
		plain := observed(t, "cfgimport-patches", "allowed")
		pt := "machine:\n  nodeLabels:\n    team: a\n"
		pc, err := h.c.CreateClusterIntentWithResponse(ctx, plain.Id, nil, client.ClusterIntentCreate{Patches: &pt})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an intent of the patches form", pc.StatusCode(), http.StatusCreated, pc.Body)
		pr, err := h.c.RenderClusterIntentWithResponse(ctx, plain.Id, cp1, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the rendering of the patches form", pr.StatusCode(), http.StatusConflict, pr.Body)

		// A layer may go; what is left is still the whole form.
		dl, err := h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, first.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a layer of the whole form deleted", dl.StatusCode(), http.StatusNoContent, dl.Body)
		in, err = h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		if in.JSON200.Version != rep.JSON200.Version+2 || in.JSON200.Form != client.IntentFormWhole {
			t.Errorf("the intent after a layer's delete: %s", in.Body)
		}
	})

	t.Run("listed newest first, deleted with its values", func(t *testing.T) {
		cl := observed(t, "cfgimport-list", "allowed")
		var ids []string
		for range 3 {
			r := create(t, cl.Id, client.ConfigImportCreate{}, nil)
			wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
			ids = append(ids, r.JSON201.Id)
		}
		l, err := h.c.ListConfigImportsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", l.StatusCode(), http.StatusOK, l.Body)
		if len(l.JSON200.Items) != 3 || l.JSON200.Items[0].Id != ids[2] || l.JSON200.Items[2].Id != ids[0] {
			t.Errorf("the list: %s", l.Body)
		}
		d, err := h.c.DeleteConfigImportWithResponse(ctx, cl.Id, ids[1])
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", d.StatusCode(), http.StatusNoContent, d.Body)
		d, err = h.c.DeleteConfigImportWithResponse(ctx, cl.Id, ids[1])
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete again", d.StatusCode(), http.StatusNotFound, d.Body)
		g, err := h.c.GetConfigImportWithResponse(ctx, cl.Id, ids[1])
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read a deleted import", g.StatusCode(), http.StatusNotFound, g.Body)
		p, err := h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ids[1], nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the proposal of a deleted import", p.StatusCode(), http.StatusNotFound, p.Body)
	})
}

// newConfigImport makes a cluster of its own whose agent read an import:
// the import is ready, with a proposal.
func newConfigImport(t *testing.T, h *harness, name string) client.ConfigImport {
	t.Helper()
	ctx := context.Background()
	cl := attach(t, h, name)
	o := observation(cl.Id, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	for i := range o.Machines {
		a := importAddresses[i]
		o.Machines[i].UID, o.Machines[i].Machine.Addresses = a, []string{a}
	}
	if err := h.srv.Observe(cl.Id, o); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.SayConfigImport(cl.Id, "allowed"); err != nil {
		t.Fatal(err)
	}
	r, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create a config import", r.StatusCode(), http.StatusCreated, r.Body)
	cp1, cp2, w1 := memory.MachineID(cl.Id, importAddresses[0]), memory.MachineID(cl.Id, importAddresses[1]), memory.MachineID(cl.Id, importAddresses[2])
	// With settings, so that the import is read as a description too.
	read := []intent.ImportMachine{
		importedMachine(cp1, "controlplane", "cp-1", "payments"),
		importedMachine(cp2, "controlplane", "cp-2", "payments"),
		importedMachine(w1, "worker", "w-1", "billing"),
	}
	for i := range read {
		read[i].Settings, read[i].Contract = "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", "1.14"
	}
	if err := h.srv.ReadConfigImport(r.JSON201.Id, read, nil); err != nil {
		t.Fatal(err)
	}
	return *r.JSON201
}

func sortedStrings(s ...string) []string {
	out := append([]string{}, s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
