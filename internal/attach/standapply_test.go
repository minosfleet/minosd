//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The manage mode through the API (make stand-e2e-apply): between the
// first view and the faults, the owner switches the agent to the manage
// mode with manage.yaml, sets the cluster's setting apply to onRequest,
// and asks for two apply requests:
//
//  1. An intent of one node label: the request must end done, every
//     machine confirmed, and the label must be on every Kubernetes node.
//  2. An intent that cuts the worker off its network (the engine's stand
//     trial's two routes, on the link of the worker's hardware address
//     only, so that a control plane has no such link): the control plane is
//     confirmed, the worker's try is taken back by its window, the worker
//     ends rolledBack and the request failed.
//
// Then the agent goes back to the observe mode, every machine gets its
// configuration from before the phase back, and the run goes on to its
// detach, whose comparison with the cluster before attach holds what the
// phase changed. Nothing of a configuration is printed: states, reasons and
// counts.

// e2eApplyTime is what the phase adds to the body of a line.
const e2eApplyTime = 45 * time.Minute

// e2eApplyLabel is the label the first request puts on every node.
const e2eApplyLabel = "minosd.io/apply-e2e"

// e2eRevertLabel is the label the revert takes back.
const e2eRevertLabel = "minosd.io/apply-e2e-revert"

// waitReports waits until every machine's report is against the version,
// so that the apply request keeps what the machines had before it.
func waitReports(t *testing.T, hub *e2eHub, base string, version int64, machines int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		var page client.IntentReportPage
		if code := hub.call(http.MethodGet, base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("reading the reports: %d", code)
		}
		n := 0
		for _, r := range page.Items {
			if r.Comparison == client.Current && r.IntentVersion != nil && *r.IntentVersion == version {
				n++
			}
		}
		if n == machines {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d machines reported against version %d after 5 minutes", n, machines, version)
		}
	}
}

// leasesRenewed waits until the Kubernetes API is back for those inside the
// cluster too: until the Lease of every node, which its kubelet renews, and
// the agent's own were renewed after since, when the API answered kubectl
// again. It says how long each took: an agent that comes back long after the
// kubelets holds on to something of its own.
func leasesRenewed(t *testing.T, a *Access, since time.Time, agentLog func() string) {
	t.Helper()
	took := map[string]time.Duration{}
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(time.Second) {
		late := []string{}
		for _, ns := range []string{"kube-node-lease", Namespace} {
			out, err := a.kubectl(context.Background(), nil, "get", "leases.coordination.k8s.io", "--namespace", ns,
				"-o", `jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.renewTime}{" "}{.spec.holderIdentity}{"\n"}{end}`)
			if err != nil {
				late = append(late, ns)
				continue
			}
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				name, rest, _ := strings.Cut(l, " ")
				at, holder, _ := strings.Cut(rest, " ")
				renewed, err := time.Parse(time.RFC3339Nano, at)
				// One let go is renewed too, by the one that let it go.
				if err != nil || holder == "" || renewed.Before(since) {
					late = append(late, ns+"/"+name)
				} else if _, ok := took[ns+"/"+name]; !ok {
					took[ns+"/"+name] = renewed.Sub(since).Round(time.Second)
				}
			}
		}
		if len(late) == 0 {
			t.Logf("the Leases were renewed again, after the API answered from outside: %v", took)
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("%s after the API answered from outside these Leases are not renewed: %v; the others: %v.\nThe agent's log:\n%s",
				time.Since(since).Round(time.Second), late, took, agentLog())
			return
		}
	}
}

// e2eApplyRun is what the phase needs of the run.
type e2eApplyRun struct {
	a           *Access
	facts       *Facts
	hub         *e2eHub
	clusterID   string
	out         string // the directory attach wrote into
	cleanup     *e2eCleanup
	show        func(what, text string) string
	pods        func() string
	agentLog    func() string
	manageImage string
	// plantNoop asks the added version again in place of its revert: a
	// request that ends done and changes nothing, which the revert's
	// checks must refuse; caught is then said to be caught.
	plantNoop bool
	// plantHand is e2eWhole's plant (e2ePlantHand).
	plantHand bool
	caught    map[string]string
	// matrix runs the apply matrix (standmatrix_test.go) before the
	// phase's own steps.
	matrix bool
	// settingsForm runs the settings form's walk (standsettingsform_test.go)
	// in place of the phase's own steps.
	settingsForm bool
	// midRun kills the hub, then the agent, in the middle of an apply
	// (standmidrun_test.go), in place of the phase's own steps.
	midRun bool
	// virtualIP, a directory of QEMU monitors, runs the virtual IP phase
	// (standvirtualip_test.go) in place of the phase's own steps.
	virtualIP string
	// linkRequests takes the names of the certificate requests that are
	// the run's own doing: after the link it cut (e2eVirtualIPRun.requests)
	// and after the configurations it gave back.
	linkRequests map[string]bool
}

// e2eLabelIntent is the label intent of a Talos line, as the engine's
// stand trial gives it, with the label's value.
func e2eLabelIntent(t *testing.T, talos, value string) string {
	t.Helper()
	switch {
	case strings.HasPrefix(talos, "v1.13."):
		return "machine:\n  nodeLabels:\n    " + e2eApplyLabel + ": \"" + value + "\"\n"
	case strings.HasPrefix(talos, "v1.14."):
		return "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  " + e2eApplyLabel + ": \"" + value + "\"\n"
	}
	t.Fatalf("no label intent of the apply phase is written for Talos %q", talos)
	return ""
}

// e2eAPIServerIntent is a flag of the API server, in the form of the
// Talos line of a cluster first configured on that line.
func e2eAPIServerIntent(t *testing.T, talos string) string {
	t.Helper()
	return e2eAPIServerIntentOf(t, talos, "7")
}

// e2eAPIServerIntentOf is the API server's audit-log-maxage of the value.
func e2eAPIServerIntentOf(t *testing.T, talos, value string) string {
	t.Helper()
	switch {
	case strings.HasPrefix(talos, "v1.13."):
		return "cluster:\n  apiServer:\n    extraArgs:\n      audit-log-maxage: \"" + value + "\"\n"
	case strings.HasPrefix(talos, "v1.14."):
		return "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nextraArgs:\n  audit-log-maxage: \"" + value + "\"\n"
	}
	t.Fatalf("no API server intent of the apply phase is written for Talos %q", talos)
	return ""
}

// e2eCutIntent cuts the machine of the hardware address off its /24.
func e2eCutIntent(worker netip.Addr, mac string) string {
	b := worker.As4()
	net := fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])
	return fmt.Sprintf("machine:\n  network:\n    interfaces:\n      - deviceSelector:\n          hardwareAddr: %[2]s\n        dhcp: true\n        routes:\n"+
		"          - network: %[1]s.0/25\n            gateway: %[1]s.250\n          - network: %[1]s.128/25\n            gateway: %[1]s.250\n", net, mac)
}

// errNoPhysicalLink: the machine's links were read, and none is physical and up.
var errNoPhysicalLink = errors.New("no physical link that is up")

// physicalAddress is the hardware address of the machine's one physical
// link that is up.
func physicalAddress(ctx context.Context, a *Access, node string) (string, error) {
	out, err := a.talosctl(ctx, []string{node}, "get", "links", "-o", "json")
	if err != nil {
		return "", err
	}
	var found []string
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var l struct {
			Spec struct {
				Kind             string `json:"kind"`
				Type             string `json:"type"`
				HardwareAddr     string `json:"hardwareAddr"`
				OperationalState string `json:"operationalState"`
				BusPath          string `json:"busPath"`
			} `json:"spec"`
		}
		if err := dec.Decode(&l); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", fmt.Errorf("the links of %s cannot be read: %w", node, err)
		}
		s := l.Spec
		if s.Kind == "" && s.Type == "ether" && s.HardwareAddr != "" && s.OperationalState == "up" && s.BusPath != "" {
			found = append(found, s.HardwareAddr)
		}
	}
	if len(found) == 0 {
		return "", fmt.Errorf("%s: %w", node, errNoPhysicalLink)
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%s has %d physical links that are up, want one", node, len(found))
	}
	return found[0], nil
}

// machineConfigs reads every machine's configuration, kept in memory only.
func machineConfigs(ctx context.Context, a *Access, facts *Facts) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, n := range facts.Nodes {
		raw, err := a.talosctl(ctx, []string{n.Address}, "get", "machineconfig", "v1alpha1", "-o", "json")
		if err != nil {
			return nil, fmt.Errorf("the configuration of %s cannot be read", n.Address)
		}
		var answer machineConfigAnswer
		if err := json.Unmarshal(raw, &answer); err != nil || answer.Spec == "" {
			return nil, fmt.Errorf("the configuration of %s cannot be parsed", n.Address)
		}
		out[n.Address] = []byte(answer.Spec)
	}
	return out, nil
}

func e2eApply(t *testing.T, r *e2eApplyRun) {
	t.Helper()
	ctx := context.Background()
	hub, a := r.hub, r.a
	base := "/api/v1alpha1/clusters/" + r.clusterID
	var cp, worker Node
	for _, n := range r.facts.Nodes {
		if n.ControlPlane && cp.Address == "" {
			cp = n
		}
		if !n.ControlPlane && worker.Address == "" {
			worker = n
		}
	}
	if cp.Address == "" || worker.Address == "" {
		t.Fatal("the apply phase needs a control plane and a worker")
	}

	// What every machine holds now, to be given back at the end of the
	// phase, also when it fails.
	originals, err := machineConfigs(ctx, a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	observeAgain := func() error {
		if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "rolebinding,role", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		if _, err := a.kubectl(ctx, nil, "--namespace", OutsideNamespace, "delete", "rolebinding,role", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		if _, err := a.kubectl(ctx, nil, "delete", "clusterrolebinding,clusterrole", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		_, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", filepath.Join(r.out, FileAgent))
		return err
	}
	restore := func() {
		began := time.Now().Truncate(time.Second)
		for addr, raw := range originals {
			args := []string{"--talosconfig", a.Talosconfig}
			if a.TalosContext != "" {
				args = append(args, "--context", a.TalosContext)
			}
			args = append(args, "--nodes", addr, "apply-config", "--mode", "no-reboot", "--file", "/dev/stdin")
			cmd := exec.CommandContext(ctx, a.talosctlBin(), args...)
			cmd.Stdin = bytes.NewReader(raw)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("THE CONFIGURATION OF %s WAS NOT GIVEN BACK: %v: %s", addr, err, r.show("what talosctl apply-config printed", string(out)))
			}
		}
		t.Logf("the configuration of %d machines was given back", len(originals))
		// What goes back takes the apply phase's flag off the API server
		// (its values 7 and notanumber; Talos's own default, 30, stays):
		// Talos renders its static pod anew and the kubelet restarts it,
		// and with one control plane the Kubernetes API is gone until it
		// is up again. What follows reads it, so this waits until no
		// control plane's static pod carries the flag and the API has
		// answered ready for 30 s in a row.
		var cps []string
		for _, n := range r.facts.Nodes {
			if n.ControlPlane {
				cps = append(cps, n.Address)
			}
		}
		deadline, steady := time.Now().Add(5*time.Minute), time.Time{}
		for ; ; time.Sleep(5 * time.Second) {
			pods, perr := a.talosctl(ctx, cps, "get", "staticpods", "-o", "json")
			_, kerr := a.kubectl(ctx, nil, "get", "--raw", "/readyz")
			switch {
			case perr != nil || bytes.Contains(pods, []byte("audit-log-maxage=7")) || bytes.Contains(pods, []byte("audit-log-maxage=notanumber")) || kerr != nil:
				steady = time.Time{}
			case steady.IsZero():
				steady = time.Now()
			case time.Since(steady) >= 30*time.Second:
				t.Logf("the API server runs without the apply phase's flag and has answered ready for 30 s")
				// A DHCP document given back starts DHCP anew: the host name
				// falls back to Talos's own for a moment, and Talos drops the
				// kubelet's certificate, which asks for a new one. The agent
				// is in the observe mode by now and writes nothing.
				for _, c := range kubeletRequests(t, a) {
					if !c.created.Before(began) {
						t.Logf("the configuration given back: %s asked for a certificate: %s at %s", c.node, c.name, c.created.UTC().Format(time.TimeOnly))
						r.linkRequests[c.name] = true
					}
				}
				leasesRenewed(t, a, steady, r.agentLog)
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("5 minutes after the configuration was given back the API server is not steady without the apply phase's flag (talosctl: %v, readyz: %v)", perr, kerr)
				return
			}
		}
	}
	restored := false
	r.cleanup.add(func() {
		if restored {
			return
		}
		t.Log("cleaning up the apply phase: the agent back to observe, the machines' configuration back")
		if err := observeAgain(); err != nil {
			t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
		}
		restore()
	})

	readCluster := func() client.Cluster {
		t.Helper()
		var c client.Cluster
		if code := hub.call(http.MethodGet, base, nil, nil, &c); code != http.StatusOK {
			t.Fatalf("reading the cluster: %d", code)
		}
		return c
	}
	waitMode := func(mode client.AgentMode) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(3 * time.Second) {
			if readCluster().Attachment.Mode == mode {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the hub does not show the agent's mode %s within 5 minutes.\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
					mode, r.pods(), r.agentLog(), hub.logTail())
			}
		}
	}

	// holderOn waits for the rollout of the agent's Deployment to end and
	// for the pod that holds the agent's Lease to run on any node but the
	// one of the address avoid (any node for ""), then for a report after
	// that. A holder on that node is deleted, so the pod that stands by
	// takes over; the manage mode tolerates a cordon, so deleting is the
	// only steer.
	holderOn := func(what, avoid string) {
		t.Helper()
		deleted := 0
		for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(3 * time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the agent's pod that holds the Lease does not run off %q within 10 minutes.\nThe pods and events:\n%s\nThe agent's log:\n%s",
					what, avoid, r.pods(), r.agentLog())
			}
			mustKubectl(t, a, nil, "--namespace", Namespace, "rollout", "status", "deployment/"+AgentName, "--timeout=300s")
			holder := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
				"-o", "jsonpath={.spec.holderIdentity}")))
			out := mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
				"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.hostIP} {.status.phase} {.metadata.deletionTimestamp}{"\n"}{end}`)
			name, node, running := "", "", 0
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				f := strings.Fields(line)
				if len(f) != 3 || f[2] != "Running" {
					continue
				}
				running++
				if holder != "" && strings.HasPrefix(holder, f[0]+"_") {
					name, node = f[0], f[1]
				}
			}
			if name == "" || running != 2 {
				continue
			}
			if avoid != "" && node == avoid {
				if deleted++; deleted > 4 {
					t.Fatalf("%s: the Lease stays on %s after %d deletes.\nThe pods and events:\n%s", what, avoid, deleted-1, r.pods())
				}
				t.Logf("%s: the agent's pod %s holds the Lease on %s; deleting it so the pod that stands by takes over", what, name, node)
				mustKubectl(t, a, nil, "--namespace", Namespace, "delete", "pod", name, "--wait=true", "--timeout=120s")
				continue
			}
			found := time.Now()
			for until := found.Add(3 * time.Minute); ; time.Sleep(3 * time.Second) {
				c := readCluster()
				if c.Attachment.Mode == client.Manage && c.Attachment.LastSeenAt != nil && c.Attachment.LastSeenAt.After(found) {
					t.Logf("%s: the agent's pod %s holds the Lease on %s and reports", what, name, node)
					return
				}
				if time.Now().After(until) {
					t.Fatalf("%s: no report in the manage mode within 3 minutes of the holder %s on %s.\nThe agent's log:\n%s", what, name, node, r.agentLog())
				}
			}
		}
	}

	// A request before anything is switched is refused for the setting.
	var conflict client.ApplyProblem
	if code := hub.callWith(http.MethodPost, base+"/apply-requests", client.ApplyRequestCreate{IntentVersion: 1}, &conflict); code != http.StatusConflict || conflict.Conflict != client.ApplyConflictApplyOff {
		t.Errorf("a request under report: %d %q", code, conflict.Conflict)
	}

	// The owner's switch, in the cluster.
	if _, err := os.Stat(filepath.Join(r.out, FileManage)); err != nil {
		t.Fatalf("attach wrote no %s", FileManage)
	}
	switched := time.Now()
	if _, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", filepath.Join(r.out, FileManage)); err != nil {
		t.Fatalf("applying %s: %v", FileManage, err)
	}
	// The manage mode's ClusterRole and its binding, and its Role and
	// RoleBinding in kube-system, are in the cluster, with attach's mark.
	if cw, err := a.readClusterWide(ctx); err != nil {
		t.Fatalf("reading the manage mode's ClusterRole: %v", err)
	} else if ours, foreign := classifyClusterWide(cw); len(ours) != len(ClusterWide) || len(foreign) != 0 {
		t.Fatalf("after %s, outside the namespace: ours %d, foreign %d", FileManage, len(ours), len(foreign))
	}
	waitMode(client.Manage)
	t.Logf("the hub shows the agent in the manage mode %s after manage.yaml was applied", time.Since(switched).Round(time.Second))
	// manage.yaml rolls the agent's two pods over one at a time: a request
	// asked of a pod that is then replaced fails across the hand-over, so
	// every request waits for the rollout's end and a report after it.
	holderOn("after manage.yaml", "")
	// The hub shows the image the reporting pod runs: the manage image this
	// test applied, read by the agent from its own pod.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(3 * time.Second) {
		img := readCluster().Attachment.AgentImage
		if img != nil && *img == r.manageImage {
			t.Logf("the hub shows the agent's image %s", *img)
			break
		}
		if time.Now().After(deadline) {
			shown := "none"
			if img != nil {
				shown = *img
			}
			t.Fatalf("the hub shows the agent's image %s, want the manage image applied, %s.\nThe pods and events:\n%s\nThe agent's log:\n%s",
				shown, r.manageImage, r.pods(), r.agentLog())
		}
	}

	c := readCluster()
	var replaced client.Cluster
	if code := hub.callWith(http.MethodPut, base, client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptrTo(client.OnRequest)},
		&replaced, "If-Match", `"`+c.Etag+`"`); code != http.StatusOK || replaced.Apply == nil || *replaced.Apply != client.OnRequest {
		t.Fatalf("setting apply to onRequest: %d", code)
	}

	// setIntent writes a change into the cluster's settings, as adopted
	// (standadopt_test.go), and returns their version once every machine is
	// compared with it: the hub takes no apply before (intentNotCompared).
	// Each call takes the one before it back.
	setIntent := func(text string) int64 {
		t.Helper()
		var cur client.ClusterIntent
		if code := hub.call(http.MethodGet, base+"/intent", nil, nil, &cur); code != http.StatusOK {
			t.Fatalf("reading the intent: %d", code)
		}
		text = hub.overAdopted(t, text)
		var in client.ClusterIntent
		if code := hub.callWith(http.MethodPut, base+"/intent", client.ClusterIntentReplace{Patches: &text}, &in, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
			t.Fatalf("replacing the intent: %d", code)
		}
		waitReports(t, hub, base, in.Version, len(r.facts.Nodes))
		return in.Version
	}
	// request asks for an apply of the version, on the machines of the ids
	// when there are any, and waits for its end.
	// atOnce, when set, is the next request's workersAtOnce.
	atOnce := ""
	// during, when set, is called once in the next request, as soon as a
	// machine is under a try: Talos holds the change and nothing kept it.
	var during func()
	request := func(what string, version int64, ids ...string) client.ApplyRequest {
		t.Helper()
		var ar client.ApplyRequest
		body := client.ApplyRequestCreate{IntentVersion: version}
		if len(ids) > 0 {
			body.MachineIds = &ids
		}
		if atOnce != "" {
			w := atOnce
			body.WorkersAtOnce = &w
			atOnce = ""
		}
		// The warnings the request must acknowledge, of the paths that
		// change on its machines: a request without them is refused
		// naming them, as the console sees it, and is then made
		// acknowledging them; a request that needs none is made at once.
		var first json.RawMessage
		switch code := hub.callWith(http.MethodPost, base+"/apply-requests", body, &first); code {
		case http.StatusCreated:
			if err := json.Unmarshal(first, &ar); err != nil {
				t.Fatal(err)
			}
		case http.StatusConflict:
			var refused client.ApplyProblem
			if err := json.Unmarshal(first, &refused); err != nil {
				t.Fatal(err)
			}
			if refused.Conflict != client.ApplyConflictWarningsNotAcknowledged || refused.Warnings == nil || len(*refused.Warnings) == 0 {
				t.Fatalf("%s: the request is refused: %q %v", what, refused.Conflict, refused.Warnings)
			}
			body.AcknowledgedWarnings = refused.Warnings
			t.Logf("%s: the version warns %v; acknowledged", what, *refused.Warnings)
			if code := hub.call(http.MethodPost, base+"/apply-requests", nil, body, &ar); code != http.StatusCreated {
				t.Fatalf("%s: the request: %d\n%s", what, code, hub.logTail())
			}
		default:
			t.Fatalf("%s: the request: %d\n%s", what, code, hub.logTail())
		}
		asked := time.Now()
		poll := func() time.Duration {
			if during != nil {
				return time.Second
			}
			return 10 * time.Second
		}
		var states []string
		for deadline := asked.Add(20 * time.Minute); ; time.Sleep(poll()) {
			// A fresh value each read: decoding into the last one keeps its
			// fields where the new answer omits them.
			id := ar.Id
			ar = client.ApplyRequest{}
			if code := hub.call(http.MethodGet, base+"/apply-requests/"+id, nil, nil, &ar); code != http.StatusOK {
				t.Fatalf("%s: reading the request: %d", what, code)
			}
			if len(states) == 0 || states[len(states)-1] != string(ar.State) {
				states = append(states, string(ar.State))
			}
			if ar.State == client.ApplyDone || ar.State == client.ApplyFailed || ar.State == client.ApplyCanceled {
				during = nil
				break
			}
			if during != nil && slices.ContainsFunc(ar.Machines, underTry) {
				during()
				during = nil
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the request is %s after 20 minutes.\nThe pods and events:\n%s\nThe agent's log:\n%s", what, ar.State, r.pods(), r.agentLog())
			}
		}
		var ms []string
		for _, m := range ar.Machines {
			reason := ""
			if m.Reason != nil {
				reason = " " + string(*m.Reason)
			}
			ms = append(ms, fmt.Sprintf("%s (control plane %v) %s%s, steps: %s", m.Machine, m.ControlPlane, m.State, reason, e2eSteps(m)))
		}
		why := ""
		if ar.Reason != nil {
			why = string(*ar.Reason)
		}
		// By the hub's own clock: how long the request waited for the
		// agent to take it, and to say that it runs it. sentAt is the last
		// time it was given: after a takeover it is the next session's.
		if ar.SentAt != nil {
			started := "never"
			if ar.StartedAt != nil {
				started = ar.StartedAt.Sub(ar.CreatedAt).String()
			}
			t.Logf("%s: the agent ran the request %s after it was made, and was last given it %s after", what, started, ar.SentAt.Sub(ar.CreatedAt))
		}
		t.Logf("%s: the request went %s in %s, reason %q; machines: %s", what, strings.Join(states, " -> "), time.Since(asked).Round(time.Second), why, strings.Join(ms, "; "))
		b, _ := json.Marshal(ar)
		// The log's paths are the intent's own paths, which name its
		// fields: the rest of the answer never does.
		bare := ar
		bare.Machines = nil
		nb, _ := json.Marshal(bare)
		var steps []string
		for _, m := range ar.Machines {
			mb, _ := json.Marshal(client.MachineApplyProgress{Machine: m.Machine, State: m.State, Reason: m.Reason})
			steps = append(steps, string(mb))
			for _, st := range e2eStepsOf(m) {
				if st.Paths != nil && st.Step != client.ApplyStepBuilt {
					t.Errorf("%s: %s: paths on the %s step", what, m.Machine, st.Step)
				}
				st.Paths = nil
				sb, _ := json.Marshal(st)
				steps = append(steps, string(sb))
			}
		}
		if rest := string(nb) + strings.Join(steps, ""); strings.Contains(rest, "nodeLabels") || strings.Contains(rest, "deviceSelector") {
			t.Errorf("%s: the request carries the intent's text", what)
		}
		_ = r.show("the API's answer", string(b))
		return ar
	}
	// lastStep says whether a machine's log ends with the step and the
	// outcome, and, when gated, has a failed step before it: a check with
	// its gate, a try whose answer was lost to the cut, or the wait called
	// off when the cut took the agent's link to the hub with it.
	lastStep := func(what string, m *client.MachineApplyProgress, step client.ApplyStepKind, outcome client.ApplyStepOutcome, gated bool) {
		t.Helper()
		steps := e2eStepsOf(*m)
		if len(steps) == 0 {
			t.Errorf("%s: %s has no log", what, m.Machine)
			return
		}
		if l := steps[len(steps)-1]; l.Step != step || l.Outcome != outcome {
			t.Errorf("%s: the log of %s ends %s %s; want %s %s", what, m.Machine, l.Step, l.Outcome, step, outcome)
		}
		if gated && !slices.ContainsFunc(steps[:len(steps)-1], func(s client.MachineApplyStep) bool {
			return s.Outcome == client.ApplyStepFailed
		}) {
			t.Errorf("%s: the log of %s has no failed step before its end", what, m.Machine)
		}
	}
	machineOf := func(ar client.ApplyRequest, addr string) *client.MachineApplyProgress {
		for i := range ar.Machines {
			if ar.Machines[i].Machine == addr {
				return &ar.Machines[i]
			}
		}
		return nil
	}

	if r.matrix {
		e2eMatrix(t, &e2eMatrixRun{r: r, base: base, cp: cp, w: worker, holderOn: holderOn, restore: restore})
	}

	if r.settingsForm {
		e2eSettingsForm(t, e2eSettingsRun{hub: hub, a: a, facts: r.facts, base: base, cluster: r.clusterID, talos: cp.Talos, request: request})
	}
	if r.virtualIP != "" {
		e2eVirtualIP(t, &e2eVirtualIPRun{e2eSettingsRun: e2eSettingsRun{hub: hub, a: a, facts: r.facts, base: base, cluster: r.clusterID, talos: cp.Talos, request: request},
			monitors: r.virtualIP, setIntent: setIntent, cleanup: r.cleanup, requests: r.linkRequests})
	}
	if r.midRun {
		(&e2eMidRun{hub: hub, a: a, facts: r.facts, base: base, pods: r.pods, agentLog: r.agentLog, setIntent: setIntent, holderOn: holderOn,
			request: func(what string, version int64, strike func()) client.ApplyRequest {
				during = strike
				return request(what, version)
			}}).run(t)
	}
	if !r.settingsForm && !r.midRun && r.virtualIP == "" {
		// 0. A label on the worker alone: a request of one chosen machine.
		// The control plane is not chosen and keeps no such label.
		var listed client.MachinePage
		if code := hub.call(http.MethodGet, "/api/v1alpha1/machines?clusterId="+r.clusterID, nil, nil, &listed); code != http.StatusOK {
			t.Fatalf("listing the machines: %d", code)
		}
		workerID, cpID := "", ""
		for _, m := range listed.Items {
			// Found by its address, which stands first; its name is its host
			// name.
			if len(m.Addresses) > 0 && m.Addresses[0] == worker.Address {
				workerID = m.Id
			}
			if len(m.Addresses) > 0 && m.Addresses[0] == cp.Address {
				cpID = m.Id
			}
		}
		if workerID == "" {
			t.Fatalf("the worker %s is not among the cluster's machines", worker.Address)
		}
		ar := request("a node label on the worker alone", setIntent(e2eLabelIntent(t, cp.Talos, "0")), workerID)
		if ar.State != client.ApplyDone || ar.MachineIds == nil || len(*ar.MachineIds) != 1 || (*ar.MachineIds)[0] != workerID {
			t.Errorf("a label on the worker alone: %s for %v; want done for the worker", ar.State, ar.MachineIds)
		}
		if m := machineOf(ar, worker.Address); m == nil || m.State != client.MachineApplyConfirmed {
			t.Errorf("a label on the worker alone: the worker did not end confirmed: %+v", m)
		} else {
			lastStep("a label on the worker alone", m, client.ApplyStepKept, client.ApplyStepDone, false)
		}
		if m := machineOf(ar, cp.Address); m == nil || m.State != client.MachineApplyNotChosen {
			t.Errorf("a label on the worker alone: the control plane did not end notChosen: %+v", m)
		} else if m.Steps != nil && len(*m.Steps) > 0 {
			t.Errorf("a label on the worker alone: the control plane, not chosen, has a log: %+v", *m.Steps)
		}
		alone := strings.Fields(string(mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/apply-e2e}{" "}{end}`)))
		if len(alone) != 1 || alone[0] != "0" {
			t.Errorf("the label of the worker alone is on %v; want one node with 0", alone)
		}

		// 1. A label, with workers one at a time said explicitly: a change of
		// node labels only waits for the Node, not the settling time.
		atOnce = "1"
		ar = request("a node label", setIntent(e2eLabelIntent(t, cp.Talos, "1")))
		if ar.State != client.ApplyDone || len(ar.Machines) != len(r.facts.Nodes) {
			t.Errorf("a node label: %s with %d machines; want done with %d", ar.State, len(ar.Machines), len(r.facts.Nodes))
		}
		if ar.WorkersAtOnce == nil || *ar.WorkersAtOnce != "1" {
			t.Errorf("a node label: workersAtOnce read back as %v; want 1", ar.WorkersAtOnce)
		}
		for _, m := range ar.Machines {
			steps := e2eStepsOf(m)
			var shows *client.MachineApplyStep
			for i := range steps {
				switch steps[i].Step {
				case client.ApplyStepNodeShows:
					shows = &steps[i]
				case client.ApplyStepSettled:
					t.Errorf("a node label: %s waited the settling time: %s", m.Machine, e2eSteps(m))
				}
			}
			if shows == nil || shows.Outcome != client.ApplyStepDone {
				t.Errorf("a node label: %s has no wait for its Node that passed: %s", m.Machine, e2eSteps(m))
			}
			if m.StartedAt == nil || m.EndedAt == nil {
				t.Errorf("a node label: %s has no start or end", m.Machine)
				continue
			}
			// The settling time alone is 80 s: a machine of this change ends
			// well within it.
			took := m.EndedAt.Sub(*m.StartedAt)
			seen := -1
			if shows != nil && shows.Seconds != nil {
				seen = int(*shows.Seconds)
			}
			t.Logf("a node label: %s (control plane %v) took %s, its Node showed the change %d s after the try", m.Machine, m.ControlPlane, took.Round(time.Second), seen)
			if took >= 60*time.Second {
				t.Errorf("a node label: %s took %s; a change of node labels only should not wait the settling time", m.Machine, took)
			}
		}
		for _, m := range ar.Machines {
			if m.State != client.MachineApplyConfirmed || m.MachineId == nil {
				t.Errorf("a node label: %s ended %s", m.Machine, m.State)
			}
			lastStep("a node label", &m, client.ApplyStepKept, client.ApplyStepDone, false)
		}
		labels := strings.Fields(string(mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/apply-e2e}{" "}{end}`)))
		if len(labels) != len(r.facts.Nodes) {
			t.Errorf("the label is on %d of %d nodes", len(labels), len(r.facts.Nodes))
		}

		// 1b. A second label added, then the revert of that apply: the
		// version before it is given again, no machine keeps the label it added,
		// and the first label stays.
		added := e2eLabelIntent(t, cp.Talos, "1") + "  " + e2eRevertLabel + ": \"1\"\n"
		if cp.Talos[:5] == "v1.13" {
			added = e2eLabelIntent(t, cp.Talos, "1") + "    " + e2eRevertLabel + ": \"1\"\n"
		}
		addedVersion := setIntent(added)
		ar = request("a second node label", addedVersion)
		if ar.State != client.ApplyDone {
			t.Errorf("a second node label: %s", ar.State)
		}
		revertLabels := func() []string {
			return strings.Fields(string(mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/apply-e2e-revert}{" "}{end}`)))
		}
		if got := revertLabels(); len(got) != len(r.facts.Nodes) {
			t.Errorf("the second label is on %d of %d nodes", len(got), len(r.facts.Nodes))
		}
		revert := func(dryRun bool) client.IntentRevert {
			t.Helper()
			var cur client.ClusterIntent
			if code := hub.call(http.MethodGet, base+"/intent", nil, nil, &cur); code != http.StatusOK {
				t.Fatalf("reading the intent: %d", code)
			}
			var out client.IntentRevert
			if code := hub.callWith(http.MethodPost, base+"/intent/reverts", client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &dryRun}, &out, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
				t.Fatalf("the revert (dry run %v): %d\n%s", dryRun, code, hub.logTail())
			}
			return out
		}
		dry := revert(true)
		var removes []string
		for _, p := range dry.Paths {
			if p.Action == client.IntentRevertUnset {
				removes = append(removes, p.Path)
			} else {
				t.Errorf("the revert's dry run: %s %s, want only the added label given up", p.Path, p.Action)
			}
		}
		if len(removes) != 1 || !strings.Contains(removes[0], e2eRevertLabel) {
			t.Errorf("the revert gives up %v, want the added label", removes)
		}
		if r.plantNoop {
			ar = request("the revert of the second label (planted: the added version again)", addedVersion)
		} else {
			made := revert(false)
			if made.Intent == nil || made.Intent.Patches == nil || strings.Contains(*made.Intent.Patches, e2eRevertLabel) {
				t.Fatalf("the revert's version: %+v", made.Intent)
			}
			waitReports(t, hub, base, made.Intent.Version, len(r.facts.Nodes))
			ar = request("the revert of the second label", made.Intent.Version)
		}
		if ar.State != client.ApplyDone {
			t.Errorf("the revert of the second label: %s", ar.State)
		}
		// Never "done" with no change: every machine built the removal (one
		// path at least) and confirmed it.
		unchanged := 0
		for _, m := range ar.Machines {
			built := 0
			for _, st := range e2eStepsOf(m) {
				if st.Step == client.ApplyStepBuilt && st.Paths != nil {
					built += len(*st.Paths)
				}
			}
			if built == 0 || m.State != client.MachineApplyConfirmed {
				unchanged++
				t.Errorf("the revert of the second label ended %s on %s with %d paths built: a revert that changed nothing", m.State, m.Machine, built)
			}
		}
		if got := revertLabels(); len(got) != 0 {
			unchanged++
			t.Errorf("the reverted label is still on %d nodes: %v", len(got), got)
		}
		if r.plantNoop && unchanged > 0 && r.caught != nil && r.caught[e2ePlantNoop] == "" {
			r.caught[e2ePlantNoop] = "the revert's change checks"
		}
		if got := strings.Fields(string(mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/apply-e2e}{" "}{end}`))); len(got) != len(r.facts.Nodes) {
			t.Errorf("after the revert the first label is on %d of %d nodes", len(got), len(r.facts.Nodes))
		}
		cfgs, err := machineConfigs(ctx, a, r.facts)
		if err != nil {
			t.Fatal(err)
		}
		for addr, raw := range cfgs {
			if bytes.Contains(raw, []byte(e2eRevertLabel)) {
				t.Errorf("%s still holds the reverted label in its configuration", addr)
			}
		}

		// 1c. On Talos 1.14, the text's own removal of the control plane's
		// taint, as for a single control plane that takes workloads: the
		// request ends done, Talos takes the taint off the Node and the key is
		// gone from the configuration. Then the taint is set again, on the
		// control plane alone, so that detach finds the configuration attach
		// found.
		if strings.HasPrefix(cp.Talos, "v1.14.") {
			if cpID == "" {
				t.Fatalf("the control plane %s is not among the cluster's machines", cp.Address)
			}
			tainted := func() int {
				out := mustKubectl(t, a, nil, "get", "nodes", "-l", "node-role.kubernetes.io/control-plane", "-o", `jsonpath={range .items[*]}{range .spec.taints[*]}{.key}{"="}{.effect}{" "}{end}{end}`)
				return strings.Count(string(out), "node-role.kubernetes.io/control-plane=NoSchedule")
			}
			waitTainted := func(what string, want func(int) bool) {
				t.Helper()
				for end := time.Now().Add(2 * time.Minute); ; time.Sleep(3 * time.Second) {
					if want(tainted()) {
						return
					}
					if time.Now().After(end) {
						t.Errorf("%s: the control planes' taint is on %d nodes after two minutes", what, tainted())
						return
					}
				}
			}
			if tainted() == 0 {
				t.Fatal("the control plane holds no taint before its removal")
			}
			const taintKey = "\n  node-role.kubernetes.io/control-plane:"
			ar = request("the control plane's taint removed", setIntent(e2eLabelIntent(t, cp.Talos, "1")+"taints:"+taintKey+"\n    $patch: delete\n"))
			if ar.State != client.ApplyDone {
				t.Errorf("the control plane's taint removed: %s", ar.State)
			}
			waitTainted("the control plane's taint removed", func(n int) bool { return n == 0 })
			cfgs, err := machineConfigs(ctx, a, r.facts)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(cfgs[cp.Address], []byte("control-plane: NoSchedule")) {
				t.Error("the control plane's configuration still holds the taint")
			}
			ar = request("the control plane's taint set again", setIntent(e2eLabelIntent(t, cp.Talos, "1")+"taints:"+taintKey+" NoSchedule\n"), cpID)
			if ar.State != client.ApplyDone {
				t.Errorf("the control plane's taint set again: %s", ar.State)
			}
			waitTainted("the control plane's taint set again", func(n int) bool { return n > 0 })
		}

		// 1c. A flag of the API server on the only control plane: the API
		// server restarts under the try, the agent cannot renew its Lease and
		// its term ends with the machine under the try. The next session takes
		// the request over and keeps the change; nothing is canceled.
		if cps := slices.DeleteFunc(slices.Clone(r.facts.Nodes), func(n Node) bool { return !n.ControlPlane }); len(cps) == 1 {
			// The control plane alone: on 1.14 a worker refuses a KubeAPIServerConfig.
			ar = request("an API server flag on the only control plane", setIntent(e2eAPIServerIntent(t, cp.Talos)), cpID)
			if ar.State != client.ApplyDone {
				t.Errorf("an API server flag on the only control plane: the request ended %s; want done.\nThe agent's log:\n%s", ar.State, r.agentLog())
			}
			if m := machineOf(ar, cp.Address); m == nil || m.State != client.MachineApplyConfirmed {
				t.Errorf("an API server flag on the only control plane: the control plane did not end confirmed: %+v", m)
			} else {
				lastStep("an API server flag on the only control plane", m, client.ApplyStepKept, client.ApplyStepDone, false)
			}
			if log := r.agentLog(); strings.Contains(log, "left to the next session, which takes it over") {
				t.Logf("an API server flag on the only control plane: the run was taken over, as planned")
			} else {
				t.Logf("an API server flag on the only control plane: the agent kept its Lease through the restart; the takeover was not exercised")
			}
			now, err := machineConfigs(ctx, a, r.facts)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(now[cp.Address], []byte("audit-log-maxage")) {
				t.Error("an API server flag on the only control plane: the control plane does not keep the flag")
			}
		}

		// 1d. A flag the API server cannot start with, on the only control
		// plane: the API server stays down under the try, so no term can hold
		// the Lease until Talos takes the try back. The request ends failed (a
		// takeover runs a machine whose try went back once more), and what Talos
		// renders for the API server goes back with the configuration: no
		// static pod keeps the flag (the hand test saw one keep it for minutes).
		if cps := slices.DeleteFunc(slices.Clone(r.facts.Nodes), func(n Node) bool { return !n.ControlPlane }); len(cps) == 1 {
			const what = "a flag the API server refuses on the only control plane"
			ar = request(what, setIntent(e2eAPIServerIntentOf(t, cp.Talos, "notanumber")), cpID)
			if ar.State != client.ApplyFailed {
				t.Errorf("%s: the request ended %s; want failed.\nThe agent's log:\n%s", what, ar.State, r.agentLog())
			}
			// The takeover's second try finds the machine either back and
			// healthy (then Talos takes that try back too: rolledBack) or not
			// ready yet after the first (then it refuses before sending:
			// refused notHealthyBefore). Either way the configuration is the
			// machine's own; the static pod below is what this step checks.
			if m := machineOf(ar, cp.Address); m == nil {
				t.Errorf("%s: no control plane in the request", what)
			} else if m.State != client.MachineApplyRolledBack &&
				(m.State != client.MachineApplyRefused || m.Reason == nil || *m.Reason != client.MachineApplyReasonNotHealthyBefore) {
				t.Errorf("%s: the control plane ended %s; want rolledBack, or refused notHealthyBefore: %+v", what, m.State, m)
			}
			var pods []byte
			for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(10 * time.Second) {
				out, err := a.talosctl(ctx, []string{cp.Address}, "get", "staticpods", "-o", "json")
				if err == nil && !bytes.Contains(out, []byte("audit-log-maxage=notanumber")) && bytes.Contains(out, []byte("audit-log-maxage=7")) {
					t.Logf("%s: the static pod of the API server is back to what the machine holds", what)
					break
				}
				pods = out
				if time.Now().After(deadline) {
					t.Errorf("%s: 3 minutes after the request ended the static pods are not what the machine holds (%v):\n%s", what, err, pods)
					break
				}
			}
			now, err := machineConfigs(ctx, a, r.facts)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(now[cp.Address], []byte("notanumber")) {
				t.Errorf("%s: the control plane keeps the flag", what)
			}
			// The next step's gates read Talos's own word on the machine: wait
			// for it too, not only for the API server.
			for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(10 * time.Second) {
				_, err := a.kubectl(ctx, nil, "get", "--raw", "/readyz")
				var status struct {
					Spec struct {
						Stage  string `json:"stage"`
						Status struct {
							Ready bool `json:"ready"`
						} `json:"status"`
					} `json:"spec"`
				}
				if err == nil {
					var out []byte
					if out, err = a.talosctl(ctx, []string{cp.Address}, "get", "machinestatus", "-o", "json"); err == nil {
						err = json.Unmarshal(out, &status)
					}
				}
				if err == nil && status.Spec.Status.Ready {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: the control plane is not ready 5 minutes after the request ended (Talos: stage %q, ready %t): %v", what, status.Spec.Stage, status.Spec.Status.Ready, err)
				}
			}
		}

		// 2. The worker cut off. The agent's pod that holds the Lease runs off
		// that worker: on it, the cut would take its link and its Lease, and
		// the request would fail across a hand-over instead.
		// Skipped where the caller says that no machine has a link of its own
		// to cut (MINOSD_E2E_NO_LINK: Talos in Docker does not set its
		// container's network up), and only there: a machine that has one
		// makes the run fail.
		if os.Getenv("MINOSD_E2E_NO_LINK") != "" {
			if _, err := physicalAddress(ctx, a, worker.Address); !errors.Is(err, errNoPhysicalLink) {
				t.Fatalf("MINOSD_E2E_NO_LINK is set, and %s is not a machine without a physical link: %v", worker.Name, err)
			}
			t.Log("NOT TESTED: a worker cut off its network by a request; the machines have no link that Talos sets up")
		} else {
			holderOn("the worker cut off", worker.Address)
			mac, err := physicalAddress(ctx, a, worker.Address)
			if err != nil {
				t.Fatal(err)
			}
			ar = request("the worker cut off", setIntent(e2eCutIntent(netip.MustParseAddr(worker.Address), mac)))
			if ar.State != client.ApplyFailed || ar.Reason == nil || *ar.Reason != client.ApplyReasonMachineNotConfirmed {
				t.Errorf("the worker cut off: the request ended %s; want failed machineNotConfirmed", ar.State)
			}
			if m := machineOf(ar, cp.Address); m == nil || m.State != client.MachineApplyConfirmed {
				t.Errorf("the worker cut off: the control plane did not end confirmed: %+v", m)
			}
			if m := machineOf(ar, worker.Address); m == nil || m.State != client.MachineApplyRolledBack {
				t.Errorf("the worker cut off: the worker did not end rolledBack: %+v", m)
			} else {
				lastStep("the worker cut off", m, client.ApplyStepRolledBack, client.ApplyStepDone, true)
			}
			// The cut's own value, the worker's hardware address, is nowhere in
			// the request.
			if b, _ := json.Marshal(ar); strings.Contains(strings.ToLower(string(b)), strings.ToLower(mac)) {
				t.Error("the worker cut off: the request carries a value of the intent")
			}
			now, err := machineConfigs(ctx, a, r.facts)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(now[worker.Address], []byte(mac)) {
				t.Error("the worker still holds the cut after its window")
			}
			if !bytes.Contains(now[cp.Address], []byte(mac)) {
				t.Error("the control plane does not hold the confirmed change")
			}
		}

		// 3. A label written into the text and taken out, and one put on a
		// machine by hand and overwritten (standwhole_test.go).
		e2eWhole(t, e2eWholeRun{hub: hub, a: a, facts: r.facts, base: base, talos: cp.Talos, request: request,
			cluster: r.clusterID, plantHand: r.plantHand, caught: r.caught})
	}

	// Back to the observe mode in one command, as the owner without
	// minosctl: manage-off.yaml empties the six objects and applies the
	// observe Deployment. Then every machine's configuration back.
	backAt := time.Now()
	if _, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "--force-conflicts", "-f", filepath.Join(r.out, FileManageOff)); err != nil {
		t.Fatalf("applying %s: %v", FileManageOff, err)
	}
	// The cluster itself answers: the agent's account holds no right of
	// the manage mode, of no namespace, in kube-system or in its own.
	if err := a.refuseDrainRights(ctx, "after "+FileManageOff); err != nil {
		t.Errorf("after %s: %v", FileManageOff, err)
	}
	for _, q := range []struct{ ns, verb, group, resource string }{
		{Namespace, "create", "", "events"},
		{OutsideNamespace, "get", "", "secrets"},
		{"", "list", "", "persistentvolumes"},
	} {
		if may, err := a.agentMayIn(ctx, q.ns, q.verb, q.group, q.resource, ""); err != nil || may {
			t.Errorf("after %s the agent's account may %s %s in %q: %v %v", FileManageOff, q.verb, q.resource, q.ns, may, err)
		}
	}
	if cw, err := a.readClusterWide(ctx); err != nil || len(cw) != len(ClusterWide) {
		t.Errorf("after %s, of no namespace and in %s: %d objects, %v; want the %d, emptied", FileManageOff, OutsideNamespace, len(cw), err, len(ClusterWide))
	} else {
		for _, e := range cw {
			if !e.takenBack() {
				t.Errorf("after %s, %s still grants: %s", FileManageOff, e.ref(), e.Body)
			}
		}
	}
	// And the agent runs the observe Deployment again: its image, no
	// --mode=manage, no toleration of a cordon.
	out, err := a.kubectl(ctx, nil, "--namespace", Namespace, "get", "deployment", AgentName, "-o", "json")
	if err != nil {
		t.Fatalf("reading the agent's Deployment after %s: %v", FileManageOff, err)
	}
	var dep struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string   `json:"image"`
						Args  []string `json:"args"`
					} `json:"containers"`
					Tolerations []struct {
						Key string `json:"key"`
					} `json:"tolerations"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &dep); err != nil || len(dep.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("the agent's Deployment after %s: %v", FileManageOff, err)
	}
	ctr := dep.Spec.Template.Spec.Containers[0]
	if ctr.Image == r.manageImage || slices.Contains(ctr.Args, "--mode=manage") {
		t.Errorf("after %s the agent's Deployment runs %s %v: want the observe image and mode", FileManageOff, ctr.Image, ctr.Args)
	}
	for _, tol := range dep.Spec.Template.Spec.Tolerations {
		if tol.Key == "node.kubernetes.io/unschedulable" {
			t.Errorf("after %s the agent's Deployment still tolerates a cordon", FileManageOff)
		}
	}
	t.Logf("%s took the manage mode's rights back in one apply and runs %s", FileManageOff, ctr.Image)
	// The emptied objects go as manage off deletes them.
	if err := observeAgain(); err != nil {
		t.Fatalf("back to the observe mode: %v", err)
	}
	// The manage pod that holds the Lease reads its Deployment every 30
	// seconds and gives the Lease up once it no longer runs the manage
	// mode; a rollout that ends it first leaves nothing to see. Said, not
	// asserted: which comes first is the rollout's timing.
	for until := backAt.Add(90 * time.Second); time.Now().Before(until); time.Sleep(2 * time.Second) {
		if strings.Contains(r.agentLog(), "its Deployment no longer runs the manage mode") {
			t.Logf("the manage pod gave the Lease up %s after agent.yaml was applied", time.Since(backAt).Round(time.Second))
			break
		}
	}
	if cw, err := a.readClusterWide(ctx); err != nil || len(cw) != 0 {
		t.Errorf("back in the observe mode, of no namespace: %d objects, %v", len(cw), err)
	}
	waitMode(client.Observe)
	restore()
	restored = true
	if err := health(a, r.facts, false); err != nil {
		t.Errorf("talosctl health after the apply phase: %v", err)
	}
	back, err := machineConfigs(ctx, a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	for addr, raw := range originals {
		was, err1 := parseConfig(string(raw))
		is, err2 := parseConfig(string(back[addr]))
		if err1 != nil || err2 != nil || !reflect.DeepEqual(was, is) {
			t.Errorf("the configuration of %s is not what it was before the apply phase", addr)
		}
	}
	// Report again: requests are refused for the setting.
	c = readCluster()
	if code := hub.callWith(http.MethodPut, base, client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels},
		&replaced, "If-Match", `"`+c.Etag+`"`); code != http.StatusOK || replaced.Apply == nil || *replaced.Apply != client.Report {
		t.Errorf("setting apply back to report: %d", code)
	}
	t.Logf("the apply phase: the agent is back in the observe mode, %d machines hold their configuration from before", len(originals))
}

func ptrTo[T any](v T) *T { return &v }

// underTry says that the machine's log ends with a try Talos took, with
// nothing kept or taken back yet.
func underTry(m client.MachineApplyProgress) bool {
	steps := e2eStepsOf(m)
	if m.State != client.MachineApplyApplying || len(steps) == 0 {
		return false
	}
	last := steps[len(steps)-1]
	return last.Step == client.ApplyStepSentTry && last.Outcome == client.ApplyStepDone
}

// e2eStepsOf is a machine's log; none from an agent without one.
func e2eStepsOf(m client.MachineApplyProgress) []client.MachineApplyStep {
	if m.Steps == nil {
		return nil
	}
	return *m.Steps
}

// e2eSteps is a machine's log in one line: "step outcome [gate@machine]".
func e2eSteps(m client.MachineApplyProgress) string {
	var out []string
	for _, s := range e2eStepsOf(m) {
		l := string(s.Step) + " " + string(s.Outcome)
		if s.Reason != nil {
			l += " " + string(*s.Reason)
		}
		if s.Gate != nil {
			l += " " + string(*s.Gate)
			if s.GateMachine != nil {
				l += "@" + *s.GateMachine
			}
		}
		if s.Paths != nil {
			l += fmt.Sprintf(" %d paths", len(*s.Paths))
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

// callWith is the hub's call with headers (name, value, ...), whose answer
// is read into out whatever its status.
func (h *e2eHub) callWith(method, path string, body, out any, header ...string) int {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.api+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		h.t.Fatalf("%s %s: the answer cannot be read", method, path)
	}
	freshTarget(out)
	if out != nil && json.Unmarshal(raw, out) != nil {
		h.t.Fatalf("%s %s: the answer (%d) is not JSON", method, path, resp.StatusCode)
	}
	return resp.StatusCode
}
