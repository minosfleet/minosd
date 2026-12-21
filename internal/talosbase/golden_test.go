package talosbase

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
)

// updateBases writes the golden bases again: go test ./internal/talosbase
// -run TestTheBaseOfEveryContractIsTheGoldenOne -update-bases. Only after
// the change is read and said in the pull request and the release notes.
var updateBases = flag.Bool("update-bases", false, "write testdata/bases again")

// bundleValue is a value the bundle gives that Talos's redaction leaves:
// a certificate in PEM, or a certificate, a public key or an id in base64.
var bundleValue = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]+-----.*?-----END [A-Z ]+-----|[A-Za-z0-9+/]{40,}={0,2}`)

// goldenBase is Talos's base for the contract and role from fixed inputs
// and the bundle, its secrets redacted by Talos and every value the bundle
// gives besides replaced by one word, so that it depends on the machinery
// alone.
func goldenBase(t *testing.T, c string, role machine.Type, bundle *secrets.Bundle) []byte {
	t.Helper()
	p, err := Base(Inputs{ClusterName: "golden", Endpoint: "https://10.0.0.1:6443", Kubernetes: "1.36.3", Contract: ContractNamed(c)}, bundle, role)
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.RedactSecrets(constants.Redacted).EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	return bundleValue.ReplaceAll(b, []byte("FROM-THE-BUNDLE"))
}

// The machinery a release links makes, for every contract a base is made
// for and both roles, the base it made when the golden files were
// written. A machinery update that changes a base for an old contract
// changes what owners of clusters on that contract see as their
// differences: it goes red here, and its pull request says what changed.
// Two bundles give the same text, so the files depend on the machinery
// alone.
func TestTheBaseOfEveryContractIsTheGoldenOne(t *testing.T) {
	bundles := make([]*secrets.Bundle, 2)
	for i := range bundles {
		b, err := secrets.NewBundle(secrets.NewFixedClock(time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC)), ContractNamed("1.14"))
		if err != nil {
			t.Fatal(err)
		}
		bundles[i] = b
	}
	for _, c := range Contracts() {
		for _, role := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			name := fmt.Sprintf("%s-%s.yaml", ContractName(c), role)
			t.Run(name, func(t *testing.T) {
				got := goldenBase(t, ContractName(c), role, bundles[0])
				if other := goldenBase(t, ContractName(c), role, bundles[1]); !bytes.Equal(got, other) {
					t.Fatalf("two bundles give two texts: the golden file would depend on the bundle\n%s\n---\n%s", got, other)
				}
				file := filepath.Join("testdata", "bases", name)
				if *updateBases {
					if err := os.WriteFile(file, got, 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(file)
				if err != nil {
					t.Fatalf("%v: write the golden bases with -update-bases", err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("Talos's base for contract %s, %s, is not the golden one: the linked machinery changed a default for this contract. Say what changed in the pull request and the release notes, then -update-bases.\ngot:\n%s\nwant:\n%s", ContractName(c), role, got, want)
				}
			})
		}
	}
}
