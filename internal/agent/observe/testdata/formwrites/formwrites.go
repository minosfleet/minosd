// Package formwrites writes through the packages a form puts together
// and the forms' no-write test does not walk: the agent's Secret for the
// hub, its Lease, and the link. The test must see each, from a form's root
// and from the observe mode's own.
package formwrites

import (
	"context"

	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Writes saves an identity, runs the Lease's terms, and dials the hub.
func Writes(ctx context.Context, c kube.Clients) {
	_ = (&kube.IdentityStore{Client: c.Secrets, Name: kube.LinkSecret}).Save(ctx, nil)
	_ = (&kube.Holder{Client: c.Leases, Name: kube.Lease}).Run(ctx, func(context.Context) {})
	_, _ = linkclient.New(linkclient.Config{})
}
