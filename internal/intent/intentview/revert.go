package intentview

import (
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// RevertProblem is a refused revert as the API says it: the reason and the
// path or layer, never a value.
func RevertProblem(base server.Problem, err error) server.IntentRevertProblem {
	p := server.IntentRevertProblem{Type: base.Type, Title: base.Title, Status: base.Status, Detail: base.Detail}
	var re *core.RevertError
	if errors.As(err, &re) {
		r := server.IntentRevertRefusal(re.Reason)
		p.RevertRefusal = &r
		if re.Path != nil {
			if re.Path.Layer != "" {
				l := re.Path.Layer
				p.LayerId = &l
			}
			if re.Path.Document != "" {
				d, path := re.Path.Document, re.Path.Path.Path
				p.Document, p.Path = &d, &path
			}
		}
	}
	return p
}
