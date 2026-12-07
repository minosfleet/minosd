//go:build manage

package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/readyz"
	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// applyTalos is an apply.Talos that keeps what Apply was asked; any other
// call panics.
type applyTalos struct {
	apply.Talos
	mode   apply.Mode
	window time.Duration
	node   string
	err    error
}

func (a *applyTalos) Apply(_ context.Context, node string, _ []byte, mode apply.Mode, window time.Duration) error {
	a.node, a.mode, a.window = node, mode, window
	return a.err
}

// A Kubernetes upgrade's try is Talos's try mode with the window asked,
// and its keep is the no-reboot mode with no window: the apply engine's
// two modes and no other. A locked configuration is the engine's word.
func TestTheKubernetesConfigsUseTheApplyModes(t *testing.T) {
	a := &applyTalos{}
	c := configs{a}
	if err := c.Apply(context.Background(), "10.0.0.2", []byte("x"), true, 7*time.Minute); err != nil {
		t.Fatal(err)
	}
	if a.mode != apply.ModeTry || a.window != 7*time.Minute || a.node != "10.0.0.2" {
		t.Errorf("a try: mode %v, window %v, node %q", a.mode, a.window, a.node)
	}
	if err := c.Apply(context.Background(), "10.0.0.2", []byte("x"), false, 0); err != nil {
		t.Fatal(err)
	}
	if a.mode != apply.ModeNoReboot || a.window != 0 {
		t.Errorf("a keep: mode %v, window %v", a.mode, a.window)
	}
	a.err = apply.ErrLocked
	if err := c.Apply(context.Background(), "10.0.0.2", []byte("x"), true, time.Minute); !errors.Is(err, upgrade.ErrConfigLocked) {
		t.Errorf("locked: %v", err)
	}
	a.err = errors.New("refused")
	if err := c.Apply(context.Background(), "10.0.0.2", []byte("x"), true, time.Minute); err == nil || errors.Is(err, upgrade.ErrConfigLocked) {
		t.Errorf("refused: %v", err)
	}
}

// The engine the command makes can run a Kubernetes upgrade: its
// configurations through the apply engine's client and its images through
// the apply engine's builder.
func TestTheUpgradeConfigReachesConfigurations(t *testing.T) {
	api := &stubAPIServer{}
	cfg, err := upgradeConfig(nil, nil, api, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The gates ask a control plane's API server through the read given.
	if cfg.APIServer != upgrade.APIServer(api) {
		t.Errorf("the API servers' read %T is not the one given", cfg.APIServer)
	}
	if cfg.OpenConfigs == nil {
		t.Error("no way to a machine's configuration: a Kubernetes upgrade cannot run")
	}
	if _, ok := cfg.Images.(images); !ok {
		t.Errorf("images %T, want the apply engine's builder", cfg.Images)
	}
	// The images' signatures are checked by the built-in root's checker,
	// through the agent's registry reader.
	w, ok := cfg.KubeImages.(interface {
		Wiring() (upgrade.KubeVerifier, bool)
	})
	if !ok {
		t.Fatalf("images checked by %T: a Kubernetes upgrade is refused", cfg.KubeImages)
	}
	v, reads := w.Wiring()
	if _, real := v.(*signature.KubeChecker); !real || !reads {
		t.Errorf("the images' check: verifier %T, registry read %v", v, reads)
	}
}

// The manage build says on the link that it runs upgrade requests of kind
// kubernetes.
func TestTheManageBuildSaysItUpgradesKubernetes(t *testing.T) {
	if !linkConfig(options{}, nil, nil).UpgradesKubernetes {
		t.Error("the manage build does not say upgrade_kubernetes")
	}
}

// The manage build says on the link that it runs upgrade requests in
// steps.
func TestTheManageBuildSaysItRunsSteps(t *testing.T) {
	if !linkConfig(options{}, nil, nil).UpgradeSteps {
		t.Error("the manage build does not say upgrade_steps")
	}
}

// The upgrader the command makes reads the API servers through readyz:
// outside a pod that reader cannot be made and says so, and newUpgrader
// asks for it before anything else and stops on its refusal.
func TestTheUpgraderAsksTheAPIServersThroughReadyz(t *testing.T) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		t.Skip("runs in a pod")
	}
	if _, err := apiServerOf(); !errors.Is(err, readyz.ErrNotInPod) {
		t.Errorf("the reader the command makes: %v, want readyz's", err)
	}
	asked := false
	saved := apiServerOf
	defer func() { apiServerOf = saved }()
	refusal := errors.New("no reader")
	apiServerOf = func() (upgrade.APIServer, error) { asked = true; return nil, refusal }
	if _, err := newUpgrader(slog.New(slog.DiscardHandler)); !asked || !errors.Is(err, refusal) {
		t.Errorf("newUpgrader: asked %v, %v", asked, err)
	}
}

// The apply engine's gates ask the API servers through the same reader as
// the upgrade engine's, made first, and the engine is given that reader
// and the Nodes' roles the command made, not others.
func TestTheEngineAsksTheAPIServersThroughReadyz(t *testing.T) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		t.Skip("runs in a pod")
	}
	asked := false
	saved := apiServerOf
	defer func() { apiServerOf = saved }()
	refusal := errors.New("no reader")
	apiServerOf = func() (upgrade.APIServer, error) { asked = true; return nil, refusal }
	if _, err := newEngine(slog.New(slog.DiscardHandler)); !asked || !errors.Is(err, refusal) {
		t.Errorf("newEngine: asked %v, %v", asked, err)
	}
	api, roles := &stubReader{}, &stubRoles{}
	cfg := engineConfig(&apply.KubeEvents{}, func(context.Context) error { return nil }, api, roles, slog.New(slog.DiscardHandler))
	if r, ok := cfg.APIServer.(*stubReader); !ok || r != api {
		t.Errorf("the engine's reader is %T, not the one the command made", cfg.APIServer)
	}
	if r, ok := cfg.Roles.(*stubRoles); !ok || r != roles {
		t.Errorf("the engine's roles are %T, not the ones the command made", cfg.Roles)
	}
	if _, err := apply.New(cfg); err != nil {
		t.Errorf("the command's config makes no engine: %v", err)
	}
}

type stubReader struct{ upgrade.APIServer }
type stubRoles struct{ apply.Roles }
