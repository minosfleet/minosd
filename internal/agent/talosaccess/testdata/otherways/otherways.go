// Package otherways uses every way the static test of talosaccess guards,
// each the number of times that test counts: it is read by that test, to
// show that it sees each. Nothing builds or runs it.
package otherways

import (
	"context"
	"crypto/rand"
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
	// machined's socket: the path, the option, a unix target as text (3).
	_ = constants.MachineSocketPath
	_ = client.WithUnixSocket("/x")
	_ = "unix:///x"
	// The mint: the method with its request, and its method name (3).
	_, _ = c.GenerateClientConfiguration(ctx, &machine.GenerateClientConfigurationRequest{})
	_ = machine.MachineService_GenerateClientConfiguration_FullMethodName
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
}
