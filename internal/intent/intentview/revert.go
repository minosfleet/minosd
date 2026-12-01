package intentview

import (
	"encoding/json"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// What the machines had before an apply, as an apply request keeps it: the
// paths of the reports current when it was asked for, with whether some
// machine had the field. Paths and states only, never a value.

type beforeJSON struct {
	Complete bool         `json:"complete"`
	Paths    []beforePath `json:"paths"`
}

type beforePath struct {
	LayerID  string `json:"layerId,omitempty"`
	Document string `json:"document"`
	Path     string `json:"path"`
	Present  bool   `json:"present"`
}

// BeforeOf makes what an apply request keeps from the reports of the
// cluster's machines: complete only when every machine has a report
// against the set the request applies (version and digest). A path is
// present when some machine names it in a state other than absent.
func BeforeOf(machineIDs []string, reports map[string][]server.IntentPathResult, current map[string]bool) (string, error) {
	out := beforeJSON{Complete: true, Paths: []beforePath{}}
	at := map[core.PartPath]int{}
	for _, id := range machineIDs {
		entries, ok := reports[id]
		if !ok || !current[id] {
			out.Complete = false
			continue
		}
		for _, e := range entries {
			k := core.PartPath{Layer: deref(e.LayerId), Path: core.Path{Document: e.Document, Path: e.Path}}
			i, seen := at[k]
			if !seen {
				i = len(out.Paths)
				at[k] = i
				out.Paths = append(out.Paths, beforePath{LayerID: k.Layer, Document: e.Document, Path: e.Path})
			}
			if e.State != server.IntentAbsent {
				out.Paths[i].Present = true
			}
		}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// ParseBefore reads what an apply request kept; "" (a request asked
// before the hub kept it) is nil: the hub knows nothing of the machines.
func ParseBefore(js string) (*core.Before, error) {
	if js == "" {
		return nil, nil
	}
	var in beforeJSON
	if err := json.Unmarshal([]byte(js), &in); err != nil {
		return nil, err
	}
	b := &core.Before{Complete: in.Complete, Present: map[core.PartPath]bool{}}
	for _, p := range in.Paths {
		b.Present[core.PartPath{Layer: p.LayerID, Path: core.Path{Document: p.Document, Path: p.Path}}] = p.Present
	}
	return b, nil
}

// ErrChoices says that the request names one path twice.
var ErrChoices = errors.New("intentview: a path is chosen for twice")

// RevertChoices are the request's choices as the plan takes them.
func RevertChoices(in *[]server.IntentRevertChoice) (map[core.PartPath]core.RevertChoice, error) {
	out := map[core.PartPath]core.RevertChoice{}
	if in == nil {
		return out, nil
	}
	for _, c := range *in {
		k := core.PartPath{Layer: deref(c.LayerId), Path: core.Path{Document: c.Document, Path: c.Path}}
		if _, twice := out[k]; twice {
			return nil, ErrChoices
		}
		out[k] = core.RevertChoice{Action: core.RevertAction(c.Action), Value: deref(c.Value)}
	}
	return out, nil
}

// RevertPaths are a plan's entries as the API reads them.
func RevertPaths(entries []core.RevertEntry) []server.IntentRevertPath {
	out := make([]server.IntentRevertPath, 0, len(entries))
	for _, e := range entries {
		p := server.IntentRevertPath{Document: e.Document, Path: e.Path.Path, Action: server.IntentRevertAction(e.Action)}
		if e.Layer != "" {
			id := e.Layer
			p.LayerId = &id
		}
		if e.Chosen != "" {
			c := server.IntentRevertChoiceAction(e.Chosen)
			p.Chosen = &c
		}
		out = append(out, p)
	}
	return out
}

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
