package apply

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

// ownersPart is the text a comparison of the machine reads (compare): the
// owner's part of raw; raw itself when it does not load, for the tests that
// plant such a text.
func ownersPart(raw []byte) []byte {
	m, err := observe.ReadConfigBytes(raw)
	if err != nil {
		return raw
	}
	out, err := m.Bytes()
	if err != nil {
		return raw
	}
	return out
}
