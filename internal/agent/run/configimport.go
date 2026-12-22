package run

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// configImport asks the hub, once a period after the snapshot, for a config
// import an operator asked for, and sends its read: each machine's
// configuration as ReadImport gives it, one machine per call. It reads only
// machines of the snapshot just published, by the addresses the snapshot
// names them by: an address the offer names and the snapshot does not is
// not read, and is sent as unreachable. Nothing is asked when the owner
// forbade imports on the agent's Deployment, when there is no ReadImport,
// or when the session's hub does not take imports.
func (a *Agent) configImport(ctx context.Context, machines []string) (wait time.Duration, ended bool) {
	if a.cfg.ReadImport == nil || a.cfg.ConfigImport != linkclient.ConfigImportAllowed || !a.configImports || !a.session {
		return 0, false
	}
	var (
		offer linkclient.ConfigImportOffer
		ok    bool
	)
	err := a.call(func() (err error) {
		offer, ok, err = a.cfg.Link.ConfigImportPoll(ctx, a.epoch, a.stream)
		return err
	})
	if done, w, ended := a.importAnswer(ctx, "asking for a config import", err); done {
		return w, ended
	}
	if !ok {
		return 0, false
	}
	if a.importRefused.request == offer.Request && a.importRefused.times >= importTries {
		return 0, false // said when it was refused
	}
	asked := offer.Machines
	if len(asked) == 0 {
		asked = machines
	}
	var read, unknown []string
	for _, m := range asked {
		if slices.Contains(machines, m) {
			read = append(read, m)
		} else {
			unknown = append(unknown, m)
		}
	}
	a.log.Info("agent: an operator asked for the machines' configurations; reading them", "import", offer.Request, "machines", len(read), "notInTheSnapshot", len(unknown))
	got, tooLarge := a.cfg.ReadImport(ctx, read, offer.Contract, a.importIntent(ctx))
	if ctx.Err() != nil {
		return 0, true
	}
	if tooLarge {
		err := a.call(func() error {
			return a.cfg.Link.ConfigImportRead(ctx, a.epoch, a.stream, offer.Request, nil, 0)
		})
		a.noteImport(offer.Request, err)
		_, w, ended := a.importAnswer(ctx, "saying the config import is too large", err)
		return w, ended
	}
	for _, m := range unknown {
		got = append(got, linkclient.ConfigImportMachine{Machine: m, Reason: linkclient.ImportUnreachable})
	}
	for i := range got {
		m := got[i]
		err := a.call(func() error {
			return a.cfg.Link.ConfigImportRead(ctx, a.epoch, a.stream, offer.Request, &m, uint32(len(got)))
		})
		a.noteImport(offer.Request, err)
		if done, w, ended := a.importAnswer(ctx, "sending a config import", err); done {
			return w, ended
		}
	}
	a.log.Info("agent: the hub took the config import", "import", offer.Request, "machines", len(got))
	return 0, false
}

// importTries is how often the agent sends the read of one import the hub
// refuses for what it carries. The hub gives an import again while it is
// open; a second read answers a refusal that came of a part of the first
// arriving late, and a third would be refused as the second was.
const importTries = 2

// noteImport counts the refusals of an import's read.
func (a *Agent) noteImport(request string, err error) {
	if !errors.Is(err, linkclient.ErrImportRefused) {
		return
	}
	if a.importRefused.request != request {
		a.importRefused.request, a.importRefused.times = request, 0
	}
	if a.importRefused.times++; a.importRefused.times == importTries {
		a.log.Warn("agent: the hub refused the config import's read again; the machines are not read for it any more", "import", request)
	}
}

// importAnswer acts on the error of an import call: done says that the
// import stops here; ended that the step ends with wait.
func (a *Agent) importAnswer(ctx context.Context, what string, err error) (done bool, wait time.Duration, ended bool) {
	switch {
	case err == nil:
		return false, 0, false
	case ctx.Err() != nil:
		return true, 0, true
	case errors.Is(err, linkclient.ErrUnimplemented):
		// A hub of a version without the import calls: asked again in the
		// next session only.
		a.configImports = false
		return true, 0, false
	case errors.Is(err, linkclient.ErrImportUnknown):
		a.log.Info("agent: the hub no longer follows the config import; nothing more of it is sent")
		return true, 0, false
	case errors.Is(err, linkclient.ErrFenced):
		a.session = false
		a.cfg.Link.Close()
		a.say(slog.LevelInfo, StateConnecting, "the hub answered Fenced while "+what+": the session is no longer this agent's; asking for a new one")
		return true, a.fail(), true
	case final(err):
		return true, a.stop(ctx, err), true
	}
	if errors.Is(err, linkclient.ErrNoIdentity) {
		a.identity = false
	}
	a.log.Warn("agent: the config import could not be done in this period", "while", what, "error", err.Error(), "hint", hint(err))
	return true, 0, false
}

// importIntent is the cluster's intent of the settings form, read from the
// hub for an import's machines to be rendered from it; nil when the
// session's hub gives this agent no intent of that form, when there is
// none, or when it cannot be read: the import goes on without renderings.
func (a *Agent) importIntent(ctx context.Context) *linkclient.Intent {
	if !a.settings {
		return nil
	}
	var (
		in linkclient.Intent
		ok bool
	)
	err := a.call(func() (err error) {
		in, ok, err = a.cfg.Link.Intent(ctx, a.epoch, a.stream)
		return err
	})
	if err != nil || !ok || !in.Settings {
		return nil
	}
	return &in
}
