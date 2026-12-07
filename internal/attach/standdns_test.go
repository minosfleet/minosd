//go:build stand

package attach

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The cluster's DNS down (make stand-e2e-dns): after the first view, the
// agent must keep reaching Talos while no CoreDNS pod runs. The agent's
// Talos clients dial talos.default and, beside it, the API servers'
// addresses it learned from Talos; with CoreDNS gone only the learned
// addresses work.
//
//  1. Before: the agent's log says it read the API servers' addresses (one
//     or more), and a lookup of talos.default from a short-lived pod in
//     the namespace default works.
//  2. CoreDNS is scaled to no pod, and the same lookup now fails.
//  3. For e2eDNSDown, every e2eDNSEvery: the API answers the cluster with
//     200, state connected, the same machines and Talos versions as before,
//     and its observedAt moves forward at least e2eDNSAdvances times.
//  4. CoreDNS is scaled back and Ready, and the lookup works again. The
//     scale back is also in the run's cleanup, before its detach: a failure
//     never leaves the cluster's DNS down.
//
// The detach compare then allows what CoreDNS going and coming changes
// (dnsChurn), said in the log, not failed.

const (
	e2eDNSTime     = 15 * time.Minute
	e2eDNSDown     = 4 * time.Minute
	e2eDNSEvery    = 10 * time.Second
	e2eDNSAdvances = 3
	// The lookup's image: busybox 1.37.0, by the digest of its index.
	e2eDNSImage = "docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	e2eDNSName  = "talos.default.svc.cluster.local"
	// The words of the agent's log line, and its key.
	e2eDNSLearned = "the API servers' addresses were read from Talos"
	e2eDNSKey     = "addresses"
)

type e2eDNSRun struct {
	a         *Access
	facts     *Facts
	hub       *e2eHub
	clusterID string
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
	show      func(what, text string) string
}

func e2eDNS(t *testing.T, r *e2eDNSRun) {
	ctx := context.Background()
	a := r.a
	t.Log("the cluster's DNS down: the agent must reach Talos through the addresses it learned")

	// 1. The agent learned addresses.
	var learned []int
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(5 * time.Second) {
		out, err := a.kubectl(ctx, nil, "logs", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName, "--all-containers", "--tail=-1", "--prefix")
		if err != nil {
			t.Fatalf("DNS: the agent's log cannot be read: %v", err)
		}
		_ = r.show("the agent's log", string(out))
		learned = learnedAddresses(string(out))
		if slices.ContainsFunc(learned, func(n int) bool { return n >= 1 }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("DNS: the agent's log has no line %q with %s >= 1 after 3 minutes (lines: %v).\nThe agent's log:\n%s", e2eDNSLearned, e2eDNSKey, learned, r.agentLog())
		}
	}
	t.Logf("DNS: the agent's log says it read the API servers' addresses: %s = %v", e2eDNSKey, learned)

	// The lookup pod pulls an image; it is removed from the machines that
	// did not hold it before.
	held := map[string][]string{}
	for _, n := range r.facts.Nodes {
		held[n.Address] = busyboxImages(a, n.Address)
	}
	r.cleanup.add(func() {
		for _, n := range r.facts.Nodes {
			for _, ref := range busyboxImages(a, n.Address) {
				if contains(held[n.Address], ref) {
					continue
				}
				if _, err := a.talosctl(ctx, []string{n.Address}, "image", "remove", ref); err != nil {
					t.Errorf("DNS: the image %s of the lookup stays on %s: %v", ref, n.Address, err)
				}
			}
		}
	})

	if ok, out := e2eLookup(t, a); !ok {
		t.Fatalf("DNS: before CoreDNS is scaled down, a lookup of %s fails:\n%s", e2eDNSName, out)
	}
	t.Logf("DNS: a lookup of %s works from a pod in default", e2eDNSName)

	// 2. CoreDNS goes.
	replicas := strings.TrimSpace(string(mustKubectl(t, a, nil, "--namespace", "kube-system", "get", "deployment", "coredns", "-o", "jsonpath={.spec.replicas}")))
	if n, err := strconv.Atoi(replicas); err != nil || n < 1 {
		t.Fatalf("DNS: the coredns Deployment asks for %q replicas", replicas)
	}
	restored := false
	restore := func() error {
		if restored {
			return nil
		}
		if _, err := a.kubectl(ctx, nil, "--namespace", "kube-system", "scale", "deployment", "coredns", "--replicas="+replicas); err != nil {
			return fmt.Errorf("scaling coredns back to %s: %w", replicas, err)
		}
		if _, err := a.kubectl(ctx, nil, "--namespace", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=300s"); err != nil {
			return fmt.Errorf("coredns is not Ready again: %w", err)
		}
		restored = true
		return nil
	}
	r.cleanup.add(func() {
		if restored {
			return
		}
		t.Log("cleaning up: scaling coredns back")
		if err := restore(); err != nil {
			t.Errorf("THE CLUSTER'S DNS MAY STILL BE DOWN: %v", err)
		}
	})
	var before client.Cluster
	if code := r.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+r.clusterID, nil, nil, &before); code != http.StatusOK || before.Observed == nil {
		t.Fatalf("DNS: reading the cluster before CoreDNS goes: %d", code)
	}
	scaled := time.Now()
	mustKubectl(t, a, nil, "--namespace", "kube-system", "scale", "deployment", "coredns", "--replicas=0")
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		out := mustKubectl(t, a, nil, "--namespace", "kube-system", "get", "pods", "--selector", "k8s-app=kube-dns", "-o", "name")
		if len(strings.TrimSpace(string(out))) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("DNS: CoreDNS pods remain 3 minutes after the scale to 0:\n%s", out)
		}
	}
	gone := time.Now()
	t.Logf("DNS: coredns scaled from %s to 0; no CoreDNS pod remains %s after", replicas, gone.Sub(scaled).Round(time.Second))
	if ok, out := e2eLookup(t, a); ok {
		t.Fatalf("DNS: with no CoreDNS pod a lookup of %s still works: the phase would prove nothing:\n%s", e2eDNSName, out)
	}
	t.Logf("DNS: a lookup of %s now fails", e2eDNSName)

	// 3. The hub keeps hearing the agent.
	last := before.Observed.ObservedAt
	advances, reads := 0, 0
	var times []string
	for end := time.Now().Add(e2eDNSDown); time.Now().Before(end); time.Sleep(e2eDNSEvery) {
		var c client.Cluster
		code := r.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+r.clusterID, nil, nil, &c)
		reads++
		at := time.Since(gone).Round(time.Second)
		switch {
		case code != http.StatusOK:
			t.Errorf("DNS: %s after CoreDNS went the API answers %d for the cluster", at, code)
			continue
		case c.Attachment.State != client.AttachmentStateConnected:
			t.Errorf("DNS: %s after CoreDNS went the cluster is %q, not connected", at, c.Attachment.State)
		case c.Observed == nil:
			t.Errorf("DNS: %s after CoreDNS went the cluster has no observed view", at)
			continue
		}
		if c.Observed == nil {
			continue
		}
		o, b := c.Observed, before.Observed
		if o.Machines.Total != b.Machines.Total || o.Machines.ControlPlane != b.Machines.ControlPlane || o.Machines.Worker != b.Machines.Worker || !slices.Equal(o.TalosVersions, b.TalosVersions) {
			t.Errorf("DNS: %s after CoreDNS went the view is machines %+v, Talos %v; before it was machines %+v, Talos %v", at, o.Machines, o.TalosVersions, b.Machines, b.TalosVersions)
		}
		if o.ObservedAt.After(last) {
			advances++
			last = o.ObservedAt
			times = append(times, fmt.Sprintf("%s (health %s, ready %d/%d)", o.ObservedAt.Sub(gone).Round(time.Second), o.Health, o.Machines.Ready, o.Machines.Total))
		}
	}
	t.Logf("DNS: %d reads in %s with no CoreDNS pod; observedAt moved %d times, at %v after CoreDNS went", reads, e2eDNSDown, advances, times)
	if advances < e2eDNSAdvances {
		t.Errorf("DNS: observedAt moved %d times in %s with no CoreDNS pod, want at least %d: the agent did not reach Talos without the cluster's DNS.\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
			advances, e2eDNSDown, e2eDNSAdvances, r.pods(), r.agentLog(), r.hub.logTail())
	}

	// 4. CoreDNS comes back.
	if err := restore(); err != nil {
		t.Fatalf("DNS: %v", err)
	}
	t.Logf("DNS: coredns is back to %s replicas and Ready, %s after it went", replicas, time.Since(gone).Round(time.Second))
	for try := 1; ; try++ {
		ok, out := e2eLookup(t, a)
		if ok {
			break
		}
		if try == 5 {
			t.Errorf("DNS: with CoreDNS back a lookup of %s still fails:\n%s", e2eDNSName, out)
			break
		}
		time.Sleep(5 * time.Second)
	}
}

// learnedAddresses returns the addresses of every line of the agent's log
// that says it read the API servers' addresses. Lines may carry kubectl's
// pod prefix.
func learnedAddresses(log string) []int {
	var out []int
	sc := bufio.NewScanner(strings.NewReader(log))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		i := strings.IndexByte(line, '{')
		if i < 0 || !strings.Contains(line, e2eDNSLearned) {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line[i:]), &rec) != nil {
			continue
		}
		if msg, _ := rec["msg"].(string); !strings.Contains(msg, e2eDNSLearned) {
			continue
		}
		if n, ok := rec[e2eDNSKey].(float64); ok {
			out = append(out, int(n))
		}
	}
	return out
}

// e2eLookup looks talos.default up from a short-lived pod in the namespace
// default that the "restricted" standard lets in, and deletes the pod.
func e2eLookup(t *testing.T, a *Access) (ok bool, out string) {
	t.Helper()
	ctx := context.Background()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "minosd-e2e-dns-" + hex.EncodeToString(b)
	pod := `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"` + name + `","namespace":"default"},"spec":{"restartPolicy":"Never","automountServiceAccountToken":false,` +
		`"securityContext":{"runAsNonRoot":true,"runAsUser":65532,"runAsGroup":65532,"seccompProfile":{"type":"RuntimeDefault"}},` +
		`"containers":[{"name":"lookup","image":"` + e2eDNSImage + `","command":["nslookup","-type=a","-timeout=3","-retry=1","` + e2eDNSName + `"],` +
		`"securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}}}]}}`
	defer func() {
		if _, err := a.kubectl(ctx, nil, "delete", "pod", name, "--namespace", "default", "--ignore-not-found", "--wait=true", "--timeout=120s"); err != nil {
			t.Errorf("DNS: THE LOOKUP POD %s MAY STAY in default: %v", name, err)
		}
	}()
	mustKubectl(t, a, []byte(pod), "create", "-f", "-")
	phase := ""
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		phase = strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "pod", name, "--namespace", "default", "-o", "jsonpath={.status.phase}")))
		if phase == "Succeeded" || phase == "Failed" {
			break
		}
		if time.Now().After(deadline) {
			desc, _ := a.kubectl(ctx, nil, "describe", "pod", name, "--namespace", "default")
			t.Fatalf("DNS: the lookup pod %s is %q after 3 minutes:\n%s", name, phase, desc)
		}
	}
	logs, _ := a.kubectl(ctx, nil, "logs", name, "--namespace", "default")
	return phase == "Succeeded", phase + ": " + strings.TrimSpace(string(logs))
}

// busyboxImages returns the references of the lookup's image that a
// machine holds.
func busyboxImages(a *Access, node string) []string {
	out, err := a.talosctl(context.Background(), []string{node}, "image", "list")
	if err != nil {
		return nil
	}
	var refs []string
	for _, l := range outLines(out) {
		for _, f := range strings.Fields(l) {
			if strings.Contains(f, "library/busybox") && !contains(refs, f) {
				refs = append(refs, f)
			}
		}
	}
	return refs
}
