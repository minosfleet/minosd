package run

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Updater is the agent update of the manage build (cmd/minosd-agent,
// manage_on.go, over internal/agent/apply): it reads the image of the
// agent's own pod, and changes the image of its own container to an image the hub offers, or
// refuses with a word of a closed list. The observe build has none: its
// agent says no image and takes no update.
type Updater interface {
	// Image reads the image the agent runs: its own pod's, once its
	// Deployment is read as attach's.
	Image(ctx context.Context) (string, error)
	// Update changes the image of the agent's own container to image,
	// whose signature bundle the hub relayed; refused is "" when the change
	// was taken, UpdateUnknown when it may have been, or why nothing was
	// changed.
	Update(ctx context.Context, image string, bundle []byte) (refused string)
}

// UpdateUnknown is what Update returns when whether the change was made is
// not known (its answer lost, or not the one expected): the agent reports
// nothing, and acts as one that took it.
const UpdateUnknown = "-"

// imageRead bounds the read of the agent's own image before a Hello.
const imageRead = 10 * time.Second

// refusedNoUpdater is the refusal of an update by an agent that has no
// Updater: it observes, as far as an update goes.
const refusedNoUpdater = "observeMode"

// pendingUpdate is the report of an agent update that the hub has not
// taken yet, in the session the update was offered in.
type pendingUpdate struct {
	request, refused string
	tries            int
}

// updates says that the agent takes an agent update: in the manage mode,
// with an Updater, and not after it took one.
func (a *Agent) updates() bool { return a.manage() && a.cfg.Update != nil && !a.updated }

// ownImage reads the image the agent runs, for its Hello: only when it
// takes updates; "" when it cannot be read. A process that took an update
// says none: its Deployment names the new image, which it does not run.
func (a *Agent) ownImage(ctx context.Context) string {
	if !a.updates() {
		return ""
	}
	rctx, cancel := context.WithTimeout(ctx, imageRead)
	defer cancel()
	image, err := a.cfg.Update.Image(rctx)
	if err != nil {
		a.log.Warn("agent: the image of the agent's own pod could not be read; the hub is told none and offers no update", "error", err.Error())
		return ""
	}
	return image
}

// update runs an agent update the hub offered, and keeps its report.
func (a *Agent) update(ctx context.Context, offer linkclient.UpdateOffer) {
	refused := refusedNoUpdater
	if a.updates() {
		refused = a.cfg.Update.Update(ctx, offer.Image, offer.Bundle)
	}
	if refused == "" || refused == UpdateUnknown {
		// This process serves no more: it takes no update and asks for no
		// apply request, and once its report is taken or dropped it ends
		// its term and gives the Lease up (retireDue), so that
		// neither its word nor a run of its own outlives the change and a
		// pod of the Deployment's current template, or one of the old image
		// still running, serves. It serves again only when the Deployment
		// names the image it runs (Rejoin).
		a.updated = true
	}
	switch refused {
	case UpdateUnknown:
		a.log.Warn("agent: an agent update was asked of the cluster and whether the image changed is not known (its answer was lost or not the one expected), so nothing is reported, nothing more is taken, and this pod gives the agent's Lease up to another pod until its Deployment is read to name the image it runs", "request", offer.Request, "image", offer.Image)
		return
	case "":
		a.log.Info("agent: an agent update was taken: the image of the agent's own Deployment was changed; this pod serves no more and the pods are replaced by ones of the new image", "request", offer.Request, "image", offer.Image)
	default:
		a.log.Warn("agent: an agent update was refused; nothing was changed", "request", offer.Request, "image", offer.Image, "refused", refused)
	}
	a.updateReport = &pendingUpdate{request: offer.Request, refused: refused}
}

// reportUpdate sends the report of an agent update. One the hub does not
// take is tried again at the next steps, a few times, then dropped: the
// hub fails an update it hears nothing of.
func (a *Agent) reportUpdate(ctx context.Context) (time.Duration, bool) {
	p := a.updateReport
	if p == nil {
		return 0, false
	}
	if !a.agentUpdates {
		a.updateReport = nil
		return 0, false
	}
	err := a.call(func() error {
		return a.cfg.Link.ReportUpdate(ctx, a.epoch, a.stream, p.request, p.refused)
	})
	switch {
	case err == nil:
		a.updateReport = nil
		return 0, false
	case errors.Is(err, linkclient.ErrApplyUnknown), errors.Is(err, linkclient.ErrReportRefused):
		a.log.Warn("agent: the hub did not take the report of the agent update; it is reported no more", "request", p.request)
		a.updateReport = nil
		return 0, false
	}
	done, w, ended := a.applyAnswer(ctx, "reporting an agent update", err)
	if p.tries++; p.tries >= applyEndRefusals || (done && !ended && a.noApply) {
		a.log.Warn("agent: the report of the agent update was not taken; it is dropped", "request", p.request)
		a.updateReport = nil
	}
	return w, ended
}
