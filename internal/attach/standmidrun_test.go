//go:build stand

package attach

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The hub and the agent killed in the middle of an apply (make
// stand-midrun), in place of the apply phase's own steps. Twice a request
// of every machine changes a sysctl, which waits out the settling time, and
// while Talos holds the first machine's try
//
//  1. the hub is killed with SIGKILL, as a crash does it, and started again
//     on its store;
//  2. the agent's pod that holds the Lease is deleted without a grace, and
//     the pod that stands by takes the run over.
//
// Either way the request must end done, every machine confirmed and holding
// the new value, also once the longest window of a try is over, so that
// Talos takes nothing back afterwards; the hub's list must hold no request
// still open; and the cluster must be healthy by talosctl's own check.

// e2eMidRunSysctl is the setting the phase changes; no other phase does.
const e2eMidRunSysctl = "net.ipv4.tcp_orphan_retries"

// e2eTryWindow is the longest a try of the agent's lasts before Talos takes
// it back (internal/agent/apply, DefaultRestartWindow).
const e2eTryWindow = 5 * time.Minute

type e2eMidRun struct {
	hub       *e2eHub
	a         *Access
	facts     *Facts
	base      string
	pods      func() string
	agentLog  func() string
	setIntent func(text string) int64
	holderOn  func(what, avoid string)
	// request asks for the version on every machine and waits for its end;
	// during is called once, as soon as a machine is under its try.
	request func(what string, version int64, during func()) client.ApplyRequest
}

func (r *e2eMidRun) run(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, f := range []struct {
		what, value string
		// takeover: the run goes on in another session. The agent's own
		// session outlives the hub's process: it is in the store.
		takeover bool
		fault    func()
	}{
		{"the hub killed during an apply", "5", false, func() {
			if err := r.hub.crash(); err != nil {
				t.Fatalf("killing the hub: %v", err)
			}
			if err := r.hub.launch(); err != nil {
				t.Fatal(err)
			}
			r.hub.waitReady()
			// The end of the request must cross the restart.
			var page client.ApplyRequestPage
			if code := r.hub.call(http.MethodGet, r.base+"/apply-requests", nil, nil, &page); code != http.StatusOK || len(page.Items) == 0 {
				t.Fatalf("the hub started again lists no request: %d", code)
			}
			if s := page.Items[0].State; s != client.ApplyRunning {
				t.Errorf("the request is %s when the hub is back: it did not live through the restart", s)
			}
		}},
		{"the agent's pod killed during an apply", "6", true, func() {
			holder := strings.TrimSpace(string(mustKubectl(t, r.a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
				"-o", "jsonpath={.spec.holderIdentity}")))
			pod, _, ok := strings.Cut(holder, "_")
			if !ok {
				t.Fatalf("the Lease names no pod: %q", holder)
			}
			mustKubectl(t, r.a, nil, "--namespace", Namespace, "delete", "pod", pod, "--grace-period=0", "--force")
			t.Logf("the agent's pod %s is gone", pod)
		}},
	} {
		r.holderOn("before "+f.what, "")
		if held := r.holding(ctx, t, f.value); held != 0 {
			t.Fatalf("%s: %d machines hold the value before the request", f.what, held)
		}
		version := r.setIntent("machine:\n  sysctls:\n    " + e2eMidRunSysctl + ": \"" + f.value + "\"\n")
		var struck time.Time
		ar := r.request(f.what, version, func() {
			struck = time.Now()
			f.fault()
			t.Logf("%s: struck while a try stood; %s until it was over", f.what, time.Since(struck).Round(time.Millisecond))
		})
		if struck.IsZero() {
			t.Errorf("%s: the request ended before a machine was seen under its try: nothing was tested", f.what)
		} else if given := ar.SentAt != nil && ar.SentAt.After(struck); given != f.takeover {
			// The hub says when it gave the request last: to the session
			// that took it over. Without one the run that was struck ended
			// it by itself, and no takeover was seen.
			t.Errorf("%s: the request was last given to an agent at %v, struck at %v; given again: %v, want %v", f.what, ar.SentAt, struck.UTC(), given, f.takeover)
		}
		if ar.State != client.ApplyDone || len(ar.Machines) != len(r.facts.Nodes) {
			t.Errorf("%s: the request ended %s with %d machines; want done with %d.\nThe pods:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
				f.what, ar.State, len(ar.Machines), len(r.facts.Nodes), r.pods(), r.agentLog(), r.hub.logTail())
		}
		for _, m := range ar.Machines {
			if m.State != client.MachineApplyConfirmed {
				t.Errorf("%s: %s ended %s: %s", f.what, m.Machine, m.State, e2eSteps(m))
			}
		}
		if held := r.holding(ctx, t, f.value); held != len(r.facts.Nodes) {
			t.Errorf("%s: %d of %d machines hold the value after the request", f.what, held, len(r.facts.Nodes))
		}
		var page client.ApplyRequestPage
		if code := r.hub.call(http.MethodGet, r.base+"/apply-requests", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("%s: listing the requests: %d", f.what, code)
		}
		if len(page.Items) == 0 || page.Items[0].Id != ar.Id {
			t.Errorf("%s: the list does not begin with the request", f.what)
		}
		for _, it := range page.Items {
			if it.State != client.ApplyDone {
				t.Errorf("%s: the list holds a request %s", f.what, it.State)
			}
		}
		// A try left standing goes back only when its window ends.
		time.Sleep(e2eTryWindow + 15*time.Second)
		if held := r.holding(ctx, t, f.value); held != len(r.facts.Nodes) {
			t.Errorf("%s: %d of %d machines hold the value once every try's window is over", f.what, held, len(r.facts.Nodes))
		}
		if err := health(r.a, r.facts, false); err != nil {
			t.Errorf("%s: talosctl health: %v", f.what, err)
		}
	}
}

// holding counts the machines whose configuration, read from Talos, gives
// the sysctl the value.
func (r *e2eMidRun) holding(ctx context.Context, t *testing.T, value string) int {
	t.Helper()
	cfgs, err := machineConfigs(ctx, r.a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(regexp.QuoteMeta(e2eMidRunSysctl) + `"?: "?` + regexp.QuoteMeta(value) + `"?(\n|$)`)
	n := 0
	for _, raw := range cfgs {
		if line.Match(raw) {
			n++
		}
	}
	return n
}
