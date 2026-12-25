package intentview

import (
	"context"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
)

// OverContract says why a text or a layer does not stand over the defaults
// of a contract, as Talos of that line judges it (Validate); "" when
// each does. A line this hub does not validate for is not tried.
func OverContract(ctx context.Context, contract, text string, layers []SetLayer, machines []server.Machine) (string, error) {
	try := func(what, text string, target *server.IntentLayerTarget) (string, error) {
		if text == "" {
			return "", nil
		}
		v, detail, err := Validate(ctx, server.IntentValidationRequest{Patches: text, Target: target, TalosLines: &[]string{contract}}, machines, nil, Config{Contract: contract})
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
