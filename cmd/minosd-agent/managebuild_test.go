//go:build manage

package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/nodes"
	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The manage build makes the engine only inside a pod; outside one it says
// so, and it is not the observe build's refusal.
func TestTheManageBuildMakesTheEngineInAPod(t *testing.T) {
	if buildKind != "manage" {
		t.Errorf("the build says it is %q", buildKind)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if ok, err := newEngine(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))); ok != nil || err == nil || errors.Is(err, errNotHere) {
		t.Errorf("an engine outside a pod: %v, %v", ok, err)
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
