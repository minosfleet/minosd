//go:build devserver

package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
)

// The invented intents of the demo fleet, and the agent's invented reports
// against them, so that the configuration's screens have every state to
// show: machines that match, differ, lack a path and cannot be given the
// settings, a machine still on an older version, and one not compared. One
// cluster holds an intent of an old form, as an earlier release left it.
// Every other cluster declares nothing.

// gwIntent is the intent of prod-us-gw, as its owner would write it.
const gwIntent = `# Every node of prod-us-gw.
machine:
  time:
    servers:
      - time.cloudflare.com
  sysctls:
    net.core.somaxconn: "65535"
---
apiVersion: v1alpha1
kind: ResolverConfig
nameservers:
  - address: 10.27.0.53
  - address: 10.27.1.53
hostDNS:
  enabled: true
---
apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  rotate-server-certificates: "true"
`

// oldIntentCluster holds an intent of patches, oldIntent, which this
// release only shows and converts.
const (
	oldIntentCluster = "stg-eu-data"
	oldIntent        = "# Every node, as patches over each machine's own configuration.\nmachine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n"
)

type demoIntent struct {
	cluster string
	// first is saved, then replaced by text: the machines in outdated keep
	// a report against the first version.
	first, text string
	outdated    []string
	notReported []string
	// differs are the paths a machine, by its hostname and Talos version,
	// does not hold as the intent gives them; none is a machine that
	// matches. layers are the ids of the layers saved.
	differs func(host, talos string, layers []string) []server.IntentPathResult
	// layers are targeted layers saved after the text, before the reports:
	// a role, or one machine by its hostname.
	layers []demoLayer
}

// demoLayer is a targeted layer of a demo intent.
type demoLayer struct {
	role, host, text string
}

var demoIntents = []demoIntent{
	{
		cluster:  "prod-us-gw",
		first:    "machine:\n  time:\n    servers:\n      - time.cloudflare.com\n",
		text:     gwIntent,
		outdated: []string{"prod-us-gw-w-021"},
		layers: []demoLayer{
			{role: "worker", text: "# Every worker of prod-us-gw.\nmachine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n"},
			{host: "prod-us-gw-w-019", text: "# This machine alone.\nmachine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n"},
		},
		differs: func(host, _ string, layers []string) []server.IntentPathResult {
			// Changed with talosctl after the last apply.
			nameservers := server.IntentPathResult{Document: "ResolverConfig", Path: "nameservers", State: server.IntentDiffers, ChangedOnMachine: ptr(true)}
			switch host {
			case "prod-us-gw-w-007", "prod-us-gw-w-019":
				return []server.IntentPathResult{nameservers}
			case "prod-us-gw-w-012":
				return []server.IntentPathResult{{Document: "ResolverConfig", Path: "hostDNS.enabled", State: server.IntentAbsent}}
			case "prod-us-gw-w-017", "prod-us-gw-w-018":
				// Settings a machine cannot be given stand alone: what else differs there is not said.
				return []server.IntentPathResult{{Document: "KubeletConfig", Path: "extraArgs.rotate-server-certificates", State: server.IntentInvalid, Message: ptr(intent.MsgSettingsTalosKeeps)}}
			case "prod-us-gw-w-020":
				return []server.IntentPathResult{{Document: "v1alpha1", Path: `machine.sysctls."vm.max_map_count"`, LayerId: &layers[0], State: server.IntentDiffers}}
			}
			return nil
		},
	},
	{
		cluster:     "prod-us-batch",
		text:        "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n---\napiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  rotate-server-certificates: \"true\"\n",
		notReported: []string{"prod-us-batch-w-001"},
		differs: func(_, talos string, _ []string) []server.IntentPathResult {
			if talos == "v1.13.12" {
				return []server.IntentPathResult{{Document: "KubeletConfig", Path: "extraArgs.rotate-server-certificates", State: server.IntentInvalid, Message: ptr(intent.MsgSettingsTalosKeeps)}}
			}
			return nil
		},
	},
}

// seedIntents declares the demo intents and reports every machine against them.
func seedIntents(srv *memory.Server, now time.Time) error {
	ctx := context.Background()
	for _, d := range demoIntents {
		ids, err := clusterIDs(ctx, srv, d.cluster)
		if err != nil {
			return err
		}
		id := ids[0]
		var c demoCluster
		for _, x := range demoFleet {
			if x.name == d.cluster {
				c = x
			}
		}
		first := d.first
		if first == "" {
			first = d.text
		}
		resp, err := srv.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: id, Body: &server.ClusterIntentCreate{Contract: ptr(server.TalosLine("1.14")), Patches: ptr(first)}})
		if err != nil {
			return err
		}
		created, ok := resp.(server.CreateClusterIntent201JSONResponse)
		if !ok {
			return fmt.Errorf("intent of %s: %T %+v", d.cluster, resp, resp)
		}
		in := created.Body
		uids := make([]string, c.size)
		for j := range c.size {
			uids[j] = machineUID(c.name, j)
		}
		// Every machine is a member, with a report of this version: the
		// ones saved over below stay outdated.
		if err := srv.CoverMachines(id, uids...); err != nil {
			return fmt.Errorf("members of %s: %w", d.cluster, err)
		}
		if d.first != "" {
			r, err := srv.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: id, Params: server.ReplaceClusterIntentParams{IfMatch: `"` + in.Etag + `"`}, Body: &server.ClusterIntentReplace{Patches: ptr(d.text)}})
			if err != nil {
				return err
			}
			replaced, ok := r.(server.ReplaceClusterIntent200JSONResponse)
			if !ok {
				return fmt.Errorf("intent of %s: %T %+v", d.cluster, r, r)
			}
			in = replaced.Body
		}
		var layers []string
		if len(d.layers) > 0 {
			if in, layers, err = seedLayers(ctx, srv, id, c, d.layers); err != nil {
				return fmt.Errorf("layers of %s: %w", d.cluster, err)
			}
		}
		for j := range c.size {
			host, talos := hostAndTalos(c, j)
			if slices.Contains(d.outdated, host) {
				continue
			}
			r := server.IntentReport{Comparison: server.Current, IntentVersion: &in.Version, TalosVersion: ptr(talos), ReportedAt: ptr(now.Add(-time.Duration(40+j) * time.Second)), Paths: d.differs(host, talos, layers)}
			if slices.Contains(d.notReported, host) {
				r = server.IntentReport{Comparison: server.None, IntentVersion: &in.Version, ReportedAt: ptr(now)}
			}
			if err := srv.ReportIntent(memory.MachineID(id, uids[j]), r); err != nil {
				return fmt.Errorf("report of %s: %w", host, err)
			}
		}
	}
	ids, err := clusterIDs(ctx, srv, oldIntentCluster)
	if err != nil {
		return err
	}
	return srv.OldIntent(ids[0], "patches", oldIntent)
}

// gitCluster is led from Git: its description asks for a Kubernetes that
// its machines do not run yet.
const (
	gitCluster     = "lab-k8s-next"
	gitDescription = `# lab-k8s-next, kept in Git.
apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: lab-k8s-next
spec:
  endpoint: https://10.42.0.10:6443
  versions: {talos: v1.14.5, kubernetes: v1.36.7, contract: v1.14}
  base: generated
  machines:
    - {name: cp-1, match: {hostname: lab-k8s-next-cp-1}, role: controlplane}
    - {name: cp-2, match: {hostname: lab-k8s-next-cp-2}, role: controlplane}
    - {name: cp-3, match: {hostname: lab-k8s-next-cp-3}, role: controlplane}
  layers:
    - {to: all, file: layers/all.yaml}
`
)

// seedFromGit saves gitCluster's description and hands its lead to Git, its
// agent in the manage mode.
func seedFromGit(srv *memory.Server, now time.Time) error {
	ctx := context.Background()
	ids, err := clusterIDs(ctx, srv, gitCluster)
	if err != nil {
		return err
	}
	if err := srv.SetAgentMode(ids[0], true, true); err != nil {
		return err
	}
	if err := switchApply(ctx, srv, ids[0], server.OnRequest); err != nil {
		return err
	}
	if err := srv.SetAgentUpgradesSteps(ids[0]); err != nil {
		return err
	}
	d, err := srv.CreateClusterDescription(ctx, server.CreateClusterDescriptionRequestObject{ClusterId: ids[0], Body: &server.ClusterDescriptionWrite{File: "cluster.yaml", Files: []server.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr(gitDescription)},
		{Path: "layers/all.yaml", Text: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n")},
	}}})
	if err != nil {
		return err
	}
	if _, ok := d.(server.CreateClusterDescription201JSONResponse); !ok {
		return fmt.Errorf("description of %s: %T %+v", gitCluster, d, d)
	}
	// Its machines were compared with the version and not given it yet.
	got, err := srv.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: ids[0]})
	if err != nil {
		return err
	}
	in, ok := got.(server.GetClusterIntent200JSONResponse)
	if !ok {
		return fmt.Errorf("intent of %s: %T %+v", gitCluster, got, got)
	}
	layers, err := srv.ListIntentLayers(ctx, server.ListIntentLayersRequestObject{ClusterId: ids[0]})
	if err != nil {
		return err
	}
	page, ok := layers.(server.ListIntentLayers200JSONResponse)
	// Rendered for each role: the first is the control planes', which its three machines are.
	if !ok || len(page.Items) == 0 {
		return fmt.Errorf("layers of %s: %T %+v", gitCluster, layers, layers)
	}
	uids := []string{machineUID(gitCluster, 0), machineUID(gitCluster, 1), machineUID(gitCluster, 2)}
	if err := srv.CoverMachines(ids[0], uids...); err != nil {
		return err
	}
	for _, u := range uids {
		r := server.IntentReport{Comparison: server.Current, IntentVersion: &in.Body.Version, TalosVersion: ptr("v1.14.5"), ReportedAt: ptr(now.Add(-time.Minute)),
			Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: `machine.sysctls."net.core.somaxconn"`, LayerId: &page.Items[0].Id, State: server.IntentAbsent}}}
		if err := srv.ReportIntent(memory.MachineID(ids[0], u), r); err != nil {
			return fmt.Errorf("report of %s: %w", gitCluster, err)
		}
	}
	return srv.LeadFromOutside(ids[0], "git: platform/clusters")
}

// compareAll reports every machine of the cluster without a comparison of
// the version held as one that matches it: the hub takes a request only for
// machines compared with its version.
func compareAll(ctx context.Context, srv *memory.Server, id string, now time.Time) error {
	got, err := srv.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: id})
	if err != nil {
		return err
	}
	in, ok := got.(server.GetClusterIntent200JSONResponse)
	if !ok {
		return devError("no intent of " + id)
	}
	resp, err := srv.ListIntentReports(ctx, server.ListIntentReportsRequestObject{ClusterId: id, Params: server.ListIntentReportsParams{PageSize: ptr(server.PageParamsPageSize(200))}})
	if err != nil {
		return err
	}
	page, ok := resp.(server.ListIntentReports200JSONResponse)
	if !ok {
		return devError("no reports of " + id)
	}
	for _, r := range page.Items {
		if r.Comparison == server.Current {
			continue
		}
		if err := srv.ReportIntent(r.MachineId, server.IntentReport{Comparison: server.Current, IntentVersion: &in.Body.Version, TalosVersion: r.TalosVersion, ReportedAt: ptr(now)}); err != nil {
			return err
		}
	}
	return nil
}

// seedLayers saves the layers of a demo intent, in the order they take
// effect, and gives the intent as it then is, with the version the last
// layer gave it, and the layers' ids.
func seedLayers(ctx context.Context, srv *memory.Server, id string, c demoCluster, layers []demoLayer) (server.ClusterIntent, []string, error) {
	var out []string
	for _, l := range layers {
		mid := ""
		var t server.IntentLayerTarget
		var err error
		if l.role != "" {
			err = t.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.MachineRole(l.role)})
		} else {
			for j := range c.size {
				if host, _ := hostAndTalos(c, j); host == l.host {
					mid = memory.MachineID(id, machineUID(c.name, j))
				}
			}
			if mid == "" {
				return server.ClusterIntent{}, nil, fmt.Errorf("no machine %s", l.host)
			}
			err = t.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: mid})
		}
		if err != nil {
			return server.ClusterIntent{}, nil, err
		}
		resp, err := srv.CreateIntentLayer(ctx, server.CreateIntentLayerRequestObject{ClusterId: id, Body: &server.IntentLayerWrite{Target: t, Patches: l.text}})
		if err != nil {
			return server.ClusterIntent{}, nil, err
		}
		made, ok := resp.(server.CreateIntentLayer201JSONResponse)
		if !ok {
			return server.ClusterIntent{}, nil, fmt.Errorf("%T %+v", resp, resp)
		}
		out = append(out, made.Body.Id)
	}
	resp, err := srv.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: id})
	if err != nil {
		return server.ClusterIntent{}, nil, err
	}
	got, ok := resp.(server.GetClusterIntent200JSONResponse)
	if !ok {
		return server.ClusterIntent{}, nil, fmt.Errorf("%T %+v", resp, resp)
	}
	return server.ClusterIntent(got.Body), out, nil
}

// hostAndTalos are a demo machine's hostname and Talos version, as
// observation gives them.
func hostAndTalos(c demoCluster, j int) (string, string) {
	cp := 3
	switch {
	case c.size >= 40:
		cp = 5
	case c.size < 3:
		cp = 1
	}
	host := fmt.Sprintf("%s-cp-%d", c.name, j+1)
	if j >= cp {
		host = fmt.Sprintf("%s-w-%03d", c.name, j-cp+1)
	}
	talos := c.talos
	if c.skew != "" && j >= c.size-c.size/4 {
		talos = c.skew
	}
	return host, talos
}
