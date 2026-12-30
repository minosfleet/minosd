package conformance_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// target is what a test expects of one upgrade target.
type target struct {
	version          string
	relation         client.UpgradeRelation
	newest           bool
	path, kubernetes client.UpgradeCheckResult
	pathWhy, kubeWhy client.UpgradeCheckReason
}

// testUpgradeTargets reads the upgrade targets of a cluster whose view is
// observation's (two control planes on v1.14.5, a worker on v1.13.12,
// Kubernetes v1.35.1, two healthy etcd members) against memory.TalosVersions,
// which both implementations are given: the same answer from each.
func testUpgradeTargets(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "upgrade-targets")
	observe := func(obs memory.Observation) {
		t.Helper()
		if err := h.srv.Observe(cl.Id, obs); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	observe(observation(cl.Id, at))
	read := func() client.UpgradeTargets {
		t.Helper()
		r, err := h.c.GetUpgradeTargetsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read upgrade targets", r.StatusCode(), http.StatusOK, r.Body)
		return *r.JSON200
	}
	check := func(what string, got client.UpgradeCheck, result client.UpgradeCheckResult, reason client.UpgradeCheckReason) {
		t.Helper()
		if got.Result != result || got.Reason != reason {
			t.Errorf("%s: %s %s, want %s %s", what, got.Result, got.Reason, result, reason)
		}
	}

	t.Run("a control plane whose versions are not all told passes no version", func(t *testing.T) {
		// observation tells of the API server, and of neither the
		// controller manager nor the scheduler.
		got := read()
		if len(got.Versions) != 4 {
			t.Errorf("%d versions, want four", len(got.Versions))
		}
		for _, v := range got.Versions {
			why := client.UpgradeCheckReasonKubernetesUnknown
			if v.Version == "v1.15.1" { // not in the hub's tables
				why = client.UpgradeCheckReasonTargetUnknown
			}
			check(v.Version, v.Checks.Kubernetes, client.UpgradeCheckUnknown, why)
		}
	})

	whole := observation(cl.Id, at.Add(time.Minute))
	for _, name := range []string{"kube-controller-manager", "kube-scheduler"} {
		whole.Components.Components = append(whole.Components.Components, server.Component{Name: name, Kind: server.StaticPod, Source: server.Talos,
			Versions: []string{"v1.35.1"}, Images: []string{"registry.k8s.io/" + name + ":v1.35.1"}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy})
	}
	observe(whole)

	t.Run("the versions newer than the oldest machine's, newest first, with their checks", func(t *testing.T) {
		got := read()
		if got.ClusterId != cl.Id || got.Source != client.TalosVersionSourceFile || !got.ListedAt.Equal(memory.TalosVersions.ListedAt) || got.Stale || got.Truncated || got.ObservedAt == nil {
			t.Errorf("the answer's own fields: %+v", got)
		}
		if len(got.NotChecked) != 2 || got.NotChecked[0] != client.UpgradeNotCheckedInstaller || got.NotChecked[1] != client.UpgradeNotCheckedDisruptionBudgets {
			t.Errorf("notChecked %v, want the installer and disruption budgets", got.NotChecked)
		}
		// v1.13.12 and v1.12.12 are not newer than the worker's v1.13.12.
		// v1.15.1 is newer than the Talos tables this hub was built with,
		// and its path fails first for the agent's form: a Deployment.
		want := []target{
			{"v1.15.1", client.UpgradeRelationOther, true, client.UpgradeCheckFail, client.UpgradeCheckUnknown, client.UpgradeCheckReasonAgentFormMove, client.UpgradeCheckReasonTargetUnknown},
			{"v1.14.8", client.UpgradeRelationNextMinor, true, client.UpgradeCheckPass, client.UpgradeCheckPass, client.UpgradeCheckReasonSupported, client.UpgradeCheckReasonSupported},
			{"v1.14.7", client.UpgradeRelationNextMinor, false, client.UpgradeCheckPass, client.UpgradeCheckPass, client.UpgradeCheckReasonSupported, client.UpgradeCheckReasonSupported},
			// The two control planes run v1.14.5: v1.13.13 would take them back.
			{"v1.13.13", client.UpgradeRelationPatch, true, client.UpgradeCheckFail, client.UpgradeCheckPass, client.UpgradeCheckReasonWouldDowngrade, client.UpgradeCheckReasonSupported},
		}
		if len(got.Versions) != len(want) {
			t.Fatalf("%d versions, want %d: %+v", len(got.Versions), len(want), got.Versions)
		}
		for i, w := range want {
			g := got.Versions[i]
			if g.Version != w.version || g.Relation != w.relation || g.NewestPatch != w.newest {
				t.Errorf("version %d: %s %s newest %v, want %s %s newest %v", i, g.Version, g.Relation, g.NewestPatch, w.version, w.relation, w.newest)
			}
			check(w.version+" path", g.Checks.Path, w.path, w.pathWhy)
			check(w.version+" kubernetes", g.Checks.Kubernetes, w.kubernetes, w.kubeWhy)
			// Two healthy members on two control planes: said, not refused.
			check(w.version+" etcd", g.Checks.Etcd, client.UpgradeCheckWarn, client.UpgradeCheckReasonTwoControlPlanes)
			check(w.version+" agent", g.Checks.Agent, client.UpgradeCheckFail, client.UpgradeCheckReasonApplyOff)
			check(w.version+" open", g.Checks.Open, client.UpgradeCheckPass, client.UpgradeCheckReasonNothingOpen)
		}
	})

	t.Run("the agent's check follows the setting, the mode and the agent's word; open follows a request", func(t *testing.T) {
		cur, err := h.c.GetClusterWithResponse(ctx, cl.Id)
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
		check("observe", read().Versions[1].Checks.Agent, client.UpgradeCheckFail, client.UpgradeCheckReasonAgentObserves)
		if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
			t.Fatal(err)
		}
		check("manage", read().Versions[1].Checks.Agent, client.UpgradeCheckFail, client.UpgradeCheckReasonAgentCannotUpgrade)
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
		got := read()
		check("runs upgrades", got.Versions[1].Checks.Agent, client.UpgradeCheckPass, client.UpgradeCheckReasonRunsUpgrades)
		check("nothing open", got.Versions[1].Checks.Open, client.UpgradeCheckPass, client.UpgradeCheckReasonNothingOpen)

		// Its etcd check warned of two control planes: the request says that it takes them.
		create := client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: got.Versions[1].Version}
		r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, create)
		if err != nil {
			t.Fatal(err)
		}
		wantUpgradeRule(t, "two control planes, not allowed", r.StatusCode(), r.Body, client.UpgradeRuleTwoControlPlanes)
		create.AllowTwoControlPlanes = ptr(true)
		if r, err = h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, create); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an upgrade request", r.StatusCode(), http.StatusCreated, r.Body)
		got = read()
		for _, v := range got.Versions {
			check(v.Version+" open", v.Checks.Open, client.UpgradeCheckFail, client.UpgradeCheckReasonUpgradeOpen)
		}
		c2, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, r.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c2.StatusCode(), http.StatusOK, c2.Body)
		check("after the cancel", read().Versions[0].Checks.Open, client.UpgradeCheckPass, client.UpgradeCheckReasonNothingOpen)
	})

	t.Run("a cluster that does not exist is 404", func(t *testing.T) {
		r, err := h.c.GetUpgradeTargetsWithResponse(ctx, "cl-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no cluster", r.StatusCode(), http.StatusNotFound, r.Body)
	})
}

// TestUpgradeTargetsWithoutAList holds the hub to its 502 when it cannot
// read a list of Talos versions and holds no copy: a factory that does not
// answer, and a hub given no source. The answer is checked against the
// contract like every other.
func TestUpgradeTargetsWithoutAList(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	factory, err := upgradetargets.NewFactory(down.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]client.VersionListUnavailable{"a factory that does not answer": client.VersionListUnreadable, "no source": client.VersionListNoSource}
	for name, src := range map[string]upgradetargets.Source{"a factory that does not answer": factory, "no source": nil} {
		t.Run(name, func(t *testing.T) {
			h := newHarnessOfHub(t, stored, func(o *hub.APIOptions) { o.TalosVersions = src })
			cl := attach(t, h, "no-list")
			r, err := h.c.GetUpgradeTargetsWithResponse(context.Background(), cl.Id, nil)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "read upgrade targets", r.StatusCode(), http.StatusBadGateway, r.Body)
			if r.ApplicationproblemJSON502 == nil || r.ApplicationproblemJSON502.VersionList != want[name] {
				t.Errorf("the 502 does not say why: %s", r.Body)
			}
		})
	}
}
