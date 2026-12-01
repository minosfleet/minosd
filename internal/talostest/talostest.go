// Package talostest generates Talos machine configurations for tests. Its
// own test holds that only tests import it.
package talostest

import (
	"bytes"
	"fmt"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
)

// NewInput is generate.NewInput for the version contract vc (nil: the
// machinery's current one) with a secrets bundle of its own, as Talos makes
// it, except that the Kubernetes service account key is one RSA key made
// once per test binary. Every other secret is new on each call.
//
// Talos makes a 4096-bit RSA key for each bundle, which takes from a tenth
// of a second to a second, more under the race detector; tests that generate
// dozens of configurations spent most of their time there. The shared key is
// what Talos would make (RSA where the contract says RSA, written the same
// way), and a real cluster's machines share it too.
func NewInput(clusterName, endpoint, kubernetesVersion string, vc *config.VersionContract, opts ...generate.Option) (*generate.Input, error) {
	b, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), vc, secrets.WithECDSAServiceAccountKey())
	if err != nil {
		return nil, err
	}
	if vc.UseRSAServiceAccountKey() {
		key, err := rsaKey()
		if err != nil {
			return nil, err
		}
		b.Certs.K8sServiceAccount.Key = bytes.Clone(key)
	}
	all := append([]generate.Option{generate.WithVersionContract(vc), generate.WithSecretsBundle(b)}, opts...)
	return generate.NewInput(clusterName, endpoint, kubernetesVersion, all...)
}

var (
	rsaOnce sync.Once
	rsaPEM  []byte
	rsaErr  error
)

// rsaKey is the service account key of a bundle Talos made with its RSA
// default, made on the first call.
func rsaKey() ([]byte, error) {
	rsaOnce.Do(func() {
		b, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), config.TalosVersion1_13)
		if err != nil {
			rsaErr = err
			return
		}
		if !bytes.Contains(b.Certs.K8sServiceAccount.Key, []byte("RSA PRIVATE KEY")) {
			rsaErr = fmt.Errorf("the service account key Talos made for 1.13 is not RSA")
			return
		}
		rsaPEM = b.Certs.K8sServiceAccount.Key
	})
	return rsaPEM, rsaErr
}
