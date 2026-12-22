//go:build !manage

package main

import (
	"errors"
	"log/slog"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/run"
)

// upgradesKubernetes: the observe build runs no upgrade request.
const upgradesKubernetes = false

// upgradeSteps: the observe build runs no upgrade request, in steps or
// otherwise.
const upgradeSteps = false

// buildKind names this build in the start line.
const buildKind = "observe"

// errObserveOnly is why this build refuses the manage mode.
var errObserveOnly = errors.New("this image of the agent observes only and holds no code that changes a machine: --mode=manage needs the manage image, minosd-agent-manage")

// newEngine refuses: this build has no engine. The agent does not start,
// so that an owner who asked for the manage mode is not left with an
// agent that silently observes.
func newEngine(*slog.Logger, bool, *compare.Memory) (run.Applier, error) { return nil, errObserveOnly }

// newUpdater refuses: this build has no agent update. It is asked only in
// the manage mode, which this build refuses before.
func newUpdater() (run.Updater, error) { return nil, errObserveOnly }

// newUpgrader refuses: this build runs no upgrade request. It is asked
// only in the manage mode, which this build refuses before.
func newUpgrader(*slog.Logger) (run.Upgrader, error) { return nil, errObserveOnly }
