// Package otherways uses every way the static test of talosaccess guards,
// each the number of times that test counts: it is read by that test, to
// show that it sees each. Nothing builds or runs it.
package otherways

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"

	sx509 "github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/constants"
)

func ways(ctx context.Context, c *client.Client, cfg config.Provider, v1 *v1alpha1.Config) {
	// machined's socket: the path, the option, a unix target as text, the
	// path built of constants (4).
	_ = constants.MachineSocketPath
	_ = client.WithUnixSocket("/x")
	_ = "unix:///x"
	_ = constants.SystemRunPath + "/machined/machine.sock"
	// The mint: the method with its request, its method name by the
	// constant and as text (4).
	_, _ = c.GenerateClientConfiguration(ctx, &machine.GenerateClientConfigurationRequest{})
	_ = machine.MachineService_GenerateClientConfiguration_FullMethodName
	_ = "/machine.MachineService/GenerateClientConfiguration"
	// The administrator's kubeconfig (1).
	_, _ = c.Kubeconfig(ctx)
	// A CA key of a machine configuration: by its method and by a field (2).
	_ = cfg.K8sAPIServerCAConfig().IssuingCA()
	_ = v1.ClusterConfig.ClusterCA
	// The secrets bundle (2).
	_, _ = secrets.NewBundleFromConfig(secrets.NewClock(), cfg)
	// A signing, by the standard library and by siderolabs/crypto (2).
	_, _ = x509.CreateCertificate(rand.Reader, nil, nil, nil, nil)
	_, _ = sx509.NewKeyPair(nil)
	// A TLS handshake of its own: by the package's function and by a
	// dialer (2).
	_, _ = tls.Dial("tcp", "x", nil)
	_, _ = (&tls.Dialer{}).DialContext(ctx, "tcp", "x")
}
