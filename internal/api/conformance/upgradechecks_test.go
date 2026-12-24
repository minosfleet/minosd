package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/server"
)

// takesUpgrades sets the cluster's apply on request and its agent managing,
// saying that it answers checks of upgrades.
func takesUpgrades(t *testing.T, h *harness, clusterID string) {
	t.Helper()
	ctx := context.Background()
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
	if err := h.srv.SetAgentUpgradesChecks(clusterID); err != nil {
		t.Fatal(err)
	}
}

// testUpgradeChecks holds both implementations to the same answers about a
// check of an upgrade: what refuses it, how it is read, replayed, answered
// and deleted, and what a request may accept of what it found.
func testUpgradeChecks(t *testing.T, h *harness) {
	ctx := context.Background()
	kube := client.UpgradeKindKubernetes
	cl := attach(t, h, "upgrade-checks")
	if err := h.srv.Observe(cl.Id, kubeObservation(cl.Id, "v1.35.1")); err != nil {
		t.Fatal(err)
	}
	takesUpgrades(t, h, cl.Id)
	create := func(key *string, body client.UpgradeCheckRequestCreate) *client.CreateUpgradeCheckResponse {
		t.Helper()
		r, err := h.c.CreateUpgradeCheckWithResponse(ctx, cl.Id, &client.CreateUpgradeCheckParams{IdempotencyKey: key}, body)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	read := func(id string) client.UpgradeCheckRequest {
		t.Helper()
		r, err := h.c.GetUpgradeCheckWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read a check", r.StatusCode(), http.StatusOK, r.Body)
		return *r.JSON200
	}
	good := client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "v1.36.7"}
	flag, api := "flag/kubelet/cadvisor-port", "api//workloads.v1alpha2.scheduling.k8s.io"

	t.Run("an agent that does not say it answers checks is asked for none, and given nothing accepted", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesSteps(cl.Id); err != nil {
			t.Fatal(err)
		}
		targets := func() bool {
			r, err := h.c.GetUpgradeTargetsWithResponse(ctx, cl.Id, &client.GetUpgradeTargetsParams{Kind: &kube})
			if err != nil || r.JSON200 == nil {
				t.Fatal(err)
			}
			return r.JSON200.AgentChecks
		}
		if targets() {
			t.Error("the targets say that the agent answers checks")
		}
		r := create(nil, good)
		wantUpgradeConflict(t, "a check", r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotCheck)
		for name, b := range map[string]client.UpgradeRequestCreate{
			"accepted findings":  {Kind: kube, ToVersion: "v1.36.7", AcceptedFindings: &[]string{flag}},
			"the manifests left": {Kind: kube, ToVersion: "v1.36.7", BootstrapManifests: ptr(client.BootstrapManifestsLeave)},
		} {
			r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, b)
			if err != nil {
				t.Fatal(err)
			}
			wantUpgradeConflict(t, name, r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotCheck)
		}
		if err := h.srv.SetAgentUpgradesChecks(cl.Id); err != nil {
			t.Fatal(err)
		}
		if !targets() {
			t.Error("the targets do not say that the agent answers checks")
		}
	})

	t.Run("a check a request could not be made for is refused by the same rule", func(t *testing.T) {
		for name, c := range map[string]struct {
			body client.UpgradeCheckRequestCreate
			rule client.UpgradeCreateRule
		}{
			"not a version":     {client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "newest"}, client.UpgradeRuleNotAVersion},
			"a pre-release":     {client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "v1.36.8-rc.0"}, client.UpgradeRulePreRelease},
			"a machine unknown": {client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "v1.36.7", MachineIds: &[]string{"m-none"}}, client.UpgradeRuleUnknownMachine},
			"two minors on":     {client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "v1.37.2"}, client.UpgradeRuleSkipsMinor},
		} {
			r := create(nil, c.body)
			wantUpgradeRule(t, name, r.StatusCode(), r.Body, c.rule)
		}
	})

	var id string
	t.Run("a check is made, replayed, answered and read back", func(t *testing.T) {
		key := "check-1"
		r := create(&key, good)
		wantStatus(t, "a check", r.StatusCode(), http.StatusCreated, r.Body)
		c := *r.JSON201
		id = c.Id
		if c.State != client.UpgradeCheckPending || c.ToVersion != "v1.36.7" || c.Kind != kube || c.MachineIds != nil || len(c.Findings)+len(c.Manifests) != 0 || c.ExpiresAt != nil {
			t.Errorf("as made: %s", r.Body)
		}
		if again := create(&key, good); again.JSON201 == nil || again.JSON201.Id != id {
			t.Errorf("replayed: %s", again.Body)
		}
		if other := create(&key, client.UpgradeCheckRequestCreate{Kind: kube, ToVersion: "v1.35.11"}); other.StatusCode() != http.StatusUnprocessableEntity {
			t.Errorf("another body under the key: %d", other.StatusCode())
		}
		if err := h.srv.AnswerUpgradeCheck(id, server.UpgradeCheckRequest{ManifestsRead: true,
			Findings: []server.UpgradeFinding{
				{Name: flag, Kind: server.UpgradeFindingFlag, Component: ptr("kubelet"), Value: "cadvisor-port", Machines: []server.UpgradeFindingMachine{}},
				{Name: api, Kind: server.UpgradeFindingApi, Value: "workloads.v1alpha2.scheduling.k8s.io", Machines: []server.UpgradeFindingMachine{}, Objects: ptr(int32(2))},
			},
			Manifests: []server.ManifestChange{{Action: server.ManifestChangeChange, Group: ptr("apps"), Kind: "DaemonSet", Namespace: ptr("kube-system"), Name: ptr("kube-proxy")}},
		}); err != nil {
			t.Fatal(err)
		}
		got := read(id)
		if got.State != client.UpgradeCheckReady || got.CheckedAt == nil || got.ExpiresAt == nil || !got.ManifestsRead || got.RefusedBecause != nil || len(got.Manifests) != 1 ||
			!slices.EqualFunc(got.Findings, []string{flag, api}, func(f client.UpgradeFinding, name string) bool { return f.Name == name }) {
			t.Errorf("answered: %+v", got)
		}
		if err := h.srv.AnswerUpgradeCheck(id, server.UpgradeCheckRequest{}); err == nil {
			t.Error("a second answer was taken")
		}
	})

	t.Run("a refused check says the word and the machine", func(t *testing.T) {
		r := create(nil, good)
		wantStatus(t, "a check", r.StatusCode(), http.StatusCreated, r.Body)
		if err := h.srv.AnswerUpgradeCheck(r.JSON201.Id, server.UpgradeCheckRequest{RefusedBecause: ptr("configUnread"), RefusedOn: &server.UpgradeFindingMachine{Machine: kubeAddresses[2]}}); err != nil {
			t.Fatal(err)
		}
		if got := read(r.JSON201.Id); got.RefusedBecause == nil || *got.RefusedBecause != "configUnread" || got.RefusedOn == nil || got.RefusedOn.Machine != kubeAddresses[2] {
			t.Errorf("%+v", got)
		}
	})

	t.Run("a request accepts findings by name, and says what it accepted", func(t *testing.T) {
		talos := client.UpgradeKindTalos
		for name, c := range map[string]struct {
			body client.UpgradeRequestCreate
			rule client.UpgradeCreateRule
		}{
			"not a name":              {client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", AcceptedFindings: &[]string{"imageSignatureMissing"}}, client.UpgradeRuleNotAFinding},
			"a name twice":            {client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", AcceptedFindings: &[]string{flag, flag}}, client.UpgradeRuleNotAFinding},
			"a finding of Talos":      {client.UpgradeRequestCreate{Kind: talos, ToVersion: "v1.14.7", AllowTwoControlPlanes: ptr(true), AcceptedFindings: &[]string{flag}}, client.UpgradeRuleKubernetesOnly},
			"Talos and the manifests": {client.UpgradeRequestCreate{Kind: talos, ToVersion: "v1.14.7", AllowTwoControlPlanes: ptr(true), BootstrapManifests: ptr(client.BootstrapManifestsLeave)}, client.UpgradeRuleKubernetesOnly},
		} {
			r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, c.body)
			if err != nil {
				t.Fatal(err)
			}
			wantUpgradeRule(t, name, r.StatusCode(), r.Body, c.rule)
		}
		r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", AcceptedFindings: &[]string{flag, api}, BootstrapManifests: ptr(client.BootstrapManifestsLeave)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a request", r.StatusCode(), http.StatusCreated, r.Body)
		if !slices.Equal(r.JSON201.AcceptedFindings, []string{flag, api}) || r.JSON201.BootstrapManifests != client.BootstrapManifestsLeave {
			t.Errorf("as made: %s", r.Body)
		}
		c := create(nil, good)
		wantUpgradeConflict(t, "a check beside an open request", c.StatusCode(), c.Body, client.UpgradeConflictRequestOpen)
		if x, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, r.JSON201.Id); err != nil || x.JSON200 == nil {
			t.Fatal(err)
		}
		r, err = h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7"})
		if err != nil || r.JSON201 == nil {
			t.Fatal(err)
		}
		if r.JSON201.AcceptedFindings == nil || len(r.JSON201.AcceptedFindings) != 0 || r.JSON201.BootstrapManifests != client.BootstrapManifestsSync {
			t.Errorf("a request that accepts nothing: %s", r.Body)
		}
		if x, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, r.JSON201.Id); err != nil || x.JSON200 == nil {
			t.Fatal(err)
		}
	})

	t.Run("a check is deleted with its answer", func(t *testing.T) {
		for i, want := range []int{http.StatusNoContent, http.StatusNotFound} {
			r, err := h.c.DeleteUpgradeCheckWithResponse(ctx, cl.Id, id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "delete "+[]string{"once", "again"}[i], r.StatusCode(), want, r.Body)
		}
		r, err := h.c.GetUpgradeCheckWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read a deleted check", r.StatusCode(), http.StatusNotFound, r.Body)
	})
}

// upgradeCheckOf has the cluster's agent say that it answers checks of
// upgrades, and asks for one, which the cluster must take.
func upgradeCheckOf(t *testing.T, h *harness, clusterID string) client.UpgradeCheckRequest {
	t.Helper()
	if err := h.srv.SetAgentUpgradesChecks(clusterID); err != nil {
		t.Fatal(err)
	}
	r, err := h.c.CreateUpgradeCheckWithResponse(context.Background(), clusterID, nil, client.UpgradeCheckRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7"})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a check of an upgrade", r.StatusCode(), http.StatusCreated, r.Body)
	return *r.JSON201
}

// upgradeCheckListSpec lists the checks of a, which the fixture made before
// a's upgrade requests: none is answered.
func upgradeCheckListSpec(h *harness, f *listFixture) listSpec[client.UpgradeCheckRequest, client.ListUpgradeChecksParams] {
	ctx := context.Background()
	type P = client.ListUpgradeChecksParams
	in := func(cluster string) func(p *P) (listPage[client.UpgradeCheckRequest], error) {
		return func(p *P) (listPage[client.UpgradeCheckRequest], error) {
			r, err := h.c.ListUpgradeChecksWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.UpgradeCheckRequest]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.UpgradeCheckRequest]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.UpgradeCheckRequest]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	return listSpec[client.UpgradeCheckRequest, P]{
		list:      in(f.a.Id),
		listOther: in(f.d.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.UpgradeCheckSort(sort))
			}
		},
		id:          func(r client.UpgradeCheckRequest) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.UpgradeCheckRequest) string{
			"createdAt": func(r client.UpgradeCheckRequest) string { return tkey(r.CreatedAt) },
		},
	}
}
