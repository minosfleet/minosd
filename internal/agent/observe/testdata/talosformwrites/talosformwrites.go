// Package talosformwrites does from a form talos's root what the form must
// never do: it asks for the administrator's kubeconfig, applies a machine
// configuration, writes the digest key to a file of the agent's
// directory, keeps the key in the pod's Secret, and makes the link with
// a store the form does not name. The test of the form talos must see
// each.
package talosformwrites

import (
	"context"
	"os"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Writes does each of those once.
func Writes(ctx context.Context, c *client.Client, key []byte) {
	_, _ = c.Kubeconfig(ctx)
	_, _ = c.ApplyConfiguration(ctx, &machine.ApplyConfigurationRequest{})
	_ = os.WriteFile("/var/lib/minosd-agent/digest-key", key, 0o600)
	_ = &observe.SecretKeyStore{}
	_ = &linkclient.MemoryStore{}
}
