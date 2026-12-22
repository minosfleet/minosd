//go:build manage

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/msync"
	"github.com/minosfleet/minosd/internal/agent/nodes"
	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// The manage build makes the engine only inside a pod; outside one it says
// so, and it is not the observe build's refusal.
func TestTheManageBuildMakesTheEngineInAPod(t *testing.T) {
	if buildKind != "manage" {
		t.Errorf("the build says it is %q", buildKind)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if ok, err := newEngine(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), true, nil); ok != nil || err == nil || errors.Is(err, errNotHere) {
		t.Errorf("an engine outside a pod: %v, %v", ok, err)
	}
}

// The agent reads both facts of its own Deployment through the update: the
// mode, and whether it names the image its pod runs. Without the second a pod
// that made an update would never serve again.
func TestTheUpdateReadsTheOwnDeployment(t *testing.T) {
	u := &apply.SelfUpdate{}
	if templateOf(u) == nil || ownTemplateOf(u) == nil {
		t.Error("the manage build's agent does not read its own Deployment")
	}
	if templateOf(nil) != nil || ownTemplateOf(nil) != nil {
		t.Error("an agent without the update reads its Deployment for it")
	}
}

// errNotHere stands for the observe build's refusal, which this build does
// not have.
var errNotHere = errors.New("not this build")

// The agent's own pod is named to it only when the Downward API gave every
// part: a Deployment of an earlier release gives none.
func TestTheOwnPodComesWhole(t *testing.T) {
	env := map[string]string{nodes.EnvPodName: "minosd-agent-1", nodes.EnvPodNamespace: "minosd-system", nodes.EnvPodUID: "uid-1"}
	if p, err := podFromEnv(func(k string) string { return env[k] }); err != nil || p.Name != "minosd-agent-1" || p.Namespace != "minosd-system" || p.UID != "uid-1" {
		t.Errorf("the whole pod: %+v, %v", p, err)
	}
	for k := range env {
		part := map[string]string{}
		for kk, v := range env {
			if kk != k {
				part[kk] = v
			}
		}
		if _, err := podFromEnv(func(k string) string { return part[k] }); !errors.Is(err, nodes.ErrNoOwnPod) {
			t.Errorf("without %s: %v", k, err)
		}
	}
}

// The agent is ready for upgrade requests only with its own pod named and
// every right answered yes; a request it cannot place on its own machine
// is refused before any machine changes.
func TestTheUpgraderIsReadyOnlyWhenItCanBe(t *testing.T) {
	no := errors.New("a right is missing")
	u := &upgrader{ownErr: nodes.ErrNoOwnPod, allowed: func(context.Context) error { return nil }, log: slog.New(slog.DiscardHandler)}
	if err := u.Ready(context.Background()); !errors.Is(err, nodes.ErrNoOwnPod) {
		t.Errorf("without its pod: %v", err)
	}
	u = &upgrader{allowed: func(context.Context) error { return no }, log: slog.New(slog.DiscardHandler)}
	if err := u.Ready(context.Background()); !errors.Is(err, no) {
		t.Errorf("without a right: %v", err)
	}
	u.allowed = func(context.Context) error { return nil }
	if err := u.Ready(context.Background()); err != nil {
		t.Errorf("ready: %v", err)
	}
	u.address = func(context.Context) (string, error) { return "", nodes.ErrOwnAddress }
	p := u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001"}, run.UpgradeControl{})
	if p.Phase != linkclient.UpgradeEnded || p.Reason != "refused" || len(p.Machines) != 0 {
		t.Errorf("a request without the own machine: %+v", p)
	}
}

// The engine is given every part of the loop's control: a field of
// upgrade.Control left out (Taken, the wait for the report of a reboot;
// Fence, the end of what a stopped process may change) would leave the
// engine without it, and no other test of the command sees that.
func TestTheEngineGetsTheWholeControl(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "upgrade_on.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	found := 0
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Control" {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "upgrade" {
			return true
		}
		found++
		for _, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				keys = append(keys, kv.Key.(*ast.Ident).Name)
			}
		}
		return true
	})
	if found != 1 {
		t.Fatalf("%d upgrade.Control literals in upgrade_on.go, want one", found)
	}
	var want []string
	typ := reflect.TypeOf(upgrade.Control{})
	for i := range typ.NumField() {
		want = append(want, typ.Field(i).Name)
	}
	sort.Strings(keys)
	sort.Strings(want)
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("the engine is given %v of the control, want %v", keys, want)
	}
}

// A review the API server did not answer is not a no: Ready says it was
// not decided, and the loop asks again before its Hello says anything. A
// run whose rights are gone when it begins is refused before any machine
// changes.
func TestTheRightsAreReadNotAssumed(t *testing.T) {
	u := &upgrader{allowed: func(context.Context) error { return nodes.ErrRightUnread }, log: slog.New(slog.DiscardHandler)}
	if err := u.Ready(context.Background()); !errors.Is(err, run.ErrNotDecided) {
		t.Errorf("an unread review: %v", err)
	}
	u.allowed = func(context.Context) error { return nodes.ErrNoRight }
	if err := u.Ready(context.Background()); err == nil || errors.Is(err, run.ErrNotDecided) {
		t.Errorf("a denied right: %v", err)
	}
	// The rights gone at the start of a run: refused, the Talos API never
	// opened.
	opened := false
	u = &upgrader{log: slog.New(slog.DiscardHandler), allowed: func(context.Context) error { return nodes.ErrNoRight },
		address: func(context.Context) (string, error) { return "10.0.0.1", nil },
		cfg: upgrade.Config{Open: func(context.Context) (upgrade.Talos, error) { opened = true; return nil, errors.New("no") },
			Nodes: stubNodes{}, Registry: stubRegistry{}, Verifier: stubVerifier{}, APIAnswers: func(context.Context) error { return nil }, APIServer: stubAPIServer{},
			Log: slog.New(slog.DiscardHandler)}}
	p := u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: "v1.14.7"}, run.UpgradeControl{})
	if p.Phase != linkclient.UpgradeEnded || p.Reason != "refused" || opened {
		t.Errorf("a run without its rights: %+v, Talos opened %v", p, opened)
	}
	// An unread review at the start is asked again, at most three times,
	// then the run is refused.
	asked := 0
	u.allowed = func(context.Context) error { asked++; return nodes.ErrRightUnread }
	u.rightsPause = time.Millisecond
	p = u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: "v1.14.7"}, run.UpgradeControl{})
	if p.Reason != "refused" || opened || asked != 3 {
		t.Errorf("unread rights at the start: %+v, asked %d times, Talos opened %v", p, asked, opened)
	}
	// Answered on the second ask: the run goes on to the engine.
	asked = 0
	u.allowed = func(context.Context) error {
		if asked++; asked == 1 {
			return nodes.ErrRightUnread
		}
		return nil
	}
	_ = u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: "v1.14.7"},
		run.UpgradeControl{Report: func(linkclient.UpgradeProgress) {}})
	if !opened || asked != 2 {
		t.Errorf("rights read on the second ask: asked %d times, Talos opened %v", asked, opened)
	}
}

type stubNodes struct{ upgrade.Nodes }
type stubRegistry struct{ upgrade.Registry }
type stubVerifier struct{ upgrade.Verifier }
type stubAPIServer struct{ upgrade.APIServer }

// The engine reads where the run pauses from the loop, as the hub said it
// last, and gives its paused report, with the step that waits, to the loop.
func TestTheEngineHearsThePausesAndSaysTheStep(t *testing.T) {
	pauses := linkclient.PausesEachStep
	var got linkclient.UpgradeProgress
	c := controlOf("up-000000000000000000000001", run.UpgradeControl{
		Pauses: func() linkclient.UpgradePauses { return pauses },
		Report: func(p linkclient.UpgradeProgress) { got = p },
		Resume: func(context.Context) error { return nil },
	})
	if c.Pauses == nil || c.Pauses() != upgrade.PausesEachStep {
		t.Fatal("the engine does not hear the step mode")
	}
	pauses = linkclient.PausesNone
	if c.Pauses() != upgrade.PausesNone {
		t.Error("the engine does not hear the pauses end")
	}
	if c.Resume == nil {
		t.Error("the engine has no resume")
	}
	c.Report(upgrade.Report{Phase: upgrade.PhasePaused, Next: &upgrade.Step{Machine: "10.0.1.10", Part: upgrade.PartKubelet}})
	if got.Request != "up-000000000000000000000001" || got.Next == nil || got.Next.Machine != "10.0.1.10" || got.Next.Part != linkclient.StepKubelet {
		t.Errorf("the paused report: %+v", got)
	}
	if controlOf("up-000000000000000000000001", run.UpgradeControl{}).Pauses != nil {
		t.Error("no word of the loop is a word")
	}
}

// The rights of the manifests sync are asked at the start of a Kubernetes
// upgrade, not of a Talos one: a Kubernetes request whose account lacks
// them is refused before the Talos API is opened, and a Talos request goes
// on without them.
func TestTheSyncRightsAreAskedForKubernetesOnly(t *testing.T) {
	opened := false
	u := &upgrader{log: slog.New(slog.DiscardHandler), allowed: func(context.Context) error { return nil },
		syncAllowed: func(context.Context) error { return nodes.ErrNoRight },
		address:     func(context.Context) (string, error) { return "10.0.0.1", nil },
		cfg: upgrade.Config{Open: func(context.Context) (upgrade.Talos, error) { opened = true; return nil, errors.New("no") },
			Nodes: stubNodes{}, Registry: stubRegistry{}, Verifier: stubVerifier{}, APIAnswers: func(context.Context) error { return nil }, APIServer: stubAPIServer{},
			Log: slog.New(slog.DiscardHandler)}}
	p := u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001", Kubernetes: true, ToVersion: "v1.37.2"}, run.UpgradeControl{})
	if p.Phase != linkclient.UpgradeEnded || p.Reason != "refused" || p.Refused != string(upgrade.ReasonRights) || opened {
		t.Errorf("a Kubernetes run without the sync's rights: %+v, Talos opened %v", p, opened)
	}
	_ = u.Upgrade(context.Background(), linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: "v1.14.7"},
		run.UpgradeControl{Report: func(linkclient.UpgradeProgress) {}})
	if !opened {
		t.Error("a Talos run was refused for the sync's rights")
	}
}

// The rights of the sync are many reviews, asked one at a time through a
// client with client-go's default rate limit: one ask of them all, as the
// agent makes it, is answered within its bound by an API server that
// allows every review at once.
func TestTheSyncRightsAreReadWithinTheirBound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			http.Error(w, "not a review", http.StatusNotFound)
			return
		}
		// Every review is allowed; what it asks is not read.
		review := authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}}
		review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(&review)
	}))
	defer srv.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	u := &upgrader{log: slog.New(slog.DiscardHandler), rightsPause: time.Millisecond}
	asked := 0
	start := time.Now()
	err = u.rightsNow(context.Background(), func(ctx context.Context) error {
		asked++
		return nodes.AllowedOf(ctx, client, msync.Rights)
	}, rightsBound(len(msync.Rights)))
	if err != nil || asked != 1 {
		t.Errorf("the sync's %d rights, all allowed: %v after %d asks and %s", len(msync.Rights), err, asked, time.Since(start).Round(time.Millisecond))
	}
}
