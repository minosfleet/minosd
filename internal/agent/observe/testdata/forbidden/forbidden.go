// Package forbidden reads what the agent must never read: it is read by the
// Talos type-set test, to show that the test sees each of these. Nothing
// builds or runs it.
package forbidden

import (
	"context"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
)

func reads(ctx context.Context, c *client.Client) {
	_, _ = safe.StateListAll[*k8s.StaticPod](ctx, c.COSI)
	_, _ = safe.StateListAll[*k8s.Manifest](ctx, c.COSI)
	_, _ = safe.StateGetByID[*k8s.KubeletSpec](ctx, c.COSI, k8s.KubeletID)
	_, _ = c.Kubeconfig(ctx)
}
