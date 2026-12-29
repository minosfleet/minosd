package talos

// The fake: a machine's resources served over gRPC by the COSI state
// server Talos itself serves, on a Unix socket of the test. It stands for
// talosaccess.Access, which has tests of its own against a fake machined;
// here only what the form reads of the machine is served. Every secret
// here is made by Talos's generator in this run, or is a text of no
// cluster.

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	cosiapi "github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	cosiserver "github.com/cosi-project/runtime/pkg/state/protobuf/server"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// canary is a text that no error, log or file of the form may hold: the
// fake's refusals carry it, as Talos's text could carry a secret.
const canary = "CANARY-of-the-form-talos-tests"

// fakeMachine serves a machine's configuration and node name.
type fakeMachine struct {
	path  string
	st    state.State
	calls atomic.Int32
	// refuse makes every read fail with a gRPC error that carries canary.
	refuse atomic.Bool
}

func newMachine(t *testing.T, cfg config.Provider, nodeName string) *fakeMachine {
	t.Helper()
	dir, err := os.MkdirTemp("", "ft")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := &fakeMachine{path: filepath.Join(dir, "m.sock"), st: state.WrapCore(inmem.NewState())}
	if cfg != nil {
		if err := m.st.Create(context.Background(), configres.NewMachineConfig(cfg)); err != nil {
			t.Fatal(err)
		}
	}
	nn := k8s.NewNodename(k8s.NamespaceName, k8s.NodenameID)
	nn.TypedSpec().Nodename = nodeName
	if err := m.st.Create(context.Background(), nn); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", m.path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		if m.refuse.Load() {
			return nil, status.Error(codes.PermissionDenied, canary)
		}
		return h(ctx, req)
	}))
	cosiapi.RegisterStateServer(srv, cosiserver.NewState(m.st))
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return m
}

// Talos implements Machine: fn runs with a client of the fake.
func (m *fakeMachine) Talos(ctx context.Context, fn func(context.Context, *client.Client) error) error {
	m.calls.Add(1)
	c, err := client.New(ctx, client.WithUnixSocket(m.path),
		client.WithGRPCDialOptions(grpc.WithTransportCredentials(insecure.NewCredentials())))
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck
	return fn(ctx, c)
}

// failingMachine fails every call with an error that carries canary.
type failingMachine struct{}

func (failingMachine) Talos(context.Context, func(context.Context, *client.Client) error) error {
	return errors.New(canary)
}

// bundle is a secrets bundle of a new cluster, made by Talos's generator.
func bundle(t *testing.T) *secrets.Bundle {
	t.Helper()
	b, err := secrets.NewBundle(secrets.NewClock(), config.TalosVersion1_15)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// controlPlane is a control plane's configuration of the cluster of b, by
// Talos's generator, for the version contract given.
func controlPlane(t *testing.T, b *secrets.Bundle, contract *config.VersionContract) config.Provider {
	t.Helper()
	in, err := generate.NewInput("minosd-form", "https://10.5.0.2:6443", "1.37.1",
		generate.WithVersionContract(contract), generate.WithSecretsBundle(b))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
