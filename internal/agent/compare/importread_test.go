package compare

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// An import reads each machine in the whole form with its role; a machine
// whose configuration holds a private key Talos does not redact, or that
// cannot be read, or that writes a redacted value elsewhere, is sent
// with its reason and no text; no secret of the
// configuration is in what is sent.
func TestReadImport(t *testing.T) {
	in, err := generate.NewInput("minosd-import", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(mt machine.Type) []byte {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		b, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cp := encode(machine.TypeControlPlane)
	withKey := bytes.Replace(encode(machine.TypeWorker), []byte("machine:\n"), []byte("machine:\n    files:\n        - path: /var/k.pem\n          op: create\n          permissions: 0o600\n          content: |\n"+
		"            -----BEGIN EC PRIVATE KEY-----\n            MHcCAQEEIOg=\n            -----END EC PRIVATE KEY-----\n"), 1)
	wcfg, err := in.Config(machine.TypeWorker)
	if err != nil {
		t.Fatal(err)
	}
	copied := bytes.Replace(encode(machine.TypeWorker), []byte("machine:\n"), []byte("machine:\n    env:\n        JOIN: "+wcfg.Machine().Security().Token()+"\n"), 1)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": withKey, "10.0.0.4": copied}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"})
	if tooLarge || len(got) != 4 {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	if got[0].Role != "controlplane" || got[0].Reason != "" || !strings.Contains(got[0].Text, "!kept") || len(got[0].OwnedByUpgrades) == 0 {
		t.Errorf("the control plane: role %q reason %q owned %v", got[0].Role, got[0].Reason, got[0].OwnedByUpgrades)
	}
	cfg, err := in.Config(machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{cfg.Machine().Security().Token(), cfg.Cluster().Token().Secret()} {
		if s != "" && strings.Contains(got[0].Text, s) {
			t.Error("a token or secret of the cluster is in the read")
		}
	}
	if got[1].Reason != linkclient.ImportPrivateKey || got[1].Text != "" || got[1].Role != "" {
		t.Errorf("a machine with a private key in a file: %+v", got[1])
	}
	if got[2].Reason != linkclient.ImportUnreadable || got[2].Text != "" {
		t.Errorf("a machine without a configuration: %+v", got[2])
	}
	if got[3].Reason != linkclient.ImportSecretCopied || got[3].Text != "" || got[3].Role != "" {
		t.Errorf("a machine with its token copied into an environment: %+v", got[3])
	}
	if !r.closed {
		t.Error("the reader was not closed")
	}
}

// More machines than the agent sends is a read too large, not a long one.
func TestReadImportOfTooManyMachines(t *testing.T) {
	r := &reader{configs: map[string][]byte{}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	machines := make([]string, linkclient.MaxConfigImportMachines+1)
	for i := range machines {
		machines[i] = fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)
	}
	if got, tooLarge := p.ReadImport(context.Background(), machines); !tooLarge || got != nil {
		t.Errorf("too large %v, %d machines", tooLarge, len(got))
	}
}
