package apiserver

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A request carries to the agent the digest of the values each of its
// machines was compared with, in every form: of the current version's
// comparisons only, and of no machine the request does not reach.
func TestARequestIsBoundToTheValuesItsMachinesWereComparedWith(t *testing.T) {
	digest := func(c string) string { return "0123456789abcdef:" + strings.Repeat(c, 64) }
	for form := range handForms {
		t.Run(string(form), func(t *testing.T) {
			t.Parallel()
			h := handHub(t, form, "role")
			compared := func(id, values string) {
				t.Helper()
				reached := []string{"ly-1"}
				h.handReport(form, id, server.IntentDiffers, reached, h.clock)
				h.write(func(q store.Queries) error {
					r, err := q.GetIntentReport(h.ctx, id)
					if err != nil {
						return err
					}
					r.ValuesDigest = values
					return q.PutIntentReport(h.ctx, r)
				})
			}
			compared(h.ids[0], digest("a"))
			compared(h.ids[1], digest("b"))
			boundTo := func(version int64, ids ...string) map[string]string {
				t.Helper()
				var out map[string]string
				h.write(func(q store.Queries) error {
					cur, _, err := readIntentSet(h.ctx, q, "cl-1")
					if err != nil {
						return err
					}
					cur.Version = version
					machines, err := clusterMachines(h.ctx, q, "cl-1")
					if err != nil {
						return err
					}
					row, err := comparedValues(h.ctx, q, cur, machines, ids)
					if err != nil || !row.Valid {
						return err
					}
					if err := json.Unmarshal([]byte(row.String), &out); err != nil {
						return err
					}
					offered, err := valuesOf(store.ApplyRequest{ShownValues: row})
					if len(offered) != len(out) {
						t.Errorf("the offer names %v of %v", offered, out)
					}
					return err
				})
				return out
			}
			if got, want := boundTo(1), map[string]string{"10.5.0.2": digest("a"), "10.5.0.3": digest("b")}; !maps.Equal(got, want) {
				t.Errorf("every machine: %v, want %v", got, want)
			}
			if got, want := boundTo(1, h.ids[1]), map[string]string{"10.5.0.3": digest("b")}; !maps.Equal(got, want) {
				t.Errorf("one machine: %v, want %v", got, want)
			}
			if got := boundTo(2); got != nil {
				t.Errorf("by comparisons of an earlier version: %v, want none", got)
			}
			h.write(func(q store.Queries) error {
				r, err := q.GetIntentReport(h.ctx, h.ids[1])
				if err != nil {
					return err
				}
				was := r.IntentDigest
				r.IntentDigest = "sha256:" + strings.Repeat("e", 64)
				if err := q.PutIntentReport(h.ctx, r); err != nil {
					return err
				}
				cur, _, err := readIntentSet(h.ctx, q, "cl-1")
				if err != nil {
					return err
				}
				machines, err := clusterMachines(h.ctx, q, "cl-1")
				if err != nil {
					return err
				}
				row, err := comparedValues(h.ctx, q, cur, machines, h.ids[1:2])
				if err != nil {
					return err
				}
				if row.Valid {
					t.Errorf("a comparison with another text of the version: %v, want none", row.String)
				}
				r.IntentDigest = was
				return q.PutIntentReport(h.ctx, r)
			})
			compared(h.ids[1], "")
			if got, want := boundTo(1), map[string]string{"10.5.0.2": digest("a")}; !maps.Equal(got, want) {
				t.Errorf("an agent without a digest: %v, want %v", got, want)
			}
		})
	}
}

// The request itself, and the offer of it, hold the digests.
func TestAnOfferCarriesTheValuesOfItsRequest(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.agentSays(true)
	h.handVersion(server.IntentFormPatches, 1)
	h.handReport(server.IntentFormPatches, h.ids[0], server.IntentMatches, nil, h.clock)
	h.write(func(q store.Queries) error {
		r, err := q.GetIntentReport(h.ctx, h.ids[0])
		if err != nil {
			return err
		}
		r.ValuesDigest = "0123456789abcdef:" + strings.Repeat("a", 64)
		return q.PutIntentReport(h.ctx, r)
	})
	h.made(h.create())
	o := h.offer()
	if o == nil || len(o.GetValues()) != 1 || o.GetValues()[0].GetMachine() != "10.5.0.2" || o.GetValues()[0].GetDigest() != "0123456789abcdef:"+strings.Repeat("a", 64) {
		t.Errorf("the offer's values: %v", o.GetValues())
	}
}

// A path that differs from a new version is the save's doing, unless the
// agent says that the machine held another value there at its last
// comparison: then an apply asks before it overwrites it, in every form.
// An apply asked before that comparison, which the agent refused because of
// the change, hides nothing: the next one asks.
func TestAHandChangeAroundASaveIsAskedAbout(t *testing.T) {
	const at = "v1alpha1\x00" + `machine.sysctls."net.core.somaxconn"`
	for form := range handForms {
		for name, c := range map[string]struct {
			moved   map[string]bool
			refused bool
			want    bool
		}{
			"the save alone":         {nil, false, false},
			"changed on the machine": {map[string]bool{at: true}, false, true},
			"another path of it":     {map[string]bool{at + "x": true}, false, false},
			"after a refused apply":  {map[string]bool{at: true}, true, true},
		} {
			if c.refused && form != server.IntentFormPatches {
				continue // no other form is applied before its comparison
			}
			t.Run(string(form)+", "+name, func(t *testing.T) {
				h := handHub(t, form, "role")
				reached := []string{"ly-1"}
				for _, id := range h.ids {
					h.handReport(form, id, server.IntentMatches, reached, h.clock.Add(-2*time.Minute))
				}
				h.handVersion(form, 2)
				if c.refused {
					r := h.made(h.createVersion(2))
					h.endWith(r.Id, []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "refused", Reason: "noChange"},
						{Machine: "10.5.0.3", State: "refused", Reason: "changedSinceCompared"}})
					h.clock = h.clock.Add(30 * time.Second)
				}
				h.handReport(form, h.ids[0], server.IntentMatches, reached, h.clock)
				h.handMoved(form, h.ids[1], server.IntentDiffers, reached, h.clock, c.moved)
				var paths string
				h.write(func(q store.Queries) error {
					r, err := q.GetIntentReport(h.ctx, h.ids[1])
					paths = r.Paths
					return err
				})
				if got := strings.Contains(paths, `"changedOnMachine":true`); got != c.want {
					t.Errorf("marked %v, want %v: %s", got, c.want, paths)
				}
				resp := h.createVersion(2)
				no, refused := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
				if asked := refused && no.Warnings != nil && slices.Contains(*no.Warnings, server.ApplyWarningOverwritesChange); asked != c.want {
					t.Errorf("asked %v, want %v: %#v", asked, c.want, resp)
				}
			})
		}
	}
}
