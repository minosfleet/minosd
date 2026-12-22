//go:build manage

package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/compare"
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
// the upgrade engine's, asked before anything of the pod, and the engine's
// configuration carries that reader and the Nodes' roles the pod gave, not
// others. newEngine is held to passing that configuration on unchanged by
// TestNewEngineIsTheTestedConfig.
func TestTheEngineAsksTheAPIServersThroughReadyz(t *testing.T) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		t.Skip("runs in a pod")
	}
	saved := apiServerOf
	defer func() { apiServerOf = saved }()
	refusal := errors.New("no reader")
	asked := false
	apiServerOf = func() (upgrade.APIServer, error) { asked = true; return nil, refusal }
	if _, err := newEngine(slog.New(slog.DiscardHandler), true, nil); !asked || !errors.Is(err, refusal) {
		t.Errorf("newEngine: asked %v, %v", asked, err)
	}
	podAsked := false
	if _, err := engineConfig(func() (enginePod, error) { podAsked = true; return enginePod{}, nil }, slog.New(slog.DiscardHandler), true, nil); !errors.Is(err, refusal) || podAsked {
		t.Errorf("a refused reader: %v, the pod asked %v", err, podAsked)
	}
	api, roles := &stubReader{}, &stubRoles{}
	apiServerOf = func() (upgrade.APIServer, error) { return api, nil }
	memory := &compare.Memory{}
	cfg, err := engineConfig(func() (enginePod, error) {
		return enginePod{events: &apply.KubeEvents{}, answers: func(context.Context) error { return nil }, roles: roles,
			taints: func(context.Context, string) (map[string][]apply.Taint, error) {
				return map[string][]apply.Taint{"the pod's": nil}, nil
			}}, nil
	}, slog.New(slog.DiscardHandler), true, memory)
	if err != nil {
		t.Fatal(err)
	}
	// Without it a change made since the last comparison is overwritten by
	// an apply asked before the next.
	if cfg.Memory != memory {
		t.Error("the engine does not have the memory the comparisons fill")
	}
	// The built step names the paths back to Talos's base only where the
	// command was told config imports are allowed.
	if !cfg.NamesExtra {
		t.Error("the engine does not name the paths back to Talos's base where config imports are allowed")
	}
	// The engine reads the Nodes' taints through the pod's reader: without
	// it a change of a taint is said confirmed on the settle alone.
	if cfg.Taints == nil {
		t.Error("the engine reads no taints")
	} else if got, _ := cfg.Taints(context.Background(), "10.0.0.1"); len(got) != 1 {
		t.Errorf("the engine's taints are not the pod's: %v", got)
	}
	if r, ok := cfg.APIServer.(*stubReader); !ok || r != api {
		t.Errorf("the engine's reader is %T, not the one the command made", cfg.APIServer)
	}
	if r, ok := cfg.Roles.(*stubRoles); !ok || r != roles {
		t.Errorf("the engine's roles are %T, not the ones the pod gave", cfg.Roles)
	}
	if _, err := requestsOf(cfg, nil); err != nil {
		t.Errorf("the command's config makes no engine: %v", err)
	}
}

// newEngine is one call, requestsOf(engineConfig(inClusterPod, log,
// namesExtra, memory)): it
// cannot change the configuration the test above holds before the engine
// is made.
func TestNewEngineIsTheTestedConfig(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "manage_on.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var fn *ast.FuncDecl
	for _, d := range f.Decls {
		if d, ok := d.(*ast.FuncDecl); ok && d.Name.Name == "newEngine" {
			fn = d
		}
	}
	if fn == nil {
		t.Fatal("no newEngine in manage_on.go")
	}
	ok := false
	if len(fn.Body.List) == 1 {
		if ret, isRet := fn.Body.List[0].(*ast.ReturnStmt); isRet && len(ret.Results) == 1 {
			if outer, isCall := ret.Results[0].(*ast.CallExpr); isCall && isIdent(outer.Fun, "requestsOf") && len(outer.Args) == 1 {
				if inner, isCall := outer.Args[0].(*ast.CallExpr); isCall && isIdent(inner.Fun, "engineConfig") && len(inner.Args) == 4 && isIdent(inner.Args[0], "inClusterPod") && isIdent(inner.Args[2], "namesExtra") && isIdent(inner.Args[3], "memory") {
					ok = true
				}
			}
		}
	}
	if !ok {
		t.Error("newEngine is not the one statement return requestsOf(engineConfig(inClusterPod, log, namesExtra, memory))")
	}
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

type stubReader struct{ upgrade.APIServer }
type stubRoles struct{ apply.Roles }

// The pod's engine reads the Nodes' taints through the Roles it made:
// without that line every change of a taint is confirmed on the settle
// alone, and nothing else would go red.
func TestThePodReadsTheNodesTaints(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "manage_on.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "inClusterPod" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isIdent(lit.Type, "enginePod") {
				return true
			}
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok || !isIdent(kv.Key, "taints") {
					continue
				}
				if call, ok := kv.Value.(*ast.CallExpr); ok && isIdent(call.Fun, "taintsOf") && len(call.Args) == 1 && isIdent(call.Args[0], "roles") {
					found = true
				}
			}
			return true
		})
	}
	if !found {
		t.Error("inClusterPod gives the engine no taints: its enginePod has no taints: taintsOf(roles)")
	}
}
