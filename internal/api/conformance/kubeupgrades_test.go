package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// kubeObservation is observation's cluster running Kubernetes k everywhere:
// every kubelet, and the three static pods of the control plane, all
// ready, so that the hub can judge a request of kind kubernetes.
func kubeObservation(clusterID string, k string) memory.Observation {
	obs := observation(clusterID, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))
	obs.KubernetesVersion = k
	// Each machine at an address of its own, the name a request gives it
	// (kubeMachine).
	for i := range obs.Machines {
		addr := kubeAddresses[i]
		obs.Machines[i].UID, obs.Machines[i].Machine.Addresses = addr, []string{addr}
		obs.Machines[i].Machine.Versions.Kubelet = ptr(k)
	}
	for i := range obs.Health.EtcdMembers {
		obs.Health.EtcdMembers[i].MachineId = ptr(memory.MachineID(clusterID, kubeAddresses[i]))
	}
	obs.Components = &server.ClusterComponents{Kubernetes: server.KubernetesComponentsReadRead, TalosNotRead: []server.TalosComponentPart{}, Components: []server.Component{
		{Name: "kube-apiserver", Kind: server.StaticPod, Source: server.Talos, Versions: []string{k}, Images: []string{"registry.k8s.io/kube-apiserver:" + k}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy},
		{Name: "kube-controller-manager", Kind: server.StaticPod, Source: server.Talos, Versions: []string{k}, Images: []string{"registry.k8s.io/kube-controller-manager:" + k}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy},
		{Name: "kube-scheduler", Kind: server.StaticPod, Source: server.Talos, Versions: []string{k}, Images: []string{"registry.k8s.io/kube-scheduler:" + k}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy},
	}}
	return obs
}

// kubeAddresses are the addresses of kubeObservation's machines: two
// control planes, then the worker.
var kubeAddresses = []string{"10.5.0.11", "10.5.0.12", "10.5.0.13"}

// testKubernetesUpgrades holds both implementations to the same answers for
// kind kubernetes: the targets read of that kind, the conflict of an agent
// that does not run them, each rule the hub judges from the view, and a
// request made, read, replayed and canceled. Two control planes on Talos
// v1.14.5 and a worker on v1.13.12; memory.KubernetesVersions as the list.
func testKubernetesUpgrades(t *testing.T, h *harness) {
	ctx := context.Background()
	kube := client.UpgradeKindKubernetes
	cl := attach(t, h, "upgrade-kubernetes")
	if err := h.srv.Observe(cl.Id, kubeObservation(cl.Id, "v1.35.1")); err != nil {
		t.Fatal(err)
	}
	cp1, cp2, w1 := memory.MachineID(cl.Id, kubeAddresses[0]), memory.MachineID(cl.Id, kubeAddresses[1]), memory.MachineID(cl.Id, kubeAddresses[2])
	read := func(clusterID string) client.UpgradeTargets {
		t.Helper()
		r, err := h.c.GetUpgradeTargetsWithResponse(ctx, clusterID, &client.GetUpgradeTargetsParams{Kind: &kube})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read upgrade targets of kind kubernetes", r.StatusCode(), http.StatusOK, r.Body)
		return *r.JSON200
	}
	check := func(what string, got client.UpgradeCheck, result client.UpgradeCheckResult, reason client.UpgradeCheckReason) {
		t.Helper()
		if got.Result != result || got.Reason != reason {
			t.Errorf("%s: %s %s, want %s %s", what, got.Result, got.Reason, result, reason)
		}
	}
	create := func(clusterID string, key *string, body client.UpgradeRequestCreate) *client.CreateUpgradeRequestResponse {
		t.Helper()
		var params *client.CreateUpgradeRequestParams
		if key != nil {
			params = &client.CreateUpgradeRequestParams{IdempotencyKey: key}
		}
		r, err := h.c.CreateUpgradeRequestWithResponse(ctx, clusterID, params, body)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	manage := func(clusterID string) {
		t.Helper()
		cur, err := h.c.GetClusterWithResponse(ctx, clusterID)
		if err != nil || cur.JSON200 == nil {
			t.Fatal(err)
		}
		c := *cur.JSON200
		set, err := h.c.ReplaceClusterWithResponse(ctx, c.Id, &client.ReplaceClusterParams{IfMatch: quoted(c.Etag)},
			client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptr(client.OnRequest)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "apply onRequest", set.StatusCode(), http.StatusOK, set.Body)
		if err := h.srv.SetAgentMode(clusterID, true, true); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("the targets of kind kubernetes: the next minor and the newest patch, with their checks", func(t *testing.T) {
		got := read(cl.Id)
		if got.Kind != kube || got.ClusterId != cl.Id || got.Source != client.TalosVersionSourceFile || !got.ListedAt.Equal(memory.KubernetesVersions.ListedAt) || got.Stale || got.ObservedAt == nil {
			t.Errorf("the answer's own fields: %+v", got)
		}
		want := []client.UpgradeNotChecked{client.UpgradeNotCheckedRemovedApis, client.UpgradeNotCheckedDisruptionBudgets, client.UpgradeNotCheckedRemovedFlags, client.UpgradeNotCheckedImageSignatures}
		if !slices.Equal(got.NotChecked, want) {
			t.Errorf("notChecked %v, want %v", got.NotChecked, want)
		}
		// Every version after the lowest: v1.38.1 and v1.37.x are more than
		// a minor on, greyed with the next minor's newest to go through;
		// v1.34.9 is older and never listed.
		var names []string
		for _, v := range got.Versions {
			names = append(names, v.Version+" "+string(v.Relation))
		}
		if !slices.Equal(names, []string{"v1.38.1 other", "v1.37.3 other", "v1.37.2 other", "v1.36.7 nextMinor", "v1.35.11 patch", "v1.35.2 patch"}) {
			t.Fatalf("versions %v", names)
		}
		for _, v := range got.Versions[:3] {
			check(v.Version+" path", v.Checks.Path, client.UpgradeCheckFail, client.UpgradeCheckReasonSkipsMinor)
			if v.Via == nil || *v.Via != "v1.36.7" {
				t.Errorf("%s: via %v, want v1.36.7", v.Version, v.Via)
			}
		}
		for _, v := range got.Versions[3:] {
			if v.Via != nil {
				t.Errorf("%s: via %q on a version a request may name", v.Version, *v.Via)
			}
			check(v.Version+" path", v.Checks.Path, client.UpgradeCheckPass, client.UpgradeCheckReasonSupported)
			check(v.Version+" kubernetes", v.Checks.Kubernetes, client.UpgradeCheckPass, client.UpgradeCheckReasonSupported)
			// No machine reboots: two control planes are not said.
			check(v.Version+" etcd", v.Checks.Etcd, client.UpgradeCheckPass, client.UpgradeCheckReasonHealthy)
			check(v.Version+" agent", v.Checks.Agent, client.UpgradeCheckFail, client.UpgradeCheckReasonApplyOff)
		}
		// The read of kind talos is the default, and says its kind.
		r, err := h.c.GetUpgradeTargetsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read upgrade targets", r.StatusCode(), http.StatusOK, r.Body)
		if r.JSON200.Kind != client.UpgradeKindTalos {
			t.Errorf("the default read is of kind %s, want talos", r.JSON200.Kind)
		}
	})

	t.Run("an agent that does not say it runs upgrades of Kubernetes is never given one", func(t *testing.T) {
		manage(cl.Id)
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
		check("agent", read(cl.Id).Versions[0].Checks.Agent, client.UpgradeCheckFail, client.UpgradeCheckReasonAgentCannotUpgradeKubernetes)
		r := create(cl.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7"})
		wantUpgradeConflict(t, "an agent without the word", r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotUpgradeKubernetes)
		// The options of kind talos are refused before the agent is asked.
		for name, body := range map[string]client.UpgradeRequestCreate{
			"a schematic":               {Kind: kube, ToVersion: "v1.36.7", Schematic: ptr("376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba")},
			"two control planes":        {Kind: kube, ToVersion: "v1.36.7", AllowTwoControlPlanes: ptr(true)},
			"an override, no schematic": {Kind: kube, ToVersion: "v1.36.7", SchematicOverride: ptr(true)},
		} {
			r := create(cl.Id, nil, body)
			wantUpgradeRule(t, name, r.StatusCode(), r.Body, client.UpgradeRuleTalosOnly)
		}
	})

	t.Run("each rule the hub judges from the view", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesKubernetes(cl.Id); err != nil {
			t.Fatal(err)
		}
		check("agent", read(cl.Id).Versions[0].Checks.Agent, client.UpgradeCheckPass, client.UpgradeCheckReasonRunsUpgrades)
		for _, c := range []struct {
			name string
			body client.UpgradeRequestCreate
			rule client.UpgradeCreateRule
		}{
			{"older than every machine", client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.34.9"}, client.UpgradeRuleWouldDowngrade},
			{"two minors on", client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.37.3"}, client.UpgradeRuleSkipsMinor},
			{"a worker before its control planes", client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", MachineIds: &[]string{w1}}, client.UpgradeRuleControlPlanesFirst},
			{"one control plane of two", client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", MachineIds: &[]string{cp1, w1}}, client.UpgradeRuleControlPlanesFirst},
		} {
			r := create(cl.Id, nil, c.body)
			wantUpgradeRule(t, c.name, r.StatusCode(), r.Body, c.rule)
		}
	})

	t.Run("made, read, replayed and canceled", func(t *testing.T) {
		key := "kube-upgrade-1"
		body := client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", MachineIds: &[]string{cp1, cp2}}
		r := create(cl.Id, &key, body)
		wantStatus(t, "an upgrade request of kind kubernetes", r.StatusCode(), http.StatusCreated, r.Body)
		got := *r.JSON201
		if got.Kind != kube || got.ToVersion != "v1.36.7" || got.State != client.UpgradePending || got.Schematic != nil || got.SchematicOverride || got.AllowTwoControlPlanes ||
			got.MachineIds == nil || !slices.Equal(*got.MachineIds, []string{cp1, cp2}) {
			t.Errorf("the request as made: %+v", got)
		}
		again := create(cl.Id, &key, body)
		wantStatus(t, "the same create again", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != got.Id {
			t.Errorf("the replay made %s, want %s", again.JSON201.Id, got.Id)
		}
		one, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, got.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", one.StatusCode(), http.StatusOK, one.Body)
		if one.JSON200.Kind != kube || one.JSON200.ToVersion != "v1.36.7" {
			t.Errorf("read back: %+v", *one.JSON200)
		}
		c, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, got.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
		if c.JSON200.State != client.UpgradeCanceled {
			t.Errorf("after the cancel: %s", c.JSON200.State)
		}
	})

	t.Run("a version the Talos of a machine does not support", func(t *testing.T) {
		// On Kubernetes v1.36.7, v1.37.3 is the next minor: Talos v1.14.5
		// supports it, the worker's v1.13.12 does not.
		other := attach(t, h, "upgrade-kubernetes-talos")
		if err := h.srv.Observe(other.Id, kubeObservation(other.Id, "v1.36.7")); err != nil {
			t.Fatal(err)
		}
		manage(other.Id)
		if err := h.srv.SetAgentUpgradesKubernetes(other.Id); err != nil {
			t.Fatal(err)
		}
		got := read(other.Id)
		i := slices.IndexFunc(got.Versions, func(v client.UpgradeTarget) bool { return v.Version == "v1.37.3" })
		if i < 0 {
			t.Fatalf("versions %+v, want v1.37.3 among them", got.Versions)
		}
		check("kubernetes", got.Versions[i].Checks.Kubernetes, client.UpgradeCheckFail, client.UpgradeCheckReasonNotSupported)
		r := create(other.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.37.3"})
		wantUpgradeRule(t, "every machine", r.StatusCode(), r.Body, client.UpgradeRuleTalosNotSupported)
		// The control planes run a Talos that supports it, and the request
		// is refused all the same: the cluster is judged as a whole, as the
		// agent judges it. Nothing is opened by either.
		ocp1, ocp2 := memory.MachineID(other.Id, kubeAddresses[0]), memory.MachineID(other.Id, kubeAddresses[1])
		r = create(other.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.37.3", MachineIds: &[]string{ocp1, ocp2}})
		wantUpgradeRule(t, "the control planes", r.StatusCode(), r.Body, client.UpgradeRuleTalosNotSupported)
		open, err := h.c.ListUpgradeRequestsWithResponse(ctx, other.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the list", open.StatusCode(), http.StatusOK, open.Body)
		if len(open.JSON200.Items) != 0 {
			t.Errorf("a refused request stands in the list: %+v", open.JSON200.Items)
		}
	})

	t.Run("done only with the manifests synced", func(t *testing.T) {
		manage(cl.Id)
		if err := h.srv.SetAgentUpgradesKubernetes(cl.Id); err != nil {
			t.Fatal(err)
		}
		r := create(cl.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", MachineIds: &[]string{cp1, cp2}})
		wantStatus(t, "an upgrade request of kind kubernetes", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		machines := func(st server.MachineUpgradeState) []server.MachineUpgradeProgress {
			return []server.MachineUpgradeProgress{
				{Machine: kubeAddresses[0], ControlPlane: true, State: st},
				{Machine: kubeAddresses[1], ControlPlane: true, State: st},
			}
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradePending)); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradeDone)); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", machines(server.MachineUpgradeDone)); err == nil {
			t.Error("a run with no manifests sync was taken as done")
		}
		cp := kubeAddresses[0]
		if err := h.srv.ReportUpgradeManifests(id, server.UpgradeManifestsStep{State: server.ManifestsSyncSyncing, Machine: &cp}); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", machines(server.MachineUpgradeDone)); err == nil {
			t.Error("a run whose manifests sync is running was taken as done")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonManifestsSyncFailed, machines(server.MachineUpgradeDone)); err == nil {
			t.Error("a run whose manifests sync is running was taken as ended on a failed sync")
		}
		if err := h.srv.ReportUpgradeManifests(id, server.UpgradeManifestsStep{State: server.ManifestsSyncDone, Machine: &cp}); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", machines(server.MachineUpgradeDone)); err != nil {
			t.Fatalf("the end of a run with the manifests synced: %v", err)
		}
		one, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", one.StatusCode(), http.StatusOK, one.Body)
		if one.JSON200.State != client.UpgradeDone || one.JSON200.Manifests == nil || one.JSON200.Manifests.State != client.ManifestsSyncDone {
			t.Errorf("after the end: %+v", *one.JSON200)
		}
	})

	t.Run("a kind this hub does not know is 400 on the read", func(t *testing.T) {
		odd := client.UpgradeKind("kernel")
		r, err := h.c.GetUpgradeTargetsWithResponse(ctx, cl.Id, &client.GetUpgradeTargetsParams{Kind: &odd})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "kind kernel", r.StatusCode(), http.StatusBadRequest, r.Body)
	})
}
