//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// Changes made by hand, with talosctl, on a machine minosd manages. Two
// things must hold, whichever way the setting reached the machine:
//
//   - a value changed by hand is named in the machine's comparison as
//     changed on the machine, and a request that would put the intent's
//     value over it is refused until it acknowledges overwritesChange;
//   - a value changed by hand while its machine waits its turn in a
//     request that already runs is left as the person set it: the machine
//     ends refused, the machines before it confirmed.
//
// And a machine that is not ready for a moment before its turn is waited
// for, not taken as a reason to stop the rollout half-way.

// e2eHandTime is what the changes by hand add to the settings form's walk:
// each is compared, refused, asked again and applied.
const e2eHandTime = 50 * time.Minute

const (
	// e2eHandRunning is the sysctl of the change made during a request.
	e2eHandRunning = "net.core.somaxconn"
)

// e2eHandWay is one way a setting reaches a machine: by the text
// (target nil) or by a layer that selects it. Each has a sysctl of its
// own, so that one apply puts them all and each is changed alone.
type e2eHandWay struct {
	name   string
	sysctl string
	target func(*client.IntentLayerTarget) error
}

// e2eHandWays are the ways a layer may select the machine.
func e2eHandWays(id, address, hostname string) []e2eHandWay {
	match := func(m client.IntentLayerMatch) func(*client.IntentLayerTarget) error {
		return func(t *client.IntentLayerTarget) error {
			return t.FromIntentLayerMatchTarget(client.IntentLayerMatchTarget{Kind: client.IntentLayerTargetMatch, Match: m})
		}
	}
	return []e2eHandWay{
		{name: "the text", sysctl: "net.ipv4.tcp_keepalive_probes"},
		{name: "a role layer", sysctl: "net.ipv4.tcp_syn_retries", target: func(t *client.IntentLayerTarget) error {
			return t.FromIntentLayerRoleTarget(client.IntentLayerRoleTarget{Kind: client.IntentLayerTargetRole, Role: client.Worker})
		}},
		{name: "a machine layer", sysctl: "net.ipv4.tcp_retries2", target: func(t *client.IntentLayerTarget) error {
			return t.FromIntentLayerMachineTarget(client.IntentLayerMachineTarget{Kind: client.IntentLayerTargetMachine, MachineId: id})
		}},
		{name: "an address layer", sysctl: "net.ipv4.tcp_synack_retries", target: match(client.IntentLayerMatch{Address: &address})},
		{name: "a host name layer", sysctl: "net.ipv4.tcp_orphan_retries", target: match(client.IntentLayerMatch{Hostname: &hostname})},
	}
}

// e2eHandRun is what the steps need of the walk.
type e2eHandRun struct {
	e2eSettingsRun
	what    string // the form, for the messages
	id      string // the worker's id in the hub
	worker  Node
	text    string // the intent's text now
	version func() int64
	replace func(what, text string) int64
	held    func() map[string]settingsHeld
	// What the settings give, and what a person sets over it: another pair
	// in each run, since patches leave a machine what it held before.
	given, set string
}

// e2eHandPatch changes a sysctl of a machine with talosctl.
func e2eHandPatch(t *testing.T, a *Access, address, sysctl, value string) {
	t.Helper()
	file := t.TempDir() + "/hand.yaml"
	if err := os.WriteFile(file, []byte("machine:\n  sysctls:\n    "+sysctl+": \""+value+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustTalosctl(t, a, []string{address}, "patch", "machineconfig", "--patch", "@"+file, "--mode=no-reboot")
}

// path waits until the worker's comparison of the version names the
// sysctl as the condition asks; nil is a sysctl it does not name, as one
// that matches.
func (r *e2eHandRun) path(t *testing.T, what, sysctl string, version int64, is func(*client.IntentPathResult) bool) {
	t.Helper()
	want, last := `machine.sysctls."`+sysctl+`"`, "not named"
	for deadline := time.Now().Add(6 * time.Minute); ; time.Sleep(5 * time.Second) {
		var page client.IntentReportPage
		if code := r.hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("%s: %s: reading the reports: %d", r.what, what, code)
		}
		for _, rep := range page.Items {
			if rep.MachineId != r.id || rep.Comparison != client.Current || rep.IntentVersion == nil || *rep.IntentVersion != version {
				continue
			}
			var named *client.IntentPathResult
			last = "not named"
			for i := range rep.Paths {
				if p := &rep.Paths[i]; p.Path == want {
					named, last = p, string(p.State)
					if p.ChangedOnMachine != nil && *p.ChangedOnMachine {
						last += ", changed on the machine"
					}
				}
			}
			if is(named) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s: 6 minutes on, the worker's comparison of version %d has %s: %s", r.what, what, version, want, last)
		}
	}
}

// matches is a path the comparison finds as the intent has it: in the
// settings form the agent names only what does not match.
func matches(p *client.IntentPathResult) bool { return p == nil || p.State == client.IntentMatches }

// change adds the text's sysctl to the text and saves a layer for each
// other way, applies them to the worker, then changes each by hand in
// turn: the comparison names it changed on the machine, a request without
// the word is refused with overwritesChange, and the machine keeps the
// person's value until a request that has the word.
func (r *e2eHandRun) change(t *testing.T, ways []e2eHandWay) {
	t.Helper()
	text, err := settingsEdit(r.text, func(m *yaml.Node) {
		for _, w := range ways {
			if w.target == nil {
				settingsSet(m, []string{"machine", "sysctls", w.sysctl}, r.given, "")
			}
		}
	})
	if err != nil {
		t.Fatalf("%s: %v", r.what, err)
	}
	r.text = text
	r.replace("sysctls to change by hand", text)
	for _, w := range ways {
		if w.target == nil {
			continue
		}
		body := client.IntentLayerWrite{Patches: "machine:\n  sysctls:\n    " + w.sysctl + ": \"" + r.given + "\"\n"}
		if err := w.target(&body.Target); err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		if code := r.hub.call(http.MethodPost, r.base+"/intent/layers", nil, body, &raw); code != http.StatusCreated {
			t.Fatalf("%s: %s: %d %s", r.what, w.name, code, e2eProblem(raw))
		}
	}
	v := r.version()
	for _, w := range ways {
		// A layer that matches by a key reaches the machine once the
		// agent has matched it.
		r.path(t, w.name+" reaches the worker", w.sysctl, v, func(p *client.IntentPathResult) bool { return p != nil })
	}
	r.confirmed(t, "sysctls by every way", r.request(r.what+": sysctls by every way", v, r.id))
	for _, w := range ways {
		if got := r.held()[r.worker.Address].sysctls[w.sysctl]; got != r.given {
			t.Fatalf("%s: %s: the worker holds %s=%q after the apply; want %q", r.what, w.name, w.sysctl, got, r.given)
		}
		r.path(t, w.name+", applied", w.sysctl, v, matches)
	}
	for _, w := range ways {
		e2eHandPatch(t, r.a, r.worker.Address, w.sysctl, r.set)
		r.path(t, w.name+", changed by hand", w.sysctl, v, func(p *client.IntentPathResult) bool {
			return p != nil && p.State == client.IntentDiffers && p.ChangedOnMachine != nil && *p.ChangedOnMachine
		})
		var raw json.RawMessage
		code := r.hub.callWith(http.MethodPost, r.base+"/apply-requests", client.ApplyRequestCreate{IntentVersion: v, MachineIds: &[]string{r.id}}, &raw)
		var refused client.ApplyProblem
		if code == http.StatusConflict {
			if err := json.Unmarshal(raw, &refused); err != nil {
				t.Fatal(err)
			}
		}
		if code != http.StatusConflict || refused.Conflict != client.ApplyConflictWarningsNotAcknowledged || refused.Warnings == nil ||
			!slices.Contains(*refused.Warnings, client.ApplyWarningOverwritesChange) {
			t.Fatalf("%s: %s: a request over the change made by hand: %d %q; want 409 that asks for overwritesChange", r.what, w.name, code, refused.Conflict)
		}
		if got := r.held()[r.worker.Address].sysctls[w.sysctl]; got != r.set {
			t.Errorf("%s: %s: after the refused request the worker holds %s=%q; want the person's %q", r.what, w.name, w.sysctl, got, r.set)
		}
		r.confirmed(t, w.name, r.request(r.what+": "+w.name+": the change overwritten with the word", v, r.id))
		if got := r.held()[r.worker.Address].sysctls[w.sysctl]; got != r.given {
			t.Errorf("%s: %s: the worker holds %s=%q after the acknowledged request; want %q", r.what, w.name, w.sysctl, got, r.given)
		}
		// The next change is judged against a comparison that matches.
		r.path(t, w.name+", put back", w.sysctl, v, matches)
		t.Logf("%s: by %s: a change by hand was named and asked about, and overwritten only with the word", r.what, w.name)
	}
}

// confirmed holds that a request of the worker alone changed it.
func (r *e2eHandRun) confirmed(t *testing.T, what string, ar client.ApplyRequest) {
	t.Helper()
	for _, m := range ar.Machines {
		if m.Machine == r.worker.Address && m.State == client.MachineApplyConfirmed && ar.State == client.ApplyDone {
			return
		}
	}
	t.Fatalf("%s: %s: the request ended %s without the worker confirmed", r.what, what, ar.State)
}

// ask makes a request of every machine, with the warnings it needs, and
// does not wait for it.
func (r *e2eHandRun) ask(t *testing.T, version int64) client.ApplyRequest {
	t.Helper()
	body := client.ApplyRequestCreate{IntentVersion: version}
	var raw json.RawMessage
	code := r.hub.callWith(http.MethodPost, r.base+"/apply-requests", body, &raw)
	if code == http.StatusConflict {
		var refused client.ApplyProblem
		if err := json.Unmarshal(raw, &refused); err != nil {
			t.Fatal(err)
		}
		body.AcknowledgedWarnings = refused.Warnings
		code = r.hub.callWith(http.MethodPost, r.base+"/apply-requests", body, &raw)
	}
	if code != http.StatusCreated {
		t.Fatalf("%s: a request of every machine: %d %s", r.what, code, e2eProblem(raw))
	}
	var ar client.ApplyRequest
	if err := json.Unmarshal(raw, &ar); err != nil {
		t.Fatal(err)
	}
	return ar
}

// during changes the last worker by hand while a request of every machine
// tries the control plane: the worker's turn has not come. The request
// must leave the worker's value alone.
func (r *e2eHandRun) during(t *testing.T) {
	t.Helper()
	text, err := settingsEdit(r.text, func(m *yaml.Node) {
		settingsSet(m, []string{"machine", "sysctls", e2eHandRunning}, "5521", "")
	})
	if err != nil {
		t.Fatalf("%s: %v", r.what, err)
	}
	const byHand = "5661"
	r.text = text
	v := r.replace("a sysctl for every machine", text)
	waitReports(t, r.hub, r.base, v, len(r.facts.Nodes))
	ar := r.ask(t, v)
	id := ar.Id
	read := func() (last *client.MachineApplyProgress, tried bool) {
		t.Helper()
		ar = client.ApplyRequest{}
		if code := r.hub.call(http.MethodGet, r.base+"/apply-requests/"+id, nil, nil, &ar); code != http.StatusOK {
			t.Fatalf("%s: reading the request: %d", r.what, code)
		}
		for i := range ar.Machines {
			m := &ar.Machines[i]
			if m.ControlPlane {
				tried = tried || slices.ContainsFunc(e2eStepsOf(*m), func(s client.MachineApplyStep) bool { return s.Step == client.ApplyStepSentTry })
			} else {
				last = m
			}
		}
		return last, tried
	}
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(time.Second) {
		m, tried := read()
		if tried {
			if m == nil || m.State != client.MachineApplyPending || m.StartedAt != nil {
				t.Fatalf("%s: the last worker is not waiting while the control plane is tried; the step tests nothing", r.what)
			}
			break
		}
		if time.Now().After(deadline) || ar.State == client.ApplyFailed || ar.State == client.ApplyDone {
			t.Fatalf("%s: the control plane was not seen tried; the request is %s", r.what, ar.State)
		}
	}
	waiting, _ := read()
	addr := waiting.Machine
	e2eHandPatch(t, r.a, addr, e2eHandRunning, byHand)
	if m, _ := read(); m.StartedAt != nil {
		t.Fatalf("%s: %s began before the change by hand was in; the step tests nothing", r.what, addr)
	}
	for deadline := time.Now().Add(20 * time.Minute); ar.State != client.ApplyDone && ar.State != client.ApplyFailed && ar.State != client.ApplyCanceled; time.Sleep(5 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: the request is %s after 20 minutes", r.what, ar.State)
		}
		read()
	}
	for a, h := range r.held() {
		want := "5521"
		if a == addr {
			want = byHand
		}
		if h.sysctls[e2eHandRunning] != want {
			t.Errorf("%s: after the request %s holds %s=%q; want %q", r.what, a, e2eHandRunning, h.sysctls[e2eHandRunning], want)
		}
	}
	var ends []string
	for _, m := range ar.Machines {
		ends = append(ends, m.Machine+" "+string(m.State)+" "+settingsReason(m.Reason))
		if m.Machine == addr {
			if m.State != client.MachineApplyRefused || m.Reason == nil || *m.Reason != client.MachineApplyReasonChangedSinceCompared {
				t.Errorf("%s: %s, changed by hand while it waited, ended %s %s; want refused changedSinceCompared", r.what, addr, m.State, settingsReason(m.Reason))
			}
		} else if m.State != client.MachineApplyConfirmed {
			t.Errorf("%s: %s ended %s %s; want confirmed", r.what, m.Machine, m.State, settingsReason(m.Reason))
		}
	}
	t.Logf("%s: %s was changed by hand while it waited in a running request: the request ended %s, %s", r.what, addr, ar.State, strings.Join(ends, "; "))
}

// settles restarts the kubelet of the first worker again and again from
// the control plane's try to 25 s after the control plane is confirmed:
// the looks before the worker's own change find it not ready. The request
// waits for it and ends done.
func (r *e2eHandRun) settles(t *testing.T) {
	t.Helper()
	const value = "5522"
	text, err := settingsEdit(r.text, func(m *yaml.Node) {
		settingsSet(m, []string{"machine", "sysctls", e2eHandRunning}, value, "")
	})
	if err != nil {
		t.Fatalf("%s: %v", r.what, err)
	}
	r.text = text
	v := r.replace("another value for every machine", text)
	waitReports(t, r.hub, r.base, v, len(r.facts.Nodes))
	id := r.ask(t, v).Id
	var (
		ar            client.ApplyRequest
		confirmed     time.Time
		lastRestart   time.Time
		restarts, bad int
		first         string
	)
	for deadline := time.Now().Add(20 * time.Minute); ; time.Sleep(time.Second) {
		ar = client.ApplyRequest{}
		if code := r.hub.call(http.MethodGet, r.base+"/apply-requests/"+id, nil, nil, &ar); code != http.StatusOK {
			t.Fatalf("%s: reading the request: %d", r.what, code)
		}
		if ar.State == client.ApplyDone || ar.State == client.ApplyFailed || ar.State == client.ApplyCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the request is %s after 20 minutes", r.what, ar.State)
		}
		tried := false
		first = ""
		for _, m := range ar.Machines {
			if m.ControlPlane {
				tried = tried || slices.ContainsFunc(e2eStepsOf(m), func(s client.MachineApplyStep) bool { return s.Step == client.ApplyStepSentTry })
				if m.State == client.MachineApplyConfirmed && confirmed.IsZero() {
					confirmed = time.Now()
				}
			} else if first == "" {
				first = m.Machine
			}
		}
		if tried && first != "" && (confirmed.IsZero() || time.Since(confirmed) < 25*time.Second) && time.Since(lastRestart) > 7*time.Second {
			lastRestart = time.Now()
			if _, err := r.a.talosctl(context.Background(), []string{first}, "service", "kubelet", "restart"); err != nil {
				bad++
			} else {
				restarts++
			}
		}
	}
	if restarts == 0 {
		t.Fatalf("%s: the kubelet of %s was never restarted (%d tries failed); the step tests nothing", r.what, first, bad)
	}
	for _, m := range ar.Machines {
		if m.State != client.MachineApplyConfirmed {
			t.Errorf("%s: %s ended %s %s with the first worker not ready for a while: %s", r.what, m.Machine, m.State, settingsReason(m.Reason), e2eSteps(m))
		}
		if m.Machine == first {
			t.Logf("%s: the log of %s, whose kubelet was restarted %d times: %s", r.what, first, restarts, e2eSteps(m))
		}
	}
	if ar.State != client.ApplyDone {
		t.Errorf("%s: the request ended %s; want done once the worker was ready again", r.what, ar.State)
	}
	for a, h := range r.held() {
		if h.sysctls[e2eHandRunning] != value {
			t.Errorf("%s: %s holds %s=%q; want %q", r.what, a, e2eHandRunning, h.sysctls[e2eHandRunning], value)
		}
	}
}
