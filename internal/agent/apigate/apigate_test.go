package apigate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// The port is the one Talos gives its API server: the 1.14 document's
// apiPort, the earlier contract's localAPIServerPort, 6443 when the
// configuration gives none; nothing for a configuration that does not
// load.
func TestTheAPIServerPortIsTheConfigurations(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"the earlier contract":          {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    endpoint: https://cp.example.test:6443\n    localAPIServerPort: 7443\n", 7443},
		"the earlier contract, no port": {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    endpoint: https://cp.example.test:6443\n", 6443},
		"the 1.14 document":             {"version: v1alpha1\nmachine:\n  type: controlplane\n---\napiVersion: v1alpha1\nkind: KubeAPIServerConfig\napiPort: 8443\n", 8443},
		"the 1.14 document, no port":    {"version: v1alpha1\nmachine:\n  type: controlplane\n---\napiVersion: v1alpha1\nkind: KubeAPIServerConfig\nimage: registry.k8s.io/kube-apiserver:v1.36.0\n", 6443},
		"out of range":                  {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    localAPIServerPort: 70000\n", 0},
		"not a configuration":           {"{{", 0},
	} {
		if got := Port([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

type configs struct {
	raw []byte
	err error
}

func (c configs) rawConfig(context.Context, string) ([]byte, error) { return c.raw, c.err }

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (c configs) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(c.rawConfig(ctx, node))
}

// A configuration that cannot be read, that is too large or that gives no
// port is no port.
func TestReadPortFailsClosed(t *testing.T) {
	if p, err := ReadPort(context.Background(), configs{raw: []byte("version: v1alpha1\nmachine:\n  type: controlplane\n")}, "10.0.0.1"); err != nil || p != 6443 {
		t.Errorf("a configuration without a port: %d, %v", p, err)
	}
	for name, c := range map[string]configs{
		"unread": {err: errors.New("no")},
		// A configuration that gives a port, made too large by a comment:
		// read whole it would answer 7443.
		"too large": {raw: append([]byte("version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    localAPIServerPort: 7443\n# "), bytes.Repeat([]byte("x"), observe.MaxConfigBytes)...)},
		"no port":   {raw: []byte("{{")},
	} {
		if p, err := ReadPort(context.Background(), c, "10.0.0.1"); err == nil || p != 0 {
			t.Errorf("%s: %d, %v", name, p, err)
		}
	}
}

type classed string

func (c classed) Error() string { return "the read failed: " + string(c) }
func (c classed) Class() string { return string(c) }

type reader struct {
	err  error
	left time.Duration
	at   string
	port int
}

func (r *reader) Ready(ctx context.Context, addr string, port int) error {
	if dl, ok := ctx.Deadline(); ok {
		r.left = time.Until(dl)
	}
	r.at, r.port = addr, port
	return r.err
}

// Ask is ready only on nil, says the reader's class otherwise (unknown
// when it gives none, never the error's text), bounds the read by its
// timeout and asks nothing without one.
func TestAsk(t *testing.T) {
	r := &reader{}
	if c := Ask(context.Background(), r, "10.0.0.1", 7443, 2*time.Second); c != "" || r.at != "10.0.0.1" || r.port != 7443 {
		t.Errorf("ready: %q, asked %s:%d", c, r.at, r.port)
	}
	if r.left <= 0 || r.left > 2*time.Second {
		t.Errorf("the read was given %v, want at most 2s", r.left)
	}
	r = &reader{err: classed("refused")}
	if c := Ask(context.Background(), r, "10.0.0.1", 6443, time.Second); c != "refused" {
		t.Errorf("a classed failure: %q", c)
	}
	// A failure whose class is empty is a failure, never a ready.
	r = &reader{err: classed("")}
	if c := Ask(context.Background(), r, "10.0.0.1", 6443, time.Second); c != ClassUnknown {
		t.Errorf("a failure with an empty class: %q", c)
	}
	r = &reader{err: errors.New("body: secret-looking text")}
	if c := Ask(context.Background(), r, "10.0.0.1", 6443, time.Second); c != ClassUnknown || strings.Contains(c, "secret") {
		t.Errorf("a failure without a class: %q", c)
	}
	r = &reader{}
	if c := Ask(context.Background(), r, "10.0.0.1", 6443, 0); c != ClassUnknown || r.at != "" {
		t.Errorf("no bound: %q, asked %q", c, r.at)
	}
}

// Said says a class when it changes for an address, not a first ready, and
// stays bounded.
func TestSaidSaysChanges(t *testing.T) {
	var s Said
	for i, tc := range []struct {
		addr, class string
		want        bool
	}{
		{"a", "", false},
		{"a", "refused", true},
		{"a", "refused", false},
		{"b", "refused", true},
		{"a", "", true},
		{"a", "", false},
	} {
		if got := s.Changed(tc.addr, tc.class); got != tc.want {
			t.Errorf("%d: %s %q: %v, want %v", i, tc.addr, tc.class, got, tc.want)
		}
	}
	for i := range 2 * maxSaid {
		s.Changed(strings.Repeat("x", i+1), "refused")
	}
	if len(s.m) > maxSaid {
		t.Errorf("%d addresses kept", len(s.m))
	}
}

const module = "github.com/minosfleet/minosd"

// Only the engines of the manage build import this package, so the
// observe build never reaches it.
func TestOnlyTheEnginesImportIt(t *testing.T) {
	for _, tags := range []string{"", "manage"} {
		// The tags are the loop's alone: GOFLAGS of the environment would
		// give the untagged load a tag.
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../../..", Env: append(os.Environ(), "GOFLAGS=")}
		if tags != "" {
			cfg.BuildFlags = []string{"-tags=" + tags}
		}
		pkgs, err := packages.Load(cfg, module+"/...")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(pkgs) < 20 {
			t.Fatalf("only %d packages loaded: the check is not looking", len(pkgs))
		}
		var got []string
		for _, p := range pkgs {
			if _, ok := p.Imports[module+"/internal/agent/apigate"]; ok {
				got = append(got, p.PkgPath)
			}
		}
		slices.Sort(got)
		want := []string{module + "/internal/agent/apply", module + "/internal/agent/upgrade"}
		if !slices.Equal(got, want) {
			t.Errorf("with tags %q the package is imported by %v, want %v", tags, got, want)
		}
	}
}
