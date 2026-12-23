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
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// testConfigImportDescription: the settings an import proposes are given
// as description files over a generated base, also of a cluster that has a
// description over an imported one, and nothing is saved by the read.
func testConfigImportDescription(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "converted")
	o := observation(cl.Id, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	for i := range o.Machines {
		o.Machines[i].UID, o.Machines[i].Machine.Addresses = importAddresses[i], []string{importAddresses[i]}
	}
	if err := h.srv.Observe(cl.Id, o); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.SayConfigImport(cl.Id, "allowed"); err != nil {
		t.Fatal(err)
	}
	pushed, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, client.ClusterDescriptionWrite{File: "cluster.yaml", Files: []client.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr("apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: converted}\nspec:\n  base: imported\n  versions: {talos: v1.14.5, kubernetes: v1.35.1, contract: v1.14}\n" +
			"  machines:\n    - {name: cp-1, match: {hostname: cp-1}, role: controlplane}\n  layers:\n    - {to: all, file: all.yaml}\n")},
		{Path: "all.yaml", Text: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "push of the old description", pushed.StatusCode(), http.StatusCreated, pushed.Body)
	was, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
	if err != nil || was.JSON200 == nil {
		t.Fatalf("the intent: %v %s", err, was.Body)
	}

	made := func() string {
		t.Helper()
		r, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "import", r.StatusCode(), http.StatusCreated, r.Body)
		return r.JSON201.Id
	}
	files := func(id string) *client.GetConfigImportDescriptionResponse {
		t.Helper()
		r, err := h.c.GetConfigImportDescriptionWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := files("ci-none")
	wantStatus(t, "of no import", r.StatusCode(), http.StatusNotFound, r.Body)
	cp1, w1 := memory.MachineID(cl.Id, importAddresses[0]), memory.MachineID(cl.Id, importAddresses[2])
	const all, worker = "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n    vm.max_map_count: \"262144\"\n"
	read := func(id string, contract string) {
		t.Helper()
		a, b := importedMachine(cp1, "controlplane", "cp-1", "payments"), importedMachine(w1, "worker", "w-1", "payments")
		a.Settings, a.Contract, b.Settings, b.Contract = all, contract, worker, contract
		if contract == "" {
			a.Settings, b.Settings = "", ""
		}
		if err := h.srv.ReadConfigImport(id, []intent.ImportMachine{a, b}, map[string]server.ConfigImportMachineReason{memory.MachineID(cl.Id, importAddresses[1]): server.ConfigImportMachineReasonUnreachable}); err != nil {
			t.Fatal(err)
		}
	}

	id := made()
	r = files(id)
	wantImportConflict(t, "before the read", r.StatusCode(), r.Body, client.ConfigImportConflictNotReady)
	read(id, "")
	r = files(id)
	wantImportConflict(t, "of a read without settings", r.StatusCode(), r.Body, client.ConfigImportConflictSettingsNotReady)

	// Settings that hold what no intent may: no files, and none of it said.
	for name, held := range map[string]string{
		"a token":      "machine:\n  token: s3cr3t.s3cr3ts3cr3ts3cr\n",
		"the identity": "cluster:\n  id: s3cr3ts3cr3t\n",
	} {
		id = made()
		m := importedMachine(cp1, "controlplane", "cp-1", "payments")
		m.Settings, m.Contract = held, "1.14"
		if err := h.srv.ReadConfigImport(id, []intent.ImportMachine{m}, nil); err != nil {
			t.Fatal(err)
		}
		r = files(id)
		wantImportConflict(t, "of settings with "+name, r.StatusCode(), r.Body, client.ConfigImportConflictSettingsNotReady)
		if strings.Contains(string(r.Body), "s3cr3t") {
			t.Errorf("settings with %s: the answer says it: %s", name, r.Body)
		}
	}

	id = made()
	read(id, "1.14")
	// Another cluster's path does not lead to it.
	other := attach(t, h, "not-converted")
	x, err := h.c.GetConfigImportDescriptionWithResponse(ctx, other.Id, id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "by another cluster's path", x.StatusCode(), http.StatusNotFound, x.Body)
	r = files(id)
	wantStatus(t, "the files", r.StatusCode(), http.StatusOK, r.Body)
	ex := *r.JSON200
	if ex.File != "cluster.yaml" || ex.Partial || ex.IntentVersion == nil || *ex.IntentVersion != was.JSON200.Version {
		t.Errorf("the answer: %s", r.Body)
	}
	var texts []string
	for _, f := range ex.Files {
		texts = append(texts, *f.Text)
	}
	for _, want := range []string{"base: generated", "contract: v1.14", "cp-1", "w-1", "from its read of the machines at"} {
		if !strings.Contains(texts[0], want) {
			t.Errorf("the description does not hold %q:\n%s", want, texts[0])
		}
	}
	// The machine the import could not read is not described.
	if strings.Contains(texts[0], "cp-2") {
		t.Errorf("a machine not read is described:\n%s", texts[0])
	}
	if !slices.Contains(texts, all) || !strings.Contains(strings.Join(texts[1:], ""), "vm.max_map_count") {
		t.Errorf("the layers: %q", texts[1:])
	}
	now, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
	if err != nil || now.JSON200 == nil || now.JSON200.Version != was.JSON200.Version || now.JSON200.Form != was.JSON200.Form {
		t.Errorf("the read changed the intent: %v %s", err, now.Body)
	}
}
