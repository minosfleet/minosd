package talostest

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/talosline"
)

const self = "github.com/minosfleet/minosd/internal/talostest"

// No package of the product imports this one: a build of minosd or its
// agent carries none of it.
func TestOnlyTestsImportIt(t *testing.T) {
	read := 0
	fset := token.NewFileSet()
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		read++
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == self {
				t.Errorf("%s imports %s: it is for tests only", path, self)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read < 50 {
		t.Fatalf("only %d files of the module were read: the walk does not see the module", read)
	}
}

// Each input has secrets of its own but the service account key, which is
// RSA where the contract says so and valid in a configuration Talos loads.
func TestInputsShareOnlyTheServiceAccountKey(t *testing.T) {
	for _, vc := range []*config.VersionContract{config.TalosVersion1_13, config.TalosVersion1_14, nil} {
		a, err := NewInput("a", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, vc)
		if err != nil {
			t.Fatal(err)
		}
		b, err := NewInput("a", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, vc)
		if err != nil {
			t.Fatal(err)
		}
		sa, sb := a.Options.SecretsBundle, b.Options.SecretsBundle
		if !bytes.Contains(sa.Certs.K8sServiceAccount.Key, []byte("RSA PRIVATE KEY")) {
			t.Errorf("%v: the service account key is not RSA", vc)
		}
		if !bytes.Equal(sa.Certs.K8sServiceAccount.Key, sb.Certs.K8sServiceAccount.Key) {
			t.Errorf("%v: two inputs have different service account keys", vc)
		}
		ka, kb := secretsOf(sa), secretsOf(sb)
		for name, v := range ka {
			if v == "" {
				t.Errorf("%v: %s is empty", vc, name)
			} else if v == kb[name] {
				t.Errorf("%v: two inputs share %s: only the service account key may be shared", vc, name)
			}
		}
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			p, err := a.Config(mt)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := p.EncodeBytes()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := configloader.NewFromBytes(raw); err != nil {
				t.Errorf("%v %s: Talos does not load the configuration: %v", vc, mt, err)
			}
		}
	}
}

// secretsOf names every secret of a bundle but the service account key:
// each must be new on each call.
func secretsOf(b *secrets.Bundle) map[string]string {
	m := map[string]string{
		"the cluster id":                  b.Cluster.ID,
		"the cluster secret":              b.Cluster.Secret,
		"the bootstrap token":             b.Secrets.BootstrapToken,
		"the trustd token":                b.TrustdInfo.Token,
		"the secretbox encryption secret": b.Secrets.SecretboxEncryptionSecret,
	}
	for name, ck := range map[string][2][]byte{
		"etcd":       {b.Certs.Etcd.Key, b.Certs.Etcd.Crt},
		"kubernetes": {b.Certs.K8s.Key, b.Certs.K8s.Crt},
		"aggregator": {b.Certs.K8sAggregator.Key, b.Certs.K8sAggregator.Crt},
		"os":         {b.Certs.OS.Key, b.Certs.OS.Crt},
	} {
		m["the "+name+" CA key"] = string(ck[0])
		m["the "+name+" CA certificate"] = string(ck[1])
	}
	return m
}

// Newest is the contract of the newest supported line: a fixture made with
// it stands for a machine minosd supports.
func TestNewestIsTheNewestSupportedLine(t *testing.T) {
	if got, want := strings.TrimPrefix(Newest.String(), "v"), talosline.Newest(); got != want {
		t.Errorf("Newest is the contract %s, the newest supported line is %s", got, want)
	}
}
