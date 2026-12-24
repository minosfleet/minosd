package apiserver

import (
	"context"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// layersHub is a hub on a fresh store with the clusters cl-1 and cl-2, a
// machine mc-1 of cl-1 and mc-2 of cl-2.
func layersHub(t *testing.T) (*Server, store.Store) { t.Helper(); return layersHubOf(t, true) }

// layersHubOf is layersHub, with whether the clusters have an intent.
func layersHubOf(t *testing.T, intents bool) (*Server, store.Store) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		for i, id := range []string{"cl-1", "cl-2"} {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: id, Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStatePending)}); err != nil {
				return err
			}
			mc := []string{"mc-1", "mc-2"}[i]
			if err := q.UpsertMachine(ctx, store.Machine{ID: mc, ClusterID: id, Doc: `{"id":"` + mc + `","clusterId":"` + id + `","hostname":"n"}`}); err != nil {
				return err
			}
			if !intents {
				continue
			}
			if _, err := q.NextClusterIntentVersion(ctx, id); err != nil {
				return err
			}
			epoch, err := seedSession(ctx, q, id, now)
			if err != nil {
				return err
			}
			if _, err := q.SetClusterAgentMode(ctx, id, store.AgentManage, true, epoch, epoch); err != nil {
				return err
			}
			if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: id, ID: "in-" + id, Form: core.FormSettings, Contract: "1.14", Version: 1, CoversBy: store.CoversImport,
				MachineIds: store.NullString(ptr(`["` + mc + `"]`)), SavedByKind: "anonymous", Etag: "e"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

func hubTarget(t *testing.T, kind string, value string) server.IntentLayerTarget {
	t.Helper()
	var tg server.IntentLayerTarget
	var err error
	switch kind {
	case "role":
		err = tg.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.MachineRole(value)})
	case "labels":
		err = tg.FromIntentLayerLabelsTarget(server.IntentLayerLabelsTarget{Kind: server.IntentLayerTargetLabels, Labels: server.IntentLayerLabels{value: "x"}})
	case "machine":
		err = tg.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: value})
	}
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

func hubIntent(t *testing.T, s *Server, cluster string) server.ClusterIntent {
	t.Helper()
	resp, err := s.GetClusterIntent(context.Background(), server.GetClusterIntentRequestObject{ClusterId: cluster})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.GetClusterIntent200JSONResponse)
	if !isOK {
		t.Fatalf("read intent: %T %+v", resp, resp)
	}
	return ok.Body
}

func hubLayer(t *testing.T, s *Server, cluster string, w server.IntentLayerWrite) server.IntentLayer {
	t.Helper()
	resp, err := s.CreateIntentLayer(context.Background(), server.CreateIntentLayerRequestObject{ClusterId: cluster, Body: &w})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.CreateIntentLayer201JSONResponse)
	if !isOK {
		t.Fatalf("create layer: %T %+v", resp, resp)
	}
	return ok.Body
}

// A layer is a difference from the intent's contract: a cluster without an
// intent takes none, and is told where to start.
func TestALayerNeedsAnIntent(t *testing.T) {
	s, db := layersHubOf(t, false)
	resp, err := s.CreateIntentLayer(context.Background(), server.CreateIntentLayerRequestObject{ClusterId: "cl-1",
		Body: &server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine: {}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := resp.(server.CreateIntentLayer409ApplicationProblemPlusJSONResponse); !ok || p.Detail == nil || *p.Detail != intent.LayerNeedsIntent {
		t.Errorf("a layer without an intent: %#v", resp)
	}
	if err := db.Read(context.Background(), func(q store.Queries) error {
		if ls, err := q.ListIntentLayers(context.Background(), "cl-1"); err != nil || len(ls) != 0 {
			t.Errorf("a refused layer is kept: %v %v", ls, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestALayerWritesTheIntentsNextVersion: an intent of layers alone is
// served without patches and digest, with the paths of its layers; every write of a layer gives the intent
// its next version, kept with the layers it had, in their order.
func TestALayerWritesTheIntentsNextVersion(t *testing.T) {
	ctx := context.Background()
	s, _ := layersHub(t)
	machine := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "machine", "mc-1"), Patches: "machine:\n  sysctls:\n    a.b: \"1\"\n"})
	in := hubIntent(t, s, "cl-1")
	if in.Version != 2 || in.Patches != nil || in.Digest != nil || in.Refused != nil {
		t.Errorf("the intent after a layer: %+v", in)
	}
	paths, err := s.ListIntentPaths(ctx, server.ListIntentPathsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	// An intent of a layer only lists the layer's paths, named by it.
	if p, ok := paths.(server.ListIntentPaths200JSONResponse); !ok || len(p.Items) != 1 || p.Items[0].LayerId == nil || *p.Items[0].LayerId != machine.Id {
		t.Errorf("the paths of an intent of a layer only: %+v", paths)
	}

	role := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine:\n  sysctls:\n    c.d: \"1\"\n", Position: ptr(int32(9))})
	if got := hubIntent(t, s, "cl-1"); got.Version != 3 || got.Etag == in.Etag {
		t.Errorf("after a second layer: %+v", got)
	}
	kept, err := s.GetClusterIntentVersion(ctx, server.GetClusterIntentVersionRequestObject{ClusterId: "cl-1", Version: 3})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := kept.(server.GetClusterIntentVersion200JSONResponse)
	if !ok || v.Layers == nil || len(*v.Layers) != 2 || (*v.Layers)[0].Id != role.Id || (*v.Layers)[1].Id != machine.Id || v.Patches != nil || v.Digest != nil {
		t.Errorf("version 3: %+v", kept)
	}

	// The same replace keeps the version; another position gives the next.
	same, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: role.Id, Params: server.ReplaceIntentLayerParams{IfMatch: `"stale"`},
		Body: &server.IntentLayerWrite{Target: role.Target, Patches: *role.Patches, Position: ptr(int32(9))}})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := same.(server.ReplaceIntentLayer200JSONResponse); !ok || r.Body.Etag != role.Etag || hubIntent(t, s, "cl-1").Version != 3 {
		t.Errorf("the same replace: %+v", same)
	}
	moved, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: role.Id, Params: server.ReplaceIntentLayerParams{IfMatch: `"` + role.Etag + `"`},
		Body: &server.IntentLayerWrite{Target: role.Target, Patches: *role.Patches}})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := moved.(server.ReplaceIntentLayer200JSONResponse); !ok || r.Body.Position != 0 || hubIntent(t, s, "cl-1").Version != 4 {
		t.Errorf("a replace that moves the layer: %+v", moved)
	}
	del, err := s.DeleteIntentLayer(ctx, server.DeleteIntentLayerRequestObject{ClusterId: "cl-1", LayerId: machine.Id})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := del.(server.DeleteIntentLayer204Response); !ok || hubIntent(t, s, "cl-1").Version != 5 {
		t.Errorf("delete: %+v", del)
	}
}

// TestALayerIsRefusedAsTheIntentIs: a layer's text is held to the intent's
// rules, its machine must be of its cluster, its labels to the key rule,
// and a cluster's intent holds at most 100 layers; a refused write changes
// nothing.
func TestALayerIsRefusedAsTheIntentIs(t *testing.T) {
	ctx := context.Background()
	s, _ := layersHub(t)
	ok := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine: {}\n"})
	for what, w := range map[string]server.IntentLayerWrite{
		"a credential":                      {Target: hubTarget(t, "role", "worker"), Patches: "machine:\n  token: abcdef0123456789\n"},
		"a machine of another cluster":      {Target: hubTarget(t, "machine", "mc-2"), Patches: "machine: {}\n"},
		"no such machine":                   {Target: hubTarget(t, "machine", "mc-none"), Patches: "machine: {}\n"},
		"a label key the rule refuses":      {Target: hubTarget(t, "labels", "a b"), Patches: "machine: {}\n"},
		"a role the contract does not have": {Target: hubTarget(t, "role", "etcd"), Patches: "machine: {}\n"},
	} {
		resp, err := s.CreateIntentLayer(ctx, server.CreateIntentLayerRequestObject{ClusterId: "cl-1", Body: &w})
		if err != nil {
			t.Fatal(err)
		}
		if _, refused := resp.(server.CreateIntentLayer422ApplicationProblemPlusJSONResponse); !refused {
			t.Errorf("%s: %T", what, resp)
		}
		rr, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: ok.Id, Params: server.ReplaceIntentLayerParams{IfMatch: `"` + ok.Etag + `"`}, Body: &w})
		if err != nil {
			t.Fatal(err)
		}
		if _, refused := rr.(server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse); !refused {
			t.Errorf("%s, replaced: %T", what, rr)
		}
	}
	if got := hubIntent(t, s, "cl-1"); got.Version != 2 {
		t.Errorf("refused writes changed the intent: version %d", got.Version)
	}
	stale, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: ok.Id, Params: server.ReplaceIntentLayerParams{IfMatch: `"stale"`},
		Body: &server.IntentLayerWrite{Target: ok.Target, Patches: "machine:\n  sysctls:\n    e.f: \"1\"\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, is := stale.(server.ReplaceIntentLayer412ApplicationProblemPlusJSONResponse); !is {
		t.Errorf("a stale etag: %T", stale)
	}
	for n := 1; n < store.IntentLayersKept; n++ {
		hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine: {}\n"})
	}
	full, err := s.CreateIntentLayer(ctx, server.CreateIntentLayerRequestObject{ClusterId: "cl-1", Body: &server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine: {}\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, is := full.(server.CreateIntentLayer409ApplicationProblemPlusJSONResponse); !is {
		t.Errorf("the 101st layer: %T", full)
	}
}

// TestAKeptLayerThisHubRefusesIsNotServed: a layer text an earlier hub
// kept and this one refuses is read without its text, with its refused
// parts, in a read, a list and a kept version.
func TestAKeptLayerThisHubRefusesIsNotServed(t *testing.T) {
	ctx := asFleetAdmin() // a reader of the text: the refusal hides it
	s, db := layersHub(t)
	stored := "machine:\n  token: x" + hex.EncodeToString([]byte(unique(t))[44:52]) + "\n"
	now := store.Micros(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC))
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.PutIntentLayer(ctx, store.IntentLayer{ID: "ly-old", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`, Patches: stored,
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: now, Etag: "e-old"}); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-old", Form: core.FormSettings, Contract: "1.14", Version: 2, SavedByKind: string(server.ActorKindAnonymous), SavedAt: now, CreatedAt: now, Etag: "e"})
	}); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, patches *string, parts *[]server.IntentRefusedPart) {
		t.Helper()
		if patches != nil || parts == nil || len(*parts) == 0 || (*parts)[0].Reason != server.IntentRefusalReason("redactedPath") {
			t.Errorf("%s: patches %v, refused %v", what, patches, parts)
		}
	}
	one, err := s.GetIntentLayer(ctx, server.GetIntentLayerRequestObject{ClusterId: "cl-1", LayerId: "ly-old"})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := one.(server.GetIntentLayer200JSONResponse)
	if !ok {
		t.Fatalf("read: %T", one)
	}
	refused("the read", r.Body.Patches, r.Body.Refused)
	list, err := s.ListIntentLayers(ctx, server.ListIntentLayersRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	l, ok := list.(server.ListIntentLayers200JSONResponse)
	if !ok || len(l.Items) != 1 {
		t.Fatalf("list: %+v", list)
	}
	refused("the list", l.Items[0].Patches, l.Items[0].Refused)
	kept, err := s.GetClusterIntentVersion(ctx, server.GetClusterIntentVersionRequestObject{ClusterId: "cl-1", Version: 2})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := kept.(server.GetClusterIntentVersion200JSONResponse)
	if !ok || v.Layers == nil || len(*v.Layers) != 1 {
		t.Fatalf("version: %+v", kept)
	}
	refused("the kept version", (*v.Layers)[0].Patches, (*v.Layers)[0].Refused)
}
