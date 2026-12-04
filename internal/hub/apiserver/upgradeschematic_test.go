package apiserver

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

const namedSchematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"

func (f *upFixture) createWith(edit func(b *server.UpgradeRequestCreate)) server.CreateUpgradeRequestResponseObject {
	f.t.Helper()
	b := &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"}
	edit(b)
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1", Body: b})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

// A named schematic is kept with its acknowledgement, read back, and given
// in the offer; without one the offer names none.
func TestANamedSchematicTravelsToTheAgent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		schematic *string
		override  *bool
	}{
		{"none", nil, nil},
		{"named, not acknowledged", ptr(namedSchematic), nil},
		{"named and acknowledged", ptr(namedSchematic), ptr(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpFixture(t)
			resp := f.createWith(func(b *server.UpgradeRequestCreate) { b.Schematic, b.SchematicOverride = tc.schematic, tc.override })
			ok, isOK := resp.(server.CreateUpgradeRequest201JSONResponse)
			if !isOK {
				t.Fatalf("not created: %+v", resp)
			}
			wantOverride := tc.override != nil && *tc.override
			if !eqPtr(ok.Body.Schematic, tc.schematic) || ok.Body.SchematicOverride != wantOverride {
				t.Errorf("created: schematic %v, override %v", ok.Body.Schematic, ok.Body.SchematicOverride)
			}
			got, err := f.s.GetUpgradeRequest(f.ctx, server.GetUpgradeRequestRequestObject{ClusterId: "cl-1", Id: ok.Body.Id})
			if err != nil {
				t.Fatal(err)
			}
			read := got.(server.GetUpgradeRequest200JSONResponse)
			if !eqPtr(read.Schematic, tc.schematic) || read.SchematicOverride != wantOverride {
				t.Errorf("read: schematic %v, override %v", read.Schematic, read.SchematicOverride)
			}
			f.write(func(q store.Queries) error {
				offer, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
				want := ""
				if tc.schematic != nil {
					want = *tc.schematic
				}
				if offer.GetRequest() != ok.Body.Id || offer.GetSchematic() != want || offer.GetSchematicOverride() != wantOverride {
					t.Errorf("offer: %v", offer)
				}
				return err
			})
		})
	}
}

// The schematic's form and its acknowledgement without one are refused
// with their rules, before anything is kept.
func TestASchematicOutOfItsFormIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name      string
		schematic *string
		override  *bool
		rule      server.UpgradeCreateRule
	}{
		{"upper case", ptr(strings.ToUpper(namedSchematic)), nil, server.UpgradeRuleNotASchematic},
		{"short", ptr(namedSchematic[:63]), ptr(true), server.UpgradeRuleNotASchematic},
		{"long", ptr(namedSchematic + "0"), nil, server.UpgradeRuleNotASchematic},
		{"empty", ptr(""), nil, server.UpgradeRuleNotASchematic},
		{"acknowledged without a schematic", nil, ptr(true), server.UpgradeRuleOverrideWithoutSchematic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpFixture(t)
			resp := f.createWith(func(b *server.UpgradeRequestCreate) { b.Schematic, b.SchematicOverride = tc.schematic, tc.override })
			r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse)
			if !ok || r.Rule == nil || *r.Rule != tc.rule {
				t.Fatalf("%+v, want the rule %s", resp, tc.rule)
			}
			f.write(func(q store.Queries) error {
				rows, err := q.ListUpgradeRequests(f.ctx, "cl-1")
				if len(rows) != 0 {
					t.Errorf("kept: %+v", rows)
				}
				return err
			})
		})
	}
}

// An agent whose Hello did not say that it takes a named schematic is
// never given a request that names one: the create is refused, and one made
// while a later session said it is not offered to a session that does not.
func TestANamedSchematicOnlyToAnAgentThatTakesIt(t *testing.T) {
	f := newUpFixture(t)
	f.noSchematic = true
	f.hello(true)
	resp := f.createWith(func(b *server.UpgradeRequestCreate) { b.Schematic = ptr(namedSchematic) })
	if c, ok := resp.(server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotNameSchematic {
		t.Fatalf("a named schematic to an agent that does not say it: %+v", resp)
	}
	// A request without a schematic still goes to that agent.
	if _, ok := f.createWith(func(*server.UpgradeRequestCreate) {}).(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Fatal("a request without a schematic was not made")
	}
	f.write(func(q store.Queries) error {
		offer, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if offer == nil || offer.GetSchematic() != "" {
			t.Errorf("the request without a schematic: %v", offer)
		}
		return err
	})

	g := newUpFixture(t)
	r := g.createWith(func(b *server.UpgradeRequestCreate) { b.Schematic = ptr(namedSchematic) })
	made, ok := r.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("not created: %+v", r)
	}
	g.noSchematic = true
	g.hello(true)
	g.write(func(q store.Queries) error {
		offer, _, _, err := g.link.Offer(g.ctx, q, "cl-1", g.epoch, g.clock)
		if offer != nil {
			t.Errorf("offered to a session that does not take a schematic: %v", offer)
		}
		return err
	})
	g.noSchematic = false
	g.hello(true)
	g.write(func(q store.Queries) error {
		offer, _, _, err := g.link.Offer(g.ctx, q, "cl-1", g.epoch, g.clock)
		if offer.GetRequest() != made.Body.Id || offer.GetSchematic() != namedSchematic {
			t.Errorf("not offered to a session that takes it: %v", offer)
		}
		return err
	})
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
