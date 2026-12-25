package intentview

import (
	"context"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// OverContract says why a text or a layer does not stand over the defaults
// of a contract, as the Talos of the machines it reaches judges it
// (Validate); "" when each does. A version this hub does not validate for is
// tried as validate.LineFor says; where none is known, the contract's own
// line is.
func OverContract(ctx context.Context, contract, text string, layers []SetLayer, machines []server.Machine) (string, error) {
	try := func(what, text string, target *server.IntentLayerTarget) (string, error) {
		if text == "" {
			return "", nil
		}
		reached := machines
		if target != nil {
			var bad string
			if reached, _, bad = reach(target, machines); bad != "" {
				return bad, nil
			}
		}
		var lines []string
		for _, m := range reached {
			if _, ok := validate.LineOf(m.Versions.Talos); ok {
				lines = append(lines, validate.LineFor(m.Versions.Talos, contract))
			}
		}
		if len(lines) == 0 {
			lines = []string{contract}
		}
		req := server.IntentValidationRequest{Patches: text, Target: target, TalosLines: &lines}
		v, detail, err := Validate(ctx, req, machines, nil, Config{Contract: contract})
		if err != nil || detail != "" {
			return detail, err
		}
		for _, l := range v.Lines {
			for _, p := range l.Problems {
				if p.Severity != server.IntentValidationError {
					continue
				}
				at := what
				if p.Line != nil {
					at = fmt.Sprintf("%s, line %d", what, *p.Line)
				}
				return fmt.Sprintf("over the defaults of Talos %s: %s: %s", contract, at, p.Message), nil
			}
		}
		return "", nil
	}
	if why, err := try("the text", text, nil); err != nil || why != "" {
		return why, err
	}
	for _, l := range layers {
		t, _, err := StoredTarget(l.Target)
		if err != nil {
			return "", fmt.Errorf("layer %s: %w", l.ID, err)
		}
		if why, err := try("the layer "+l.ID, l.Patches, &t); err != nil || why != "" {
			return why, err
		}
	}
	return "", nil
}
