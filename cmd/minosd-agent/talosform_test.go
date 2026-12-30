package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/client"

	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/form/talos"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// The arguments of the form talos: its directory instead of a join token,
// and each refused in the other form.
func TestTheTalosFormsArguments(t *testing.T) {
	base := []string{"--hub-url=https://hub.example.test:8443", "--hub-ca-file=/ca.crt", "--cluster-id=cl-1"}
	o, err := parse(append([]string{"--form=talos", "--state-dir=/var/lib/minosd-agent"}, base...), &bytes.Buffer{})
	if err != nil || o.form != form.Talos || o.stateDir != "/var/lib/minosd-agent" || o.joinTokenFile != "" {
		t.Errorf("the form talos: %+v, %v", o, err)
	}
	if o, err := parse(append([]string{"--join-token-file=/t"}, base...), &bytes.Buffer{}); err != nil || o.form != form.Pod {
		t.Errorf("without --form: %+v, %v", o, err)
	}
	for name, args := range map[string][]string{
		"talos without its directory": append([]string{"--form=talos"}, base...),
		"talos with a join token":     append([]string{"--form=talos", "--state-dir=/d", "--join-token-file=/t"}, base...),
		"a pod with a directory":      append([]string{"--state-dir=/d", "--join-token-file=/t"}, base...),
		"a pod without a join token":  append([]string{"--form=pod"}, base...),
	} {
		if _, err := parse(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// hubCA is a hub's CA certificate in a file.
func hubCA(t *testing.T) string {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(p, ca.CertificatePEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The form talos keeps its memory first: when that cannot be done the
// command ends before it reads anything, the hub's CA file included; then
// its directory and the proxy of its environment are checked in words;
// and then it ends, saying that this form does not run yet, with its
// directory as it was.
func TestTheTalosFormHardensFirstAndRunsNotYet(t *testing.T) {
	if _, err := os.Lstat(form.ServiceAccountToken); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a service account token is mounted where this test runs: the form talos is refused here")
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, "")
	}
	defer func() { harden = talos.Harden }()
	run := func(dir, caFile string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := start([]string{"--form=talos", "--state-dir=" + dir, "--hub-url=https://hub.example.test:8443", "--hub-ca-file=" + caFile, "--cluster-id=cl-1"}, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	hardened := 0
	harden = func() error { hardened++; return talos.ErrHarden }
	if code, out, errOut := run(dir, "/nonexistent/ca.crt"); code != 1 || hardened != 1 || out != "" ||
		!strings.Contains(errOut, "non-dumpable") || strings.Contains(errOut, "CA file") {
		t.Errorf("harden refused: %d, %q, %q", code, out, errOut)
	}
	harden = func() error { hardened++; return nil }
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o700); err != nil || os.Chmod(open, 0o755) != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir, want string
	}{
		"its directory missing": {filepath.Join(dir, "absent"), talos.ErrDirMissing.Error()},
		"its directory open":    {open, talos.ErrDirMode.Error()},
		"all in place":          {dir, errTalosNotBuilt.Error()},
	} {
		code, out, _ := run(c.dir, hubCA(t))
		if code != 1 || !strings.Contains(out, c.want) {
			t.Errorf("%s: %d, %q", name, code, out)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://user:pw-of-no-proxy@proxy.example.test:3128")
	if code, out, _ := run(dir, hubCA(t)); code != 1 || !strings.Contains(out, "proxy") || strings.Contains(out, "pw-of-no-proxy") {
		t.Errorf("a proxy with a password: %d, %q", code, out)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the directory holds %v after the form ended: %v", entries, err)
	}
}

// The pod dials the hub itself; the form talos through the proxy of its
// container's environment.
func TestOnlyTheTalosFormHasAProxy(t *testing.T) {
	if linkConfig(options{}, nil, nil).Proxy != nil {
		t.Error("the pod's link has a proxy")
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := talos.New(failing{}, "cl-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := talosLinkConfig(options{clusterID: "cl-1"}, nil, f, own)
	if err != nil || cfg.Proxy == nil || cfg.KubernetesCA == nil || cfg.Store == nil || cfg.ClusterID != "cl-1" {
		t.Errorf("the form talos's link: %+v, %v", cfg, err)
	}
	// The hub pins the key of an agent that Talos runs, and the link client
	// takes the form's store for its renewals; today's form is not pinned.
	if !cfg.KeyPinned {
		t.Error("the form talos's link does not say that its key is pinned")
	}
	if linkConfig(options{}, nil, nil).KeyPinned {
		t.Error("the pod's link says that its key is pinned")
	}
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	cfg.HubURL, cfg.HubCAPEM = "https://hub.example.test:8443", ca.CertificatePEM()
	c, err := linkclient.New(cfg)
	if err != nil {
		t.Fatalf("the link client refuses the form talos's configuration: %v", err)
	}
	c.Close()
}

// failing is a machine whose every read fails.
type failing struct{}

func (failing) Talos(context.Context, func(context.Context, *client.Client) error) error {
	return errors.New("no machine")
}

// planted is a value the start of the form talos is given in every place
// it reads, and must print nowhere.
const planted = "PLANTED-value-of-no-cluster-7f3a"

// What the start of the form talos prints, on each way it ends, holds no
// value it was given to read: not the proxy's password, not the hub's CA
// file, not a file of its directory, not the rest of its environment.
func TestTheTalosFormsStartPrintsNoPlantedValue(t *testing.T) {
	if _, err := os.Lstat(form.ServiceAccountToken); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a service account token is mounted where this test runs: the form talos is refused here")
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, "")
	}
	t.Setenv("MINOSD_AGENT_PLANTED", planted)
	defer func() { harden = talos.Harden }()
	harden = func() error { return nil }
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(t.TempDir(), "full")
	if err := os.Mkdir(full, 0o700); err != nil || os.WriteFile(filepath.Join(full, "link-identity.pem"), []byte(planted), 0o600) != nil {
		t.Fatal(err)
	}
	badCA := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(badCA, []byte("-----BEGIN CERTIFICATE-----\n"+planted+"\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ca := hubCA(t)
	for name, c := range map[string]struct {
		dir, ca, proxy string
		harden         error
	}{
		"harden refused":           {dir, ca, "", talos.ErrHarden},
		"a hub CA file of garbage": {dir, badCA, "", nil},
		"its directory missing":    {filepath.Join(dir, "absent"), ca, "", nil},
		"a file in its directory":  {full, ca, "", nil},
		"a proxy with a password":  {dir, ca, "http://user:" + planted + "@proxy.example.test:3128", nil},
		"a proxy of https":         {dir, ca, "https://" + planted + ".example.test:3128", nil},
		"all in place":             {dir, ca, "http://proxy.example.test:3128", nil},
	} {
		t.Setenv("HTTPS_PROXY", c.proxy)
		harden = func() error { return c.harden }
		var out, errOut bytes.Buffer
		code := start([]string{"--form=talos", "--state-dir=" + c.dir, "--hub-url=https://hub.example.test:8443", "--hub-ca-file=" + c.ca, "--cluster-id=cl-1"}, &out, &errOut)
		if code == 0 || out.Len()+errOut.Len() == 0 {
			t.Errorf("%s: %d and nothing said: the check is not looking", name, code)
		}
		if strings.Contains(out.String()+errOut.String(), planted) {
			t.Errorf("%s: the start printed the planted value", name)
		}
	}
}
