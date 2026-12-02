package run

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Updater is the agent update of the manage build (cmd/minosd-agent,
// manage_on.go, over internal/agent/apply): it reads the image of the
// agent's own container, and changes it to an image the hub offers, or
// refuses with a word of a closed list. The observe build has none: its
// agent says no image and takes no update.
type Updater interface {
	// Image reads the image the agent runs from its own Deployment.
	Image(ctx context.Context) (string, error)
	// Update changes the image of the agent's own container to image;
	// refused is "" when the change was taken, or why nothing was changed.
	Update(ctx context.Context, image string) (refused string)
}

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
// with an Updater.
func (a *Agent) updates() bool { return a.manage() && a.cfg.Update != nil }

// ownImage reads the image the agent runs, for its Hello: only when it
// takes updates; "" when it cannot be read.
func (a *Agent) ownImage(ctx context.Context) string {
	if !a.updates() {
		return ""
	}
	rctx, cancel := context.WithTimeout(ctx, imageRead)
	defer cancel()
	image, err := a.cfg.Update.Image(rctx)
	if err != nil {
		a.log.Warn("agent: the image of the agent's own Deployment could not be read; the hub is told none and offers no update", "error", err.Error())
		return ""
	}
	return image
}

// update runs an agent update the hub offered, and keeps its report.
func (a *Agent) update(ctx context.Context, offer linkclient.UpdateOffer) {
	refused := refusedNoUpdater
	if a.updates() {
		refused = a.cfg.Update.Update(ctx, offer.Image)
	}
	if refused == "" {
		a.log.Info("agent: an agent update was taken: the image of the agent's own Deployment was changed, and this pod is replaced by one of the new image", "request", offer.Request, "image", offer.Image)
	} else {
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
