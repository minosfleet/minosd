//go:build devserver

package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	core "github.com/minosfleet/minosd/internal/intent"
)

// The invented intents of the demo fleet, and the agent's invented reports
// against them, so that the Intent tab has every state to show: paths that
// match, differ, are absent and are invalid, a machine still on an older
// version, and the Talos 1.13/1.14 split. Every other cluster declares
// nothing.

// gwIntent is the intent of prod-us-gw, as its owner would write it.
const gwIntent = `# Every node of prod-us-gw.
machine:
  time:
    servers:
      - time.cloudflare.com
  network:
    nameservers:
      - 10.27.0.53
      - 10.27.1.53
  sysctls:
    net.core.somaxconn: "65535"
  features:
    hostDNS:
      enabled: true
---
apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  rotate-server-certificates: "true"
`

// state decides how one path stands on one machine (by hostname suffix and
// Talos version), with the validation message of an invalid one.
type state func(host, talos, document, path string) (server.IntentPathState, string)

type demoIntent struct {
	cluster string
	// first is saved, then replaced by text: the machines in outdated keep
	// a report against the first version.
	first, text string
	outdated    []string
	notReported []string
	state       state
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
		state: func(host, _, document, path string) (server.IntentPathState, string) {
			switch {
			case path == "machine.network.nameservers" && (host == "prod-us-gw-w-007" || host == "prod-us-gw-w-019"):
				return server.IntentDiffers, ""
			case path == "machine.features.hostDNS.enabled" && host == "prod-us-gw-w-012":
				return server.IntentAbsent, ""
			case document == "KubeletConfig" && (host == "prod-us-gw-w-019" || host == "prod-us-gw-w-020"):
				return server.IntentInvalid, core.MsgInvalidAt("extraArgs")
			case strings.Contains(path, "vm.max_map_count") && host == "prod-us-gw-w-020":
				return server.IntentDiffers, ""
			}
			return server.IntentMatches, ""
		},
	},
	{
		cluster:     "prod-us-batch",
		text:        "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n---\napiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  rotate-server-certificates: \"true\"\n",
		notReported: []string{"prod-us-batch-w-001"},
		state: func(_, talos, document, _ string) (server.IntentPathState, string) {
			if document == "KubeletConfig" && talos == "v1.13.12" {
				return server.IntentInvalid, core.MsgUnknownKind("1.13", "KubeletConfig")
			}
			return server.IntentMatches, ""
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
		resp, err := srv.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: id, Body: &server.ClusterIntentCreate{Patches: ptr(first)}})
		if err != nil {
			return err
		}
		created, ok := resp.(server.CreateClusterIntent201JSONResponse)
		if !ok {
			return fmt.Errorf("intent of %s: %T %+v", d.cluster, resp, resp)
		}
		in := created.Body
		// report sends the reports of the machines that pass keep, against
		// the intent as it is now: an outdated report is one made before
		// the intent was saved again, as on the hub. A path of a layer that
		// reaches the machine is reported under the last such layer that
		// names it, as the agent reports it; the text's carry no layer.
		var seeded []seededLayer
		report := func(keep func(host string) bool, against server.ClusterIntent, text string, layers []seededLayer) error {
			for j := range c.size {
				host, talos := hostAndTalos(c, j)
				if contains(d.notReported, host) || !keep(host) {
					continue
				}
				paths, err := pathsOf(text)
				if err != nil {
					return err
				}
				mid := memory.MachineID(id, fmt.Sprintf("uuid-%s-%03d", c.name, j))
				owner := map[string]string{}
				for _, l := range layers {
					if l.machineID != mid && (l.role == "" || l.role != roleOf(host)) {
						continue
					}
					lp, err := pathsOf(l.text)
					if err != nil {
						return err
					}
					for _, p := range lp {
						k := p.Document + "\x00" + p.Path
						if _, ok := owner[k]; !ok && !hasPath(paths, p) {
							paths = append(paths, p)
						}
						owner[k] = l.id
					}
				}
				r := server.IntentReport{IntentVersion: &against.Version, IntentDigest: against.Digest, TalosVersion: ptr(talos), ReportedAt: ptr(now.Add(-time.Duration(40+j) * time.Second))}
				for _, p := range paths {
					st, msg := d.state(host, talos, p.Document, p.Path)
					e := server.IntentPathResult{Document: p.Document, Path: p.Path, State: st}
					if l := owner[p.Document+"\x00"+p.Path]; l != "" {
						e.LayerId = ptr(l)
					}
					if msg != "" {
						e.Message = ptr(msg)
					}
					r.Paths = append(r.Paths, e)
				}
				if err := srv.ReportIntent(mid, r); err != nil {
					return fmt.Errorf("report of %s: %w", host, err)
				}
			}
			return nil
		}
		if d.first != "" {
			if err := report(func(h string) bool { return contains(d.outdated, h) }, in, first, nil); err != nil {
				return err
			}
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
		if len(d.layers) > 0 {
			if in, seeded, err = seedLayers(ctx, srv, id, c, d.layers); err != nil {
				return fmt.Errorf("layers of %s: %w", d.cluster, err)
			}
		}
		if err := report(func(h string) bool { return !contains(d.outdated, h) }, in, d.text, seeded); err != nil {
			return err
		}
	}
	return nil
}

// seededLayer is a saved demo layer: its id, its role or machine, its text.
type seededLayer struct {
	id, role, machineID, text string
}

// roleOf is a demo machine's role, by its hostname.
func roleOf(host string) string {
	if strings.Contains(host, "-cp-") {
		return "controlplane"
	}
	return "worker"
}

// hasPath says whether paths name p.
func hasPath(paths []intent.Path, p intent.Path) bool {
	for _, x := range paths {
		if x.Document == p.Document && x.Path == p.Path {
			return true
		}
	}
	return false
}

// seedLayers saves the layers of a demo intent, in the order they take
// effect, and gives the intent as it then is, with the version the last
// layer gave it, and the layers saved.
func seedLayers(ctx context.Context, srv *memory.Server, id string, c demoCluster, layers []demoLayer) (server.ClusterIntent, []seededLayer, error) {
	var out []seededLayer
	for _, l := range layers {
		mid := ""
		var t server.IntentLayerTarget
		var err error
		if l.role != "" {
			err = t.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.MachineRole(l.role)})
		} else {
			for j := range c.size {
				if host, _ := hostAndTalos(c, j); host == l.host {
					mid = memory.MachineID(id, fmt.Sprintf("uuid-%s-%03d", c.name, j))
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
		out = append(out, seededLayer{id: made.Body.Id, role: l.role, machineID: mid, text: l.text})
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

// pathsOf are the paths of a version of the intent, in the order of its
// text, as the hub reads them.
func pathsOf(text string) ([]intent.Path, error) {
	paths, refused := intent.Check(text)
	if refused != nil {
		return nil, fmt.Errorf("refused: %v", refused)
	}
	return paths, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
