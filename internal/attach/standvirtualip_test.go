//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The control plane that holds Talos's virtual IP goes silent (make
// stand-e2e-virtual-ip), on a stand of three control planes: another one
// takes the address, and discovery names the silent one with it for half an
// hour. The silent machine must stay under its own address, not ready,
// and never be shown with the answers of the one that took the virtual IP;
// a request of every machine must change none. When its link is back, the
// same request ends done.
//
// The link is cut at the virtual machine, through the QEMU monitors in the
// directory MINOSD_E2E_VIRTUAL_IP, one NAME.monitor for each machine.

type e2eVirtualIPRun struct {
	e2eSettingsRun
	monitors  string
	setIntent func(text string) int64
	cleanup   *e2eCleanup
	// requests takes the names of the certificate requests the holder's
	// kubelet made after its link came back (ownRequest).
	requests map[string]bool
}

func e2eVirtualIP(t *testing.T, r *e2eVirtualIPRun) {
	t.Helper()
	ctx := context.Background()
	var cps []Node
	for _, n := range r.facts.Nodes {
		if n.ControlPlane {
			cps = append(cps, n)
		}
	}
	if len(cps) < 3 {
		t.Fatalf("the virtual IP phase needs three control planes, the stand has %d", len(cps))
	}
	four := netip.MustParseAddr(cps[0].Address).As4()
	four[3] = 200
	vip := netip.AddrFrom4(four).String()
	file := filepath.Join(t.TempDir(), "vip.yaml")
	if err := os.WriteFile(file, []byte("machine:\n  network:\n    interfaces:\n      - deviceSelector:\n          physical: true\n        dhcp: true\n        vip:\n          ip: "+vip+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range cps {
		mustTalosctl(t, r.a, []string{n.Address}, "patch", "machineconfig", "--patch", "@"+file, "--mode=no-reboot")
	}
	holder := r.waitHolder(t, vip, cps)
	t.Logf("virtual IP: %s is held by %s", vip, holder.Address)

	machines := func() []client.Machine {
		t.Helper()
		var page client.MachinePage
		if code := r.hub.call(http.MethodGet, "/api/v1alpha1/machines?clusterId="+r.cluster, nil, nil, &page); code != http.StatusOK {
			t.Fatalf("listing the machines: %d", code)
		}
		return page.Items
	}
	// of finds the machine of an address among those the hub shows.
	of := func(ms []client.Machine, address string) *client.Machine {
		for i := range ms {
			if len(ms[i].Addresses) > 0 && ms[i].Addresses[0] == address {
				return &ms[i]
			}
		}
		return nil
	}
	before := of(machines(), holder.Address)
	if before == nil || !before.Ready {
		t.Fatalf("virtual IP: the hub does not show the holder %s ready before the cut", holder.Address)
	}
	monitor := filepath.Join(r.monitors, before.Hostname+".monitor")
	if _, err := os.Stat(monitor); err != nil {
		t.Fatalf("the monitor of %s: %v", holder.Address, err)
	}
	version := r.setIntent(e2eLabelIntent(t, r.talos, "vip"))
	waitReports(t, r.hub, r.base, version, len(r.facts.Nodes))

	on := false
	r.cleanup.add(func() {
		if !on {
			if err := e2eKubeLink(monitor, true); err != nil {
				t.Errorf("THE LINK OF %s MAY STILL BE CUT: %v", holder.Address, err)
			}
		}
	})
	if err := e2eKubeLink(monitor, false); err != nil {
		t.Fatalf("cutting the link of %s: %v", holder.Address, err)
	}
	cut := time.Now()
	rest := slices.DeleteFunc(slices.Clone(cps), func(n Node) bool { return n.Address == holder.Address })
	taker := r.waitHolder(t, vip, rest)
	t.Logf("virtual IP: %s took it %s after the link of %s was cut", taker.Address, time.Since(cut).Round(time.Second), holder.Address)

	// steady holds that the view names nobody by the virtual IP and keeps
	// the silent machine under its own id and address.
	steady := func(what string) *client.Machine {
		t.Helper()
		ms := machines()
		if m := of(ms, vip); m != nil {
			t.Fatalf("virtual IP: %s: the hub shows %s (%s) under the virtual IP", what, m.Hostname, m.Id)
		}
		m := of(ms, holder.Address)
		if m == nil || m.Id != before.Id || m.Hostname != before.Hostname {
			t.Fatalf("virtual IP: %s: the silent machine %s is not shown under its own address: %+v", what, holder.Address, m)
		}
		if len(ms) != len(r.facts.Nodes) {
			t.Fatalf("virtual IP: %s: the hub shows %d machines, want %d", what, len(ms), len(r.facts.Nodes))
		}
		return m
	}
	for deadline := time.Now().Add(5 * time.Minute); steady("after the cut").Ready; time.Sleep(5 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("virtual IP: 5 minutes after the cut the hub still shows %s ready", holder.Address)
		}
	}
	t.Logf("virtual IP: the hub shows %s not ready, under its own address, %s after the cut", holder.Address, time.Since(cut).Round(time.Second))

	ar := r.request("every machine with the holder silent", version)
	if ar.State != client.ApplyFailed {
		t.Errorf("virtual IP: the request ended %s; want failed", ar.State)
	}
	for _, m := range ar.Machines {
		if m.Machine == vip {
			t.Error("virtual IP: the request names a machine by the virtual IP")
		}
		if m.State == client.MachineApplyConfirmed || slices.ContainsFunc(e2eStepsOf(m), func(s client.MachineApplyStep) bool { return s.Step == client.ApplyStepSentTry }) {
			t.Errorf("virtual IP: %s was changed with a control plane silent: %s", m.Machine, e2eSteps(m))
		}
	}
	if on := r.labelled(t); on != 0 {
		t.Errorf("virtual IP: the label is on %d nodes after the refused request", on)
	}
	steady("after the request")

	if err := e2eKubeLink(monitor, true); err != nil {
		t.Fatalf("giving %s its link back: %v", holder.Address, err)
	}
	on = true
	for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(5 * time.Second) {
		if steady("the link back").Ready && !slices.ContainsFunc(machines(), func(m client.Machine) bool { return !m.Ready }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("virtual IP: %s is not ready 10 minutes after its link came back", holder.Address)
		}
	}
	mustKubectl(t, r.a, nil, "wait", "node", "--all", "--for=condition=Ready", "--timeout=300s")
	waitReports(t, r.hub, r.base, version, len(r.facts.Nodes))
	// Before minosd writes anything: what the cut itself left.
	for _, c := range kubeletRequests(t, r.a) {
		if c.created.Before(cut.Truncate(time.Second)) {
			continue
		}
		t.Logf("virtual IP: after the cut %s asked for a certificate: %s at %s", c.node, c.name, c.created.UTC().Format(time.TimeOnly))
		if c.node == before.Hostname {
			r.requests[c.name] = true
		}
	}
	ar = r.request("every machine with the holder back", version)
	if ar.State != client.ApplyDone || len(ar.Machines) != len(r.facts.Nodes) {
		t.Errorf("virtual IP: the request after the link came back ended %s with %d machines", ar.State, len(ar.Machines))
	}
	if on := r.labelled(t); on != len(r.facts.Nodes) {
		t.Errorf("virtual IP: the label is on %d nodes; want %d", on, len(r.facts.Nodes))
	}
	if _, err := r.a.kubectl(ctx, nil, "get", "--raw", "/readyz"); err != nil {
		t.Errorf("virtual IP: the API server is not ready: %v", err)
	}
	t.Logf("virtual IP: the holder's silence changed no machine; with it back the request ended %s", ar.State)
}

// labelled counts the nodes that have the label of the phase.
func (r *e2eVirtualIPRun) labelled(t *testing.T) int {
	t.Helper()
	return len(strings.Fields(string(mustKubectl(t, r.a, nil, "get", "nodes", "--selector", e2eApplyLabel+"=vip", "-o", "name"))))
}

// waitHolder waits until one of the nodes holds the virtual IP.
func (r *e2eVirtualIPRun) waitHolder(t *testing.T, vip string, nodes []Node) Node {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(3 * time.Second) {
		for _, n := range nodes {
			out, err := r.a.talosctl(context.Background(), []string{n.Address}, "get", "addresses", "-o", "json")
			if err != nil {
				continue
			}
			dec := json.NewDecoder(bytes.NewReader(out))
			for {
				var a struct {
					Spec struct {
						Address string `json:"address"`
					} `json:"spec"`
				}
				if err := dec.Decode(&a); err != nil {
					if !errors.Is(err, io.EOF) {
						t.Fatalf("the addresses of %s cannot be read: %v", n.Address, err)
					}
					break
				}
				if strings.HasPrefix(a.Spec.Address, vip+"/") {
					return n
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no control plane holds the virtual IP %s within 3 minutes", vip)
		}
	}
}
