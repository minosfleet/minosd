// Package forbidden reads what the agent must never read: it is read by the
// Talos type-set test, to show that the test sees each of these. Nothing
// builds or runs it.
package forbidden

import (
	"context"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"google.golang.org/protobuf/types/known/emptypb"
)

func reads(ctx context.Context, c *client.Client) {
	_, _ = safe.StateListAll[*k8s.StaticPod](ctx, c.COSI)
	_, _ = safe.StateListAll[*k8s.Manifest](ctx, c.COSI)
	_, _ = safe.StateGetByID[*k8s.KubeletSpec](ctx, c.COSI, k8s.KubeletID)
	_, _ = c.Kubeconfig(ctx)
	// The discovered endpoints: the machines' own words about themselves.
	_, _ = safe.StateGetByID[*k8s.Endpoint](ctx, c.COSI, k8s.ControlPlaneDiscoveredEndpointsID)
	_, _ = safe.StateGetByID[*k8s.Endpoint](ctx, c.COSI, id(ctx))
	byID := safe.StateGetByID[*k8s.Endpoint]
	_, _ = byID(ctx, c.COSI, k8s.ControlPlaneAPIServerEndpointsID)
	// The same call through the embedded gRPC client.
	_, _ = c.MachineClient.Kubeconfig(ctx, &emptypb.Empty{})
	// A file other than the kernel's release, and a path made at run time.
	_, _ = c.Read(ctx, "/etc/shadow")
	_, _ = c.Read(ctx, path(ctx))
	// The gRPC call with another file in place.
	_, _ = c.MachineClient.Read(ctx, &machine.ReadRequest{Path: "/etc/kubernetes/kubelet.conf"})
	// A request made elsewhere: its path is not seen.
	req := &machine.ReadRequest{Path: kernel}
	_, _ = c.MachineClient.Read(ctx, req)
	// A request in place whose path is not a constant.
	_, _ = c.MachineClient.Read(ctx, &machine.ReadRequest{Path: path(ctx)})
	// A method value: no call of a selector to judge.
	read := c.MachineClient.Read
	_, _ = read(ctx, &machine.ReadRequest{Path: kernel})
	// A call that passes a function's results.
	_, _ = c.MachineClient.Read(request(ctx))
}

func request(ctx context.Context) (context.Context, *machine.ReadRequest) {
	return ctx, &machine.ReadRequest{Path: "/proc/self/environ"}
}

const kernel = "/proc/sys/kernel/osrelease"

func path(context.Context) string { return "/proc/self/environ" }

func id(context.Context) string { return "discovery" }
