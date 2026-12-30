//go:build stand

package attach

// The owner's own upgrade of Talos to a line this minosd does not support
// (make stand-e2e-owner-upgrade), after the run's other phases and before its
// detach. The agent of today's form is switched to the manage mode and the
// cluster's setting apply to onRequest. Then the owner upgrades every machine
// with the talosctl of the new line, control planes first, one after another,
// with talosctl health between, as Talos's own guide has it: minosd refuses
// such an upgrade (docs/limits.md), talosctl does not. Then:
//
//   - the hub shows every machine with the version Talos says it runs, the
//     new one, and the cluster connected: a reading of the attachment every
//     10 s, from the first upgrade to the end of the phase, never finds it
//     disconnected, detached or pending (stale, a late report, is said);
//   - an apply of a change of the cluster's intent is refused, by the hub
//     (409 intentNotCompared) or by the agent: a machine refused
//     lineNotManaged (nothing sent to it) and every other one refused so or
//     skipped (the rollout stopped before it); no machine's configuration or
//     Talos manifests changed, no node holds the label it asked;
//   - an upgrade of Kubernetes one patch up is refused, 422 talosNotSupported,
//     asked again while the hub answers versionsUnknown ("try again when the
//     view is current"), for 8 minutes at most; no request is made, no
//     kubelet or control plane image changed;
//   - every control plane shows no configuration it keeps (each booted, and
//     nothing was applied since), and detach finishes at its first run
//     (ownerUpDetach);
//   - after detach the cluster is the one before attach with the upgrade's
//     changes laid over it (expectedAfterUpgrade), and talosctl health
//     passes: stande2e_test.go's checks.
//
//	MINOSD_E2E_OWNER_UPGRADE    "1": the phase runs
//	MINOSD_E2E_OWNER_INSTALLER  the installer image of the new version, "...:vX.Y.Z"; its tag is the version
//	MINOSD_TALOSCTL_<X><Y>      the talosctl of that line (MINOSD_TALOSCTL_115 for v1.15.0)
//
// Its plants (MINOSD_E2E_PLANT, may come together): owner-view expects
// another version of the first machine; owner-link reads its first state of
// the attachment as disconnected; owner-apply and owner-kube put a change
// into what is read after each refusal; owner-reason expects other reasons
// of both refusals; owner-try lets a control plane try a change and take it
// back before detach, which detach must then refuse (the machine is rebooted,
// as detach says, and the run goes on); owner-config puts a document into
// what is read of a machine after detach; owner-health asks talosctl health
// after detach for a machine that does not exist.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eOwnerUpTime is what the phase adds to the body of a line.
const e2eOwnerUpTime = 70 * time.Minute

// ownerUpgradeRun says whether the run has the owner's own upgrade.
func ownerUpgradeRun() bool { return os.Getenv("MINOSD_E2E_OWNER_UPGRADE") == "1" }

// e2eOwnerLabelValue is the value of the label the refused apply asks.
const e2eOwnerLabelValue = "owner-upgrade"

type ownerUpRun struct {
	a         *Access
	facts     *Facts
	hub       *e2eHub
	clusterID string
	out       string // the directory attach wrote into
	pods      func() string
	agentLog  func() string
	has       func(plant string) bool
	caught    map[string]string
}

// ownerUp is what the detach after the phase needs: the cluster just before
// the first upgrade and just after the last.
type ownerUp struct {
	pre, post *snapshot
}

var talosTagRE = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.[0-9]+$`)

// peek is a GET of the hub's API that fails nothing: for a goroutine.
func (h *e2eHub) peek(path string, out any) (int, error) {
	req, err := http.NewRequest(http.MethodGet, h.api+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode == http.StatusOK {
		freshTarget(out)
		err = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, err
}

func e2eOwnerUpgrade(t *testing.T, r *ownerUpRun) *ownerUp {
	t.Helper()
	ctx := context.Background()
	a, hub := r.a, r.hub
	base := "/api/v1alpha1/clusters/" + r.clusterID
	image := e2eEnv(t, "MINOSD_E2E_OWNER_INSTALLER")
	to := imageTag(image)
	m := talosTagRE.FindStringSubmatch(to)
	if m == nil {
		t.Fatalf("the installer %s has no tag of a Talos version such as v1.15.0", image)
	}
	talosctlTo := os.Getenv("MINOSD_TALOSCTL_" + m[1] + m[2])
	if fi, err := os.Stat(talosctlTo); talosctlTo == "" || err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("the owner's upgrade to %s needs TALOSCTL_%s%s, the talosctl of that line (%q)", to, m[1], m[2], talosctlTo)
	}
	owner := *a
	owner.Talosctl = talosctlTo
	if out, err := owner.talosctl(ctx, nil, "version", "--client"); err != nil || !strings.Contains(string(out), "v"+m[1]+"."+m[2]+".") {
		t.Fatalf("%s is not a talosctl of Talos %s.%s: %v %s", talosctlTo, m[1], m[2], err, out)
	}
	versions := func(with *Access) map[string]string {
		t.Helper()
		var all []string
		for _, n := range r.facts.Nodes {
			all = append(all, n.Address)
		}
		out, err := with.talosctl(ctx, all, "get", "version", "-o", "json")
		if err != nil {
			t.Fatalf("reading the Talos versions: %v", err)
		}
		rs, err := decodeResources(out)
		if err != nil {
			t.Fatalf("reading the Talos versions: %v", err)
		}
		v := map[string]string{}
		for _, x := range rs {
			v[x.Node] = x.Spec.Version
		}
		return v
	}
	was := versions(a)
	from := ""
	for _, n := range r.facts.Nodes {
		if !below(was[n.Address], to) {
			t.Fatalf("the owner's upgrade needs every machine below %s: %s runs %q", to, n.Name, was[n.Address])
		}
		from = was[n.Address]
	}

	// The owner's switch, and apply on request: what minosd refuses on the
	// new line is then refused for the line, not for the mode.
	if _, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", r.out+"/"+FileManage); err != nil {
		t.Fatalf("applying %s: %v", FileManage, err)
	}
	readCluster := func() client.Cluster {
		t.Helper()
		var c client.Cluster
		if code := hub.call(http.MethodGet, base, nil, nil, &c); code != http.StatusOK {
			t.Fatalf("reading the cluster: %d", code)
		}
		return c
	}
	for deadline := time.Now().Add(5 * time.Minute); readCluster().Attachment.Mode != client.Manage; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("the hub does not show the manage mode 5 minutes after manage.yaml.\nThe pods:\n%s\nThe agent's log:\n%s", r.pods(), r.agentLog())
		}
	}
	if c := readCluster(); c.Apply == nil || *c.Apply != client.OnRequest {
		var replaced client.Cluster
		if code := hub.callWith(http.MethodPut, base, client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptrTo(client.OnRequest)},
			&replaced, "If-Match", `"`+c.Etag+`"`); code != http.StatusOK {
			t.Fatalf("setting apply to onRequest: %d", code)
		}
	}
	mustKubectl(t, a, nil, "--namespace", Namespace, "rollout", "status", "deployment/"+AgentName, "--timeout=300s")
	t.Logf("the owner's upgrade: the agent in the manage mode, apply on request; every machine on %s goes to %s with %s", from, to, image)

	// The attachment, read every 10 s from here to the end of the phase.
	var (
		watchMu sync.Mutex
		states  = map[client.AttachmentState]int{}
		bad     []string
	)
	began := time.Now()
	watchCtx, stopWatch := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for first := true; watchCtx.Err() == nil; first = false {
			var c client.Cluster
			code, err := hub.peek(base, &c)
			watchMu.Lock()
			switch {
			case err != nil || code != http.StatusOK:
				states["unread"]++
			default:
				s := c.Attachment.State
				if first && r.has(e2ePlantOwnerLink) {
					s = client.AttachmentStateDisconnected
				}
				states[s]++
				if s != client.AttachmentStateConnected && s != client.AttachmentStateStale {
					bad = append(bad, fmt.Sprintf("+%s: %s", time.Since(began).Round(time.Second), s))
				}
			}
			watchMu.Unlock()
			select {
			case <-watchCtx.Done():
			case <-time.After(10 * time.Second):
			}
		}
	}()
	defer func() {
		stopWatch()
		<-watched
		watchMu.Lock()
		defer watchMu.Unlock()
		t.Logf("the attachment, read every 10 s for %s: %v", time.Since(began).Round(time.Second), states)
		for _, b := range bad {
			t.Errorf("the hub did not show the cluster connected while its owner upgraded it: %s", b)
		}
		if r.has(e2ePlantOwnerLink) && len(bad) > 0 && r.caught[e2ePlantOwnerLink] == "" {
			r.caught[e2ePlantOwnerLink] = "the watcher of the attachment"
		}
	}()

	// Just before: what the upgrade's changes are measured from.
	systemTaintsGone(t, a, "the snapshot before the owner's upgrade", 3*time.Minute)
	pre := takeSnapshot(t, a, r.facts)
	for _, n := range r.facts.Nodes {
		t.Logf("%s installs from %s before the owner's upgrade", n.Name, installImage(pre.configs[n.Address]))
	}
	var order []Node
	for _, cp := range []bool{true, false} {
		for _, n := range r.facts.Nodes {
			if n.ControlPlane == cp {
				order = append(order, n)
			}
		}
	}
	long := owner
	long.Runner = ExecRunner{Timeout: 35 * time.Minute}
	for _, n := range order {
		started := time.Now()
		if _, err := long.talosctl(ctx, []string{n.Address}, "upgrade", "--image", image, "--wait", "--timeout", "30m"); err != nil {
			t.Fatalf("the owner's talosctl upgrade of %s to %s: %v", n.Name, to, err)
		}
		upgraded := time.Since(started)
		if err := health(&owner, r.facts, false); err != nil {
			t.Fatalf("talosctl health after the owner's upgrade of %s: %v", n.Name, err)
		}
		t.Logf("the owner upgraded %s (control plane %v) with talosctl in %s; healthy %s later", n.Name, n.ControlPlane, upgraded.Round(time.Second), (time.Since(started) - upgraded).Round(time.Second))
	}
	ended := time.Now()
	truth := versions(&owner)
	for _, n := range r.facts.Nodes {
		if truth[n.Address] != to {
			t.Fatalf("after the owner's upgrade Talos says %s runs %q, want %s", n.Name, truth[n.Address], to)
		}
	}
	// From here on the owner's tools are of the line the cluster runs.
	a.Talosctl = talosctlTo
	systemTaintsGone(t, a, "the snapshot after the owner's upgrade", 3*time.Minute)
	post := takeSnapshot(t, a, r.facts)
	// What the upgrade itself changed, by paths: laid over the snapshot
	// before attach when detach is judged (expectedAfterUpgrade).
	changed := unexpectedOf(pre, post)
	for _, d := range configDiffs(pre, post) {
		t.Logf("the owner's upgrade changed: %s", d)
	}
	t.Logf("the owner's upgrade changed %d things in all (objects, kinds, configurations, Talos manifests); %d of them in configurations or Talos manifests", len(changed), len(configDiffs(pre, post)))

	// 1. The hub's view: every machine at the version Talos says, the
	// cluster connected, from a report made after the upgrade.
	var page client.MachinePage
	for deadline := ended.Add(6 * time.Minute); ; time.Sleep(5 * time.Second) {
		c := readCluster()
		if code := hub.call(http.MethodGet, base+"/machines", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("listing the machines: %d", code)
		}
		fresh := c.Attachment.State == client.AttachmentStateConnected && c.Observed != nil && c.Observed.ObservedAt.After(ended)
		shown := 0
		for _, mc := range page.Items {
			if len(mc.Addresses) > 0 && mc.Versions.Talos == truth[mc.Addresses[0]] {
				shown++
			}
		}
		if fresh && shown == len(r.facts.Nodes) {
			t.Logf("the hub shows every machine on %s, connected, %s after the last upgrade", to, time.Since(ended).Round(time.Second))
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("6 minutes after the owner's upgrade the hub shows the cluster %s (a view after the upgrade: %v) and %d of %d machines at the version Talos says",
				c.Attachment.State, c.Observed != nil && c.Observed.ObservedAt.After(ended), shown, len(r.facts.Nodes))
			break
		}
	}
	if len(page.Items) != len(r.facts.Nodes) {
		t.Errorf("the hub lists %d machines; the cluster has %d", len(page.Items), len(r.facts.Nodes))
	}
	planted := r.has(e2ePlantOwnerView)
	for i, mc := range page.Items {
		want := truth[firstOf(mc.Addresses)]
		if planted && i == 0 {
			want = e2ePlanted
		}
		if mc.Versions.Talos != want {
			t.Errorf("the hub shows %s (%s) on Talos %q; Talos says %q", mc.Hostname, firstOf(mc.Addresses), mc.Versions.Talos, want)
			if planted && r.caught[e2ePlantOwnerView] == "" {
				r.caught[e2ePlantOwnerView] = "the comparison of the hub's machines with talosctl"
			}
		}
	}

	// 2. An apply on the new line is refused, and changes nothing.
	ownerUpApply(t, r, base, from, post)
	// 3. An upgrade of Kubernetes on the new line is refused, and changes
	// nothing.
	ownerUpKube(t, r, base, post)
	return &ownerUp{pre: pre, post: post}
}

// ownerUpApply asks for an apply of a change of the intent and holds that it
// is refused with a published reason and that nothing changed.
func ownerUpApply(t *testing.T, r *ownerUpRun, base, from string, post *snapshot) {
	t.Helper()
	hub := r.hub
	wantConflict, wantReason := client.ApplyConflictIntentNotCompared, client.MachineApplyReasonLineNotManaged
	if r.has(e2ePlantOwnerReason) {
		wantConflict, wantReason = client.ApplyConflictIntentNotCurrent, client.MachineApplyReasonNoChange
	}
	var cur client.ClusterIntent
	if code := hub.call(http.MethodGet, base+"/intent", nil, nil, &cur); code != http.StatusOK {
		t.Fatalf("reading the intent: %d", code)
	}
	// The intent's text is of the line it was imported on: a node label
	// in that line's form, which the new line takes too.
	text := hub.overAdopted(t, e2eLabelIntent(t, from, e2eOwnerLabelValue))
	var in client.ClusterIntent
	var raw json.RawMessage
	if code := hub.callWith(http.MethodPut, base+"/intent", client.ClusterIntentReplace{Patches: &text}, &raw, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
		t.Fatalf("replacing the intent with a node label: %d %s", code, e2eProblem(raw))
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	var before client.ApplyRequestPage
	if code := hub.call(http.MethodGet, base+"/apply-requests", nil, nil, &before); code != http.StatusOK {
		t.Fatalf("listing the apply requests: %d", code)
	}
	body := client.ApplyRequestCreate{IntentVersion: in.Version}
	asked := time.Now()
	outcome := ""
	for deadline := asked.Add(3 * time.Minute); outcome == ""; {
		code := hub.callWith(http.MethodPost, base+"/apply-requests", body, &raw)
		switch code {
		case http.StatusConflict:
			var p client.ApplyProblem
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatal(err)
			}
			if p.Conflict == client.ApplyConflictWarningsNotAcknowledged && p.Warnings != nil && body.AcknowledgedWarnings == nil {
				body.AcknowledgedWarnings = p.Warnings
				t.Logf("the apply on the new line: the version warns %v; acknowledged", *p.Warnings)
				continue
			}
			// A comparison may only be late: the hub is asked again for
			// three minutes, past the agent's period.
			if p.Conflict == client.ApplyConflictIntentNotCompared && time.Now().Before(deadline) {
				time.Sleep(20 * time.Second)
				continue
			}
			outcome = "409 " + string(p.Conflict)
			t.Logf("the apply of a node label on the new line: %s after %s: %s", outcome, time.Since(asked).Round(time.Second), e2eProblem(raw))
			if p.Conflict != wantConflict {
				t.Errorf("the apply on the new line is refused with %q; the contract's reason for a machine the agent cannot compare is %q", p.Conflict, wantConflict)
				if r.has(e2ePlantOwnerReason) && r.caught[e2ePlantOwnerReason] == "" {
					r.caught[e2ePlantOwnerReason] = "the reason of the refused apply"
				}
			}
		case http.StatusCreated:
			var ar client.ApplyRequest
			if err := json.Unmarshal(raw, &ar); err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(15 * time.Minute); ; time.Sleep(10 * time.Second) {
				id := ar.Id
				ar = client.ApplyRequest{}
				if code := hub.call(http.MethodGet, base+"/apply-requests/"+id, nil, nil, &ar); code != http.StatusOK {
					t.Fatalf("reading the apply request: %d", code)
				}
				if ar.State == client.ApplyDone || ar.State == client.ApplyFailed || ar.State == client.ApplyCanceled {
					break
				}
				if time.Now().After(until) {
					t.Fatalf("the apply request on the new line is %s after 15 minutes.\nThe agent's log:\n%s", ar.State, r.agentLog())
				}
			}
			// The contract: refused is "nothing was sent to the machine",
			// skipped "not touched: the rollout stopped before it".
			var ms []string
			wrong, refused := false, 0
			for _, mp := range ar.Machines {
				reason := ""
				if mp.Reason != nil {
					reason = string(*mp.Reason)
				}
				ms = append(ms, mp.Machine+" "+string(mp.State)+" "+reason)
				switch {
				case mp.State == client.MachineApplyRefused && reason == string(wantReason):
					refused++
				case mp.State == client.MachineApplySkipped:
				default:
					wrong = true
				}
			}
			outcome = "the request " + string(ar.State)
			t.Logf("the apply of a node label on the new line: made, then %s; machines: %s", ar.State, strings.Join(ms, "; "))
			if wrong || refused == 0 || ar.State == client.ApplyDone {
				t.Errorf("the apply on the new line went %s with machines %v; want a machine refused %q and every other refused so or skipped", ar.State, ms, wantReason)
				if r.has(e2ePlantOwnerReason) && r.caught[e2ePlantOwnerReason] == "" {
					r.caught[e2ePlantOwnerReason] = "the reason of the refused apply"
				}
			}
		default:
			t.Fatalf("the apply on the new line: %d %s", code, e2eProblem(raw))
		}
	}

	// The state after the refusal: no configuration and no Talos manifest
	// changed, no node holds the label, no request was made by a refusal.
	after := takeSnapshot(t, r.a, r.facts)
	if r.has(e2ePlantOwnerApply) {
		plantDocument(after, r.facts.Nodes[0].Address)
	}
	diffs := configDiffs(post, after)
	if len(diffs) > 0 {
		for _, d := range diffs {
			t.Errorf("after the refused apply: %s", d)
		}
		if r.has(e2ePlantOwnerApply) && r.caught[e2ePlantOwnerApply] == "" {
			r.caught[e2ePlantOwnerApply] = "the read of the machines after the refused apply"
		}
	}
	labeled := nodesLabeled(t, r.a, e2eApplyLabel)
	if len(labeled) > 0 {
		t.Errorf("after the refused apply these nodes hold the label %s: %v", e2eApplyLabel, labeled)
	}
	if strings.HasPrefix(outcome, "409") {
		var now client.ApplyRequestPage
		if code := hub.call(http.MethodGet, base+"/apply-requests", nil, nil, &now); code != http.StatusOK {
			t.Fatalf("listing the apply requests: %d", code)
		}
		if len(now.Items) != len(before.Items) {
			t.Errorf("the hub refused the apply and lists %d apply requests; it listed %d before", len(now.Items), len(before.Items))
		}
	}
	if len(diffs) == 0 && len(labeled) == 0 {
		t.Logf("after the refused apply: the configuration and the Talos manifests of %d machines as after the upgrade, no node with the label", len(after.configs))
	}
}

// ownerUpKube asks for an upgrade of Kubernetes one patch up and holds that
// it is refused for the Talos line and that nothing changed.
func ownerUpKube(t *testing.T, r *ownerUpRun, base string, post *snapshot) {
	t.Helper()
	hub := r.hub
	wantRule := client.UpgradeRuleTalosNotSupported
	if r.has(e2ePlantOwnerReason) {
		wantRule = client.UpgradeRuleVersionsUnknown
	}
	kubeBefore := kubeVersions(t, r.a)
	lowest := ""
	for _, v := range kubeBefore {
		if strings.HasPrefix(v, "kubelet ") && (lowest == "" || below(strings.Fields(v)[2], lowest)) {
			lowest = strings.Fields(v)[2]
		}
	}
	to := nextPatch(lowest)
	if to == "" {
		t.Fatalf("no kubelet version to go one patch up from: %v", kubeBefore)
	}
	var before client.UpgradeRequestPage
	if code := hub.call(http.MethodGet, base+"/upgrade-requests", nil, nil, &before); code != http.StatusOK {
		t.Fatalf("listing the upgrade requests: %d", code)
	}
	var (
		raw  json.RawMessage
		code int
		rule string
	)
	for asked, deadline := time.Now(), time.Now().Add(8*time.Minute); ; time.Sleep(30 * time.Second) {
		code = hub.callWith(http.MethodPost, base+"/upgrade-requests", client.UpgradeRequestCreate{Kind: client.UpgradeKindKubernetes, ToVersion: to}, &raw)
		var p client.UpgradeCreateProblem
		_ = json.Unmarshal(raw, &p)
		rule = ""
		if p.Rule != nil {
			rule = string(*p.Rule)
		}
		t.Logf("+%s: an upgrade of Kubernetes from %s to %s on the new line: %d %s, %s", time.Since(asked).Round(time.Second), lowest, to, code, rule, e2eProblem(raw))
		if code != http.StatusUnprocessableEntity || rule != string(client.UpgradeRuleVersionsUnknown) {
			break
		}
		ownerUpView(t, hub, base)
		if time.Now().After(deadline) {
			break
		}
	}
	if code != http.StatusUnprocessableEntity || rule != string(wantRule) {
		t.Errorf("an upgrade of Kubernetes on the new line: %d %q; the contract's refusal for a Talos the hub's tables do not support is 422 %q", code, rule, wantRule)
		if r.has(e2ePlantOwnerReason) {
			if r.caught[e2ePlantOwnerReason] != "" {
				r.caught[e2ePlantOwnerReason] += ", and "
			}
			r.caught[e2ePlantOwnerReason] += "the reason of the refused upgrade of Kubernetes"
		}
	}

	kubeAfter := kubeVersions(t, r.a)
	if r.has(e2ePlantOwnerKube) {
		kubeAfter = append(kubeAfter, "kubelet planted "+to)
		sort.Strings(kubeAfter)
	}
	if !slices.Equal(kubeBefore, kubeAfter) {
		t.Errorf("after the refused upgrade of Kubernetes the versions are\n%s\nthey were\n%s", strings.Join(kubeAfter, "\n"), strings.Join(kubeBefore, "\n"))
		if r.has(e2ePlantOwnerKube) && r.caught[e2ePlantOwnerKube] == "" {
			r.caught[e2ePlantOwnerKube] = "the read of the versions after the refused upgrade of Kubernetes"
		}
	}
	var now client.UpgradeRequestPage
	if code := hub.call(http.MethodGet, base+"/upgrade-requests", nil, nil, &now); code != http.StatusOK {
		t.Fatalf("listing the upgrade requests: %d", code)
	}
	if len(now.Items) != len(before.Items) {
		t.Errorf("the hub refused the upgrade of Kubernetes and lists %d upgrade requests; it listed %d before", len(now.Items), len(before.Items))
	}
	after := takeSnapshot(t, r.a, r.facts)
	diffs := configDiffs(post, after)
	for _, d := range diffs {
		t.Errorf("after the refused upgrade of Kubernetes: %s", d)
	}
	if len(diffs) == 0 && slices.Equal(kubeBefore, kubeAfter) && len(now.Items) == len(before.Items) {
		t.Logf("after the refused upgrade of Kubernetes: %d kubelets and control plane images as before, no request made, no configuration changed", len(kubeAfter))
	}
}

// ownerUpDetach is the detach after the owner's upgrade: every control plane
// has booted since anything was applied to it for good, shows no
// configuration it keeps, and nothing was applied since its boot, so detach
// must finish at its first run. With the plant owner-try a control plane
// tries a change and takes it back first: detach must then refuse it, as
// it says, until it reboots.
func ownerUpDetach(t *testing.T, a *Access, facts *Facts, detach func() (string, error), has func(string) bool, caught map[string]string) string {
	t.Helper()
	for _, n := range facts.Nodes {
		keeps := showsKept(t, a, n.Address)
		switch {
		case n.ControlPlane && keeps:
			t.Errorf("%s shows a configuration it keeps after the owner's upgrade: the case this run is for, a machine just booted, did not arise", n.Name)
		default:
			t.Logf("%s (control plane %v) shows a configuration it keeps: %v", n.Name, n.ControlPlane, keeps)
		}
	}
	if has(e2ePlantOwnerTry) {
		cp := facts.controlPlanes()[0]
		runs := func() bool {
			out, err := a.talosctl(context.Background(), []string{cp}, "get", "machineconfig", "v1alpha1", "-o", "json")
			if err != nil {
				t.Fatalf("the configuration of %s cannot be read", cp)
			}
			return strings.Contains(string(out), detachTrySysctl)
		}
		file := t.TempDir() + "/try.yaml"
		if err := os.WriteFile(file, []byte("machine:\n  sysctls:\n    "+detachTrySysctl+": \"59\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mustTalosctl(t, a, []string{cp}, "patch", "machineconfig", "--patch", "@"+file, "--mode=try", "--timeout=1m")
		for deadline := time.Now().Add(4 * time.Minute); runs(); time.Sleep(3 * time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("PLANT %s: %s still runs the change it tried for a minute", e2ePlantOwnerTry, cp)
			}
		}
		report, err := detach()
		if err != nil && strings.Contains(report, cp+" does not say whether it keeps the configuration it runs") {
			caught[e2ePlantOwnerTry] = "detach's refusal of a machine that applied something since its boot"
		}
		if err == nil {
			t.Fatalf("PLANT %s: detach finished on a machine that tried a change since its boot:\n%s", e2ePlantOwnerTry, report)
		}
		t.Errorf("detach refused after the owner's upgrade: %v\n%s", err, report)
		long := *a
		long.Runner = ExecRunner{Timeout: detachRebootBound}
		mustTalosctl(t, &long, []string{cp}, "reboot")
		if err := health(a, facts, false); err != nil {
			t.Fatalf("the cluster is not healthy after the reboot of %s: %v", cp, err)
		}
	}
	report, err := detach()
	if err != nil {
		t.Fatalf("minosctl detach after the owner's upgrade, at its first run: %v\n%s", err, report)
	}
	return report
}

// ownerUpView says what the hub's view holds that an upgrade of Kubernetes
// is judged on: when the cluster was observed, each machine's versions, and
// each system component's state and versions.
func ownerUpView(t *testing.T, hub *e2eHub, base string) {
	t.Helper()
	var c client.Cluster
	var page client.MachinePage
	var cc client.ClusterComponents
	if hub.call(http.MethodGet, base, nil, nil, &c) != http.StatusOK || hub.call(http.MethodGet, base+"/machines", nil, nil, &page) != http.StatusOK ||
		hub.call(http.MethodGet, base+"/components", nil, nil, &cc) != http.StatusOK {
		t.Logf("the hub's view cannot be read")
		return
	}
	observed := "never"
	if c.Observed != nil {
		observed = time.Since(c.Observed.ObservedAt).Round(time.Second).String() + " ago"
	}
	var ms []string
	for _, m := range page.Items {
		kubelet := "unknown"
		if m.Versions.Kubelet != nil {
			kubelet = *m.Versions.Kubelet
		}
		ms = append(ms, fmt.Sprintf("%s Talos %s kubelet %s ready %v", m.Hostname, m.Versions.Talos, kubelet, m.Ready))
	}
	var cs []string
	for _, k := range cc.Components {
		cs = append(cs, fmt.Sprintf("%s/%s %s %d/%d %v", k.Kind, k.Name, k.State, k.Ready, k.Desired, k.Versions))
	}
	t.Logf("the hub's view: %s, observed %s; machines: %s; components: %s; Talos parts not read: %v", c.Attachment.State, observed, strings.Join(ms, "; "), strings.Join(cs, "; "), cc.TalosNotRead)
}

// configDiffs is what differs between two snapshots in the machines'
// configurations and Talos manifests.
func configDiffs(one, other *snapshot) []string {
	var out []string
	for _, u := range unexpectedOf(one, other) {
		if strings.HasPrefix(u, "the configuration of ") || strings.HasPrefix(u, "the Talos manifests or static pods of ") || u == "the number of nodes differs" {
			out = append(out, u)
		}
	}
	return out
}

func unexpectedOf(one, other *snapshot) []string {
	u, _ := compare(one, other)
	return u
}

// plantDocument puts a document into what was read of a machine.
func plantDocument(s *snapshot, node string) {
	docs, _ := s.configs[node].([]any)
	docs = append(slices.Clone(docs), map[string]any{"apiVersion": "v1alpha1", "kind": "PlantedByTheTest", "name": "planted"})
	sortDocs(docs)
	s.configs[node] = docs
}

// installImage is the install image of a machine's parsed configuration.
func installImage(v any) string {
	docs, _ := v.([]any)
	for _, d := range docs {
		m, _ := d.(map[string]any)
		machine, _ := m["machine"].(map[string]any)
		install, _ := machine["install"].(map[string]any)
		if image, ok := install["image"].(string); ok {
			return image
		}
	}
	return "(none named)"
}

// nodesLabeled are the nodes that hold a label.
func nodesLabeled(t *testing.T, a *Access, label string) []string {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", "nodes", "-o", "json"), &list); err != nil {
		t.Fatalf("the nodes cannot be read: %v", err)
	}
	var out []string
	for _, n := range list.Items {
		if _, ok := n.Metadata.Labels[label]; ok {
			out = append(out, n.Metadata.Name)
		}
	}
	return out
}

// kubeVersions are the kubelet version of every node and the images of the
// control plane's static pods, one line each, sorted.
func kubeVersions(t *testing.T, a *Access) []string {
	t.Helper()
	var nodes struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				NodeInfo struct {
					KubeletVersion string `json:"kubeletVersion"`
				} `json:"nodeInfo"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", "nodes", "-o", "json"), &nodes); err != nil {
		t.Fatalf("the nodes cannot be read: %v", err)
	}
	var out []string
	for _, n := range nodes.Items {
		out = append(out, "kubelet "+n.Metadata.Name+" "+n.Status.NodeInfo.KubeletVersion)
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", "pods", "--namespace", "kube-system", "--selector", "tier=control-plane", "-o", "json"), &pods); err != nil {
		t.Fatalf("the control plane's pods cannot be read: %v", err)
	}
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			out = append(out, "image "+p.Metadata.Name+" "+c.Image)
		}
	}
	sort.Strings(out)
	return out
}

// nextPatch is the version one patch up, "" for what is no version.
func nextPatch(v string) string {
	m := regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)$`).FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	p, _ := strconv.Atoi(m[3])
	return fmt.Sprintf("v%s.%s.%d", m[1], m[2], p+1)
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
