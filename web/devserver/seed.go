//go:build devserver

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

// demoCluster is one invented cluster of the demo fleet.
type demoCluster struct {
	name     string
	size     int    // machines
	talos    string // the version of most machines
	skew     string // a second version some workers run, or ""
	kube     string
	health   server.HealthStatus
	notReady int // workers that are not ready
	changes  int // field paths that changed on a machine
	pending  bool
}

// demoFleet is invented. It covers every state the contract lets the
// in-memory server reach: healthy, degraded, unhealthy and unknown health,
// machines not ready, mixed Talos versions, changes, and clusters whose
// agent has not joined yet. A disconnected cluster is not seeded: POST
// /dev/clusters/{id}/silence makes one on request (dev.go).
var demoFleet = []demoCluster{
	{name: "prod-eu-core", size: 60, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy, changes: 2},
	{name: "prod-us-core", size: 48, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "prod-eu-data", size: 40, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusDegraded, notReady: 2},
	{name: "prod-us-data", size: 36, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "prod-ap-core", size: 32, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy, changes: 1},
	{name: "prod-eu-batch", size: 30, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "prod-us-batch", size: 28, talos: "v1.14.5", skew: "v1.13.12", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "prod-eu-gw", size: 24, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "prod-us-gw", size: 24, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy, changes: 5},
	{name: "prod-ap-data", size: 22, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "stg-eu-core", size: 20, talos: "v1.14.5", skew: "v1.14.4", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "stg-us-core", size: 20, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy, changes: 4},
	{name: "stg-eu-data", size: 18, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "stg-us-data", size: 16, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusUnhealthy, notReady: 1},
	{name: "prod-eu-ml", size: 16, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy, changes: 2},
	{name: "prod-us-ml", size: 14, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "stg-ap-core", size: 12, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "prod-eu-obs", size: 12, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "prod-us-obs", size: 12, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "stg-eu-batch", size: 10, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "ci-runners-eu", size: 12, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "ci-runners-us", size: 12, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusDegraded, notReady: 1},
	{name: "dev-eu-core", size: 12, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy, changes: 7},
	{name: "dev-us-core", size: 10, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "dev-eu-data", size: 10, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "dev-ap-core", size: 9, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-001", size: 8, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-002", size: 8, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-003", size: 8, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy, changes: 1},
	{name: "edge-store-004", size: 7, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-005", size: 6, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-006", size: 6, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusUnknown},
	{name: "edge-store-007", size: 6, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-store-008", size: 6, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "lab-net-a", size: 5, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy, changes: 3},
	{name: "lab-net-b", size: 5, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "lab-storage", size: 5, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "edge-depot-01", size: 4, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusDegraded, notReady: 1},
	{name: "edge-depot-02", size: 4, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-depot-03", size: 4, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "edge-depot-04", size: 4, talos: "v1.13.12", kube: "v1.34.4", health: server.HealthStatusHealthy},
	{name: "lab-k8s-next", size: 3, talos: "v1.14.5", kube: "v1.36.0", health: server.HealthStatusHealthy},
	{name: "lab-talos-next", size: 3, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "sandbox-a", size: 3, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "sandbox-b", size: 3, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "poc-arm64", size: 1, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy},
	{name: "poc-gpu", pending: true},
	{name: "edge-depot-05", pending: true},
}

// largeRacks is how many clusters of 200 machines the large fleet has.
const largeRacks = 5

// changePaths are the field paths of the invented changes: the first two
// are on the allow-list (values in clear), the others leave the cluster as
// keyed digests.
var changePaths = []string{
	"machine.install.image",
	"machine.kubelet.image",
	"machine.files[0].content",
	"machine.kubelet.extraArgs.node-labels",
	"machine.env.HTTP_PROXY",
	"machine.network.extraHostEntries[0].aliases",
	"cluster.inlineManifests[0].contents",
}

// seed fills srv with an invented fleet.
func seed(srv *memory.Server, fleet string, now time.Time) error {
	switch fleet {
	case "demo":
		for i, c := range demoFleet {
			if err := seedCluster(srv, c, i, now); err != nil {
				return fmt.Errorf("seed %s: %w", c.name, err)
			}
		}
		if err := seedIntents(srv, now); err != nil {
			return err
		}
		if err := seedApply(srv, now); err != nil {
			return err
		}
		if err := seedUpgrades(srv, now); err != nil {
			return err
		}
		return seedAccess(srv)
	case "large":
		// Enough clusters for a list that must page and keep its rows
		// virtual; they stay pending, which is cheap.
		for i := range 1000 {
			if _, err := createCluster(srv, fmt.Sprintf("cluster-%04d", i+1), nil); err != nil {
				return err
			}
		}
		// And enough machines for the machines list: five racks of 200.
		// Their names sort after the clusters above.
		for i := range largeRacks {
			c := demoCluster{name: fmt.Sprintf("rack-%02d", i+1), size: 200, talos: "v1.14.5", kube: "v1.35.1", health: server.HealthStatusHealthy}
			if err := seedCluster(srv, c, i, now); err != nil {
				return fmt.Errorf("seed %s: %w", c.name, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown fleet %q (demo or large)", fleet)
	}
}

func createCluster(srv *memory.Server, name string, labels *server.Labels) (string, error) {
	resp, err := srv.CreateCluster(context.Background(), server.CreateClusterRequestObject{
		Body: &server.ClusterCreate{Name: name, Labels: labels},
	})
	if err != nil {
		return "", err
	}
	created, ok := resp.(server.CreateCluster201JSONResponse)
	if !ok {
		return "", fmt.Errorf("create cluster %s: %T", name, resp)
	}
	return created.Body.Id, nil
}

func seedCluster(srv *memory.Server, c demoCluster, i int, now time.Time) error {
	parts := strings.Split(c.name, "-")
	labels := server.Labels{"env": parts[0]}
	for _, region := range []string{"eu", "us", "ap"} {
		if strings.Contains(c.name, "-"+region) {
			labels["region"] = region
		}
	}
	id, err := createCluster(srv, c.name, &labels)
	if err != nil || c.pending {
		return err
	}

	resp, err := srv.CreateJoinToken(context.Background(), server.CreateJoinTokenRequestObject{
		ClusterId: id,
		Body:      &server.CreateJoinTokenJSONRequestBody{ExpiresAt: now.Add(time.Hour)},
	})
	if err != nil {
		return err
	}
	issued, ok := resp.(server.CreateJoinToken201JSONResponse)
	if !ok {
		return fmt.Errorf("create join token: %T", resp)
	}
	if _, err := srv.UseJoinToken(issued.Body.Secret); err != nil {
		return err
	}
	return srv.Observe(id, observation(id, c, i, now))
}

func observation(clusterID string, c demoCluster, i int, now time.Time) memory.Observation {
	cp := 3
	switch {
	case c.size >= 40:
		cp = 5
	case c.size < 3:
		cp = 1
	}
	booted := now.Add(-time.Duration(24*(3+i%20)) * time.Hour)
	o := memory.Observation{AgentVersion: "v0.1.0", KubernetesVersion: c.kube}
	uids := make([]string, c.size)
	for j := range c.size {
		role, host := server.Controlplane, fmt.Sprintf("%s-cp-%d", c.name, j+1)
		if j >= cp {
			role, host = server.Worker, fmt.Sprintf("%s-w-%03d", c.name, j-cp+1)
		}
		talos, stage, ready := c.talos, server.MachineStageRunning, true
		if c.skew != "" && j >= c.size-c.size/4 {
			talos = c.skew
		}
		if j >= c.size-c.notReady {
			ready = false
		}
		uids[j] = machineUID(c.name, j)
		bootedAt := booted.Add(time.Duration(j) * time.Minute)
		o.Machines = append(o.Machines, memory.ObservedMachine{UID: uids[j], Machine: server.Machine{
			Hostname:   host,
			Role:       role,
			Versions:   server.MachineVersions{Talos: talos, Kernel: ptr("6.18.2-talos"), Kubelet: ptr(c.kube), Extensions: []server.MachineExtension{{Name: "siderolabs/iscsi-tools", Version: "v0.2.0"}}},
			Stage:      stage,
			Ready:      ready,
			Addresses:  []string{machineAddress(i, j)},
			BootedAt:   &bootedAt,
			LastSeenAt: now.Add(-time.Duration(i%10) * time.Second),
		}})
	}

	o.Health = server.ClusterHealth{Status: c.health, Conditions: []server.HealthCondition{
		{Source: server.Talos, Type: "etcd", Status: condition(c.health != server.HealthStatusUnhealthy)},
		{Source: server.Kubernetes, Type: "nodes-ready", Status: condition(c.notReady == 0)},
	}}
	for j := range cp {
		member := server.EtcdMember{
			MemberId:  fmt.Sprintf("%016x", uint64(i+1)<<32|uint64(j+1)),
			Name:      fmt.Sprintf("%s-cp-%d", c.name, j+1),
			MachineId: ptr(memory.MachineID(clusterID, uids[j])),
			PeerUrls:  []string{fmt.Sprintf("https://10.%d.0.%d:2380", 20+i, 10+j)},
			Healthy:   ptr(c.health != server.HealthStatusUnhealthy || j != cp-1),
		}
		o.Health.EtcdMembers = append(o.Health.EtcdMembers, member)
	}

	o.Components = components(c, cp, i)
	o.Settings = settings(clusterID, uids, cp)
	o.Import = importFacts(clusterID, uids, cp)

	for d := range c.changes {
		// The last machine of the cluster changed.
		p := changePaths[d%len(changePaths)]
		b := memory.MachineID(clusterID, uids[len(uids)-1])
		var va, vb *server.ObservedValue
		if d < 2 {
			va, vb = clearValue(fmt.Sprintf("ghcr.io/siderolabs/installer:%s", c.talos)), clearValue("ghcr.io/siderolabs/installer:v1.14.4")
		} else {
			va, vb = digestValue(byte(i), byte(d)), digestValue(byte(i), byte(d+100))
		}
		o.Changes = append(o.Changes, server.Change{
			MachineId: &b, ObservedAt: now.Add(-time.Duration(17*(i+1)+d*5) * time.Minute),
			Path: p, Kind: server.Modified, Before: va, After: vb,
		})
	}
	return o
}

// machineAddress is the address of a machine of a demo cluster: the
// cluster's place in its fleet, then the machine's.
func machineAddress(i, j int) string {
	return fmt.Sprintf("10.%d.%d.%d", 20+i, j/250, 10+j%250)
}

// machineUID is the id an agent gives a machine of a cluster of the demo
// fleet: its address, as a real agent names a machine by the address it
// reads it at, so that the hub's id of the machine is the one an upgrade
// report names (memory.MachineID of the address). Clusters outside the demo
// fleet keep an id of their own.
func machineUID(cluster string, j int) string {
	if i := slices.IndexFunc(demoFleet, func(d demoCluster) bool { return d.name == cluster }); i >= 0 {
		return machineAddress(i, j)
	}
	return fmt.Sprintf("uuid-%s-%03d", cluster, j)
}

// components are the system components of a demo cluster: the control
// plane on its control plane machines, etcd and the kubelet, and the usual
// workloads of kube-system. Every fourth cluster was attached before the
// agent's Role in kube-system: its Kubernetes part is denied.
func components(c demoCluster, cp, i int) *server.ClusterComponents {
	state := func(ready, desired int32) server.HealthStatus {
		switch {
		case ready >= desired:
			return server.HealthStatusHealthy
		case ready == 0:
			return server.HealthStatusUnhealthy
		}
		return server.HealthStatusDegraded
	}
	one := func(name string, kind server.ComponentKind, source server.ConditionSource, image, version string, ready, desired int) server.Component {
		x := server.Component{Name: name, Kind: kind, Source: source, Ready: int32(ready), Desired: int32(desired), Versions: []string{}, Images: []string{}}
		if version != "" {
			x.Versions = []string{version}
		}
		if image != "" {
			x.Images = []string{image}
		}
		x.State = state(x.Ready, x.Desired)
		return x
	}
	etcdReady := cp
	if c.health == server.HealthStatusUnhealthy {
		etcdReady = cp - 1
	}
	out := &server.ClusterComponents{Kubernetes: server.KubernetesComponentsReadRead, TalosNotRead: []server.TalosComponentPart{}, Components: []server.Component{
		one("kube-apiserver", server.StaticPod, server.Talos, "registry.k8s.io/kube-apiserver:"+c.kube, c.kube, cp, cp),
		one("kube-controller-manager", server.StaticPod, server.Talos, "registry.k8s.io/kube-controller-manager:"+c.kube, c.kube, cp, cp),
		one("kube-scheduler", server.StaticPod, server.Talos, "registry.k8s.io/kube-scheduler:"+c.kube, c.kube, cp, cp),
		one("etcd", server.Service, server.Talos, "", "3.6.5", etcdReady, cp),
		one("kubelet", server.Service, server.Talos, "ghcr.io/siderolabs/kubelet:"+c.kube, c.kube, c.size-c.notReady, c.size),
	}}
	if i%4 == 3 {
		out.Kubernetes = server.KubernetesComponentsReadDenied
		return out
	}
	out.Components = append(out.Components,
		one("coredns", server.Deployment, server.Kubernetes, "registry.k8s.io/coredns/coredns:v1.12.4", "v1.12.4", 2, 2),
		one("kube-flannel", server.DaemonSet, server.Kubernetes, "ghcr.io/flannel-io/flannel:v0.27.4", "v0.27.4", c.size-c.notReady, c.size),
		one("kube-proxy", server.DaemonSet, server.Kubernetes, "registry.k8s.io/kube-proxy:"+c.kube, c.kube, c.size-c.notReady, c.size),
	)
	return out
}

func condition(ok bool) server.ConditionStatus {
	if ok {
		return server.ConditionStatusTrue
	}
	return server.ConditionStatusFalse
}

func clearValue(text string) *server.ObservedValue {
	var v server.ObservedValue
	if err := v.FromClearValue(server.ClearValue{Kind: server.Clear, Text: text}); err != nil {
		panic(err)
	}
	return &v
}

// digestValue is an invented digest: 32 bytes made of the two given ones.
func digestValue(a, b byte) *server.ObservedValue {
	var v server.ObservedValue
	hex := strings.Repeat(fmt.Sprintf("%02x%02x", a, b), 16)
	if err := v.FromDigestValue(server.DigestValue{Kind: server.DigestValueKindDigest, Digest: server.Digest{Algorithm: server.HmacSha256, Hex: hex}}); err != nil {
		panic(err)
	}
	return &v
}

func ptr[T any](v T) *T { return &v }

// seedAccess adds invented users, role bindings, a token and a few audit
// entries, so that the access screens have something to show. The token's
// secret is discarded: nothing can authenticate with it here anyway.
func seedAccess(srv *memory.Server) error {
	ctx := context.Background()
	const issuer = "https://id.example.com"
	// Each person signed in once with the groups of their claim, so that the
	// groups the hub has seen (suggestions, "not seen") have something to show;
	// Lee Park has not signed in yet.
	people := []struct {
		subject, name string
		groups        []string
		signedIn      bool
	}{
		{"u-1001", "Dana Novak", []string{"ops"}, true},
		{"u-1002", "Ari Jensen", []string{"platform", "/eng/dev"}, true},
		{"u-1003", "Sam Okafor", []string{"/eng/dev", "/eng/qa"}, true},
		{"u-1004", "Lee Park", nil, false},
	}
	ids := make([]string, len(people))
	for i, p := range people {
		resp, err := srv.CreateUser(ctx, server.CreateUserRequestObject{Body: &server.UserCreate{Issuer: issuer, Subject: p.subject, DisplayName: ptr(p.name)}})
		if err != nil {
			return err
		}
		created, ok := resp.(server.CreateUser201JSONResponse)
		if !ok {
			return fmt.Errorf("create user %s: %T", p.subject, resp)
		}
		ids[i] = created.Body.Id
		if p.signedIn {
			if err := srv.SignIn(ids[i], p.groups, time.Now().UTC().Add(-time.Duration(i+1)*time.Hour)); err != nil {
				return err
			}
		}
	}
	chosen, err := clusterIDs(ctx, srv, "prod-eu-core", "prod-us-core")
	if err != nil {
		return err
	}
	bindings := []server.RoleBindingCreate{
		{Subject: server.Subject{Kind: server.SubjectKindUser, Id: ids[0]}, Role: server.Admin, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindUser, Id: ids[1]}, Role: server.Operator, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "platform-viewers"}, Role: server.Viewer, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "ops"}, Role: server.Admin, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "platform"}, Role: server.Operator, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "/eng/dev"}, Role: server.Operator, Scope: server.ScopeClusters, ClusterIds: chosen[:1]},
		{Subject: server.Subject{Kind: server.SubjectKindUser, Id: ids[2]}, Role: server.Operator, Scope: server.ScopeClusters, ClusterIds: chosen[:1]},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "/eng/dev"}, Role: server.Viewer, Scope: server.ScopeFleet, ClusterIds: []string{}},
		{Subject: server.Subject{Kind: server.SubjectKindGroup, Id: "5f2c8a1e-7b3d-4c9a-a1f0-3e9d2b7c6a54"}, Role: server.Viewer, Scope: server.ScopeClusters, ClusterIds: chosen},
	}
	for _, b := range bindings {
		if _, err := srv.CreateRoleBinding(ctx, server.CreateRoleBindingRequestObject{Body: &b}); err != nil {
			return err
		}
	}
	if _, err := srv.CreateToken(ctx, server.CreateTokenRequestObject{Body: &server.TokenCreate{
		Description: "CI of the platform repository", Role: server.Viewer, Scope: server.ScopeFleet, ClusterIds: []string{},
		ExpiresAt: time.Now().UTC().Add(90 * 24 * time.Hour),
	}}); err != nil {
		return err
	}
	for _, call := range []httpapi.Call{
		{OperationID: "createCluster", ResourceType: "clusters", Status: 201, SourceAddress: "127.0.0.1"},
		{OperationID: "createToken", ResourceType: "tokens", Status: 201, SourceAddress: "127.0.0.1"},
		{OperationID: "deleteCluster", ResourceType: "clusters", Status: 403, SourceAddress: "127.0.0.1"},
	} {
		srv.Audit(ctx, call)
	}
	return nil
}

// clusterIDs gives the ids of clusters of the demo fleet, by name.
func clusterIDs(ctx context.Context, srv *memory.Server, names ...string) ([]string, error) {
	resp, err := srv.ListClusters(ctx, server.ListClustersRequestObject{Params: server.ListClustersParams{Name: &names}})
	if err != nil {
		return nil, err
	}
	page, ok := resp.(server.ListClusters200JSONResponse)
	if !ok || len(page.Items) != len(names) {
		return nil, fmt.Errorf("clusters %v: %T", names, resp)
	}
	ids := make([]string, len(page.Items))
	for i, c := range page.Items {
		ids[i] = c.Id
	}
	return ids, nil
}

// settings are a cluster's settings as the agent of the stand-in fleet
// reports them: labels shown, free text only "set", the last machine
// different in one argument, one label on the control planes alone.
func settings(clusterID string, uids []string, cp int) *server.ClusterSettings {
	n := int32(len(uids))
	last := memory.MachineID(clusterID, uids[len(uids)-1])
	same := func(path string, kind server.SettingKind, value *string) server.Setting {
		return server.Setting{Document: "v1alpha1", Path: path, Kind: kind, Machines: n,
			Variants: []server.SettingVariant{{Value: value, Machines: n, MachineIds: []string{}}}}
	}
	differs := server.Setting{Document: "v1alpha1", Path: "machine.kubelet.extraArgs{=rotate-server-certificates}", Kind: server.SettingKindText, Machines: n, Differs: 1,
		Variants: []server.SettingVariant{{Machines: n - 1, MachineIds: idsOf(clusterID, uids[:n-1])}, {Machines: 1, MachineIds: []string{last}}}}
	labels := []server.Setting{same("machine.nodeLabels{=team}", server.SettingKindLabel, ptr("payments"))}
	if cp < len(uids) {
		labels = append([]server.Setting{{Document: "v1alpha1", Path: "machine.nodeLabels{=node.kubernetes.io/exclude-from-external-load-balancers}", Kind: server.SettingKindLabel, Machines: int32(cp),
			Variants: []server.SettingVariant{{Value: ptr("true"), Machines: int32(cp), MachineIds: idsOf(clusterID, uids[:cp]), Role: ptr(server.Controlplane)}}}}, labels...)
	}
	return &server.ClusterSettings{Read: server.SettingsReadReported, Machines: n, NotRead: []string{}, Sections: []server.SettingsSection{
		{Name: "v1alpha1 machine.kubelet", Settings: []server.Setting{same("machine.kubelet.extraArgs{=max-pods}", server.SettingKindText, nil), differs}},
		{Name: "v1alpha1 machine.nodeLabels", Settings: labels},
		{Name: "v1alpha1 machine.time", Settings: []server.Setting{same("machine.time.servers", server.SettingKindList, nil)}},
	}}
}

// idsOf are the ids of machines as the hub names them in a setting: sorted, at most 16.
func idsOf(clusterID string, uids []string) []string {
	ids := make([]string, len(uids))
	for i, uid := range uids {
		ids[i] = memory.MachineID(clusterID, uid)
	}
	slices.Sort(ids)
	return ids[:min(len(ids), 16)]
}

// importFacts are what an import of a stand-in cluster's configuration is
// made from, in step with its settings: the team label and an argument the
// same everywhere, a zone per role, a label of the last machine of its
// own, the kubelet's image (left out), and free text held as a digest.
func importFacts(clusterID string, uids []string, cp int) *intentview.ImportFacts {
	type m struct {
		id string
		cp bool
	}
	ms := make([]m, len(uids))
	for j, uid := range uids {
		ms[j] = m{memory.MachineID(clusterID, uid), j < cp}
	}
	slices.SortFunc(ms, func(a, b m) int { return strings.Compare(a.id, b.id) })
	f := &intentview.ImportFacts{NotRead: []string{}, MembersRead: true}
	var all, cps, workers []int
	last := memory.MachineID(clusterID, uids[len(uids)-1])
	lastAt := 0
	for i, x := range ms {
		f.Machines = append(f.Machines, x.id)
		all = append(all, i)
		if x.cp {
			cps = append(cps, i)
		} else {
			workers = append(workers, i)
		}
		if x.id == last {
			lastAt = i
		}
	}
	clear := func(kind, v string, at []int) intentview.ImportValue {
		return intentview.ImportValue{Kind: kind, Clear: &v, Machines: at}
	}
	zone := []intentview.ImportValue{clear("label", "zone-a", cps)}
	if len(workers) > 0 {
		zone = append(zone, clear("label", "zone-b", workers))
	}
	f.Settings = []intentview.ImportSetting{
		{Document: "v1alpha1", Path: "machine.features.hostDNS.enabled", Names: []string{"machine", "features", "hostDNS", "enabled"}, Values: []intentview.ImportValue{clear("bool", "true", all)}},
		{Document: "v1alpha1", Path: "machine.kubelet.extraArgs{=max-pods}", Names: []string{"machine", "kubelet", "extraArgs", "max-pods"}, Values: []intentview.ImportValue{{Kind: "text", Machines: all}}},
		{Document: "v1alpha1", Path: "machine.kubelet.image", Names: []string{"machine", "kubelet", "image"}, Values: []intentview.ImportValue{clear("enum", "ghcr.io/siderolabs/kubelet:v1.35.1", all)}},
		{Document: "v1alpha1", Path: "machine.nodeLabels{=team}", Names: []string{"machine", "nodeLabels", "team"}, Values: []intentview.ImportValue{clear("label", "payments", all)}},
		{Document: "v1alpha1", Path: "machine.nodeLabels{=topology.kubernetes.io/zone}", Names: []string{"machine", "nodeLabels", "topology.kubernetes.io/zone"}, Values: zone},
		{Document: "v1alpha1", Path: "machine.nodeLabels{=disk}", Names: []string{"machine", "nodeLabels", "disk"}, Values: []intentview.ImportValue{clear("label", "nvme", []int{lastAt})}},
	}
	return f
}
