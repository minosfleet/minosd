package compare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talostest"
)

// An import reads each machine in the whole form with its role; a machine
// whose configuration holds a private key Talos does not redact, or that
// cannot be read, or that writes a redacted value elsewhere, is sent
// with its reason and no text; no secret of the
// configuration is in what is sent.
func TestReadImport(t *testing.T) {
	in, err := generate.NewInput("minosd-import", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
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
	got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"}, "", nil)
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
// Each machine read goes with its read's digest, keyed with the cluster's
// key and named by the machine's address; a machine not read has none, and
// none goes when the key cannot be read.
func TestReadImportSendsEachReadsKeyedDigest(t *testing.T) {
	in, err := generate.NewInput("minosd-import", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
	if err != nil {
		t.Fatal(err)
	}
	p0, err := in.Config(machine.TypeWorker)
	if err != nil {
		t.Fatal(err)
	}
	w, err := p0.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	r := &reader{configs: map[string][]byte{"10.0.0.1": w, "10.0.0.2": w}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Key: func(context.Context) (*observe.Key, error) { return key, nil }}
	got, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", nil)
	if len(got) != 3 {
		t.Fatalf("%d machines", len(got))
	}
	for i, a := range []string{"10.0.0.1", "10.0.0.2"} {
		if want := ReadDigest(key, a, got[i].Text); got[i].Read != want || !intent.ReadDigestForm.MatchString(got[i].Read) {
			t.Errorf("%s: read %q, want %q", a, got[i].Read, want)
		}
	}
	if got[0].Text != got[1].Text || got[0].Read == got[1].Read {
		t.Error("two machines of the same text share a read's digest: the address is not in it")
	}
	if got[2].Reason == "" || got[2].Read != "" {
		t.Errorf("a machine not read: %+v", got[2])
	}
	p.Key = func(context.Context) (*observe.Key, error) { return nil, errors.New("no key") }
	got, _ = p.ReadImport(context.Background(), []string{"10.0.0.1"}, "", nil)
	if len(got) != 1 || got[0].Text == "" || got[0].Read != "" {
		t.Errorf("without the key: %+v", got)
	}
}

func TestReadImportOfTooManyMachines(t *testing.T) {
	r := &reader{configs: map[string][]byte{}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	machines := make([]string, linkclient.MaxConfigImportMachines+1)
	for i := range machines {
		machines[i] = fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)
	}
	if got, tooLarge := p.ReadImport(context.Background(), machines, "", nil); !tooLarge || got != nil {
		t.Errorf("too large %v, %d machines", tooLarge, len(got))
	}
}
