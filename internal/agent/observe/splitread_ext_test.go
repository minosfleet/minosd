package observe_test

import (
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// splitRead is a fake's configuration as the agent's readers give it
// (observe.ReadConfig): bounded, split, a text Talos's loader does not read
// failing as agentdocs.ErrUnreadable.
func splitRead(raw []byte, err error) (agentdocs.Machine, error) {
	if err != nil {
		return agentdocs.Machine{}, err
	}
	return observe.ReadConfigBytes(raw)
}
