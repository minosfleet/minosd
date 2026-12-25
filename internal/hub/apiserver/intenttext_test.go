package apiserver

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// TestTheTextIsReadByOperatorsOnly: the intent's text and digest, a layer's
// text and a kept version's texts and digest are given to an operator and
// an admin of the cluster; a viewer of it, an operator of another cluster
// and a call without a principal get the same objects without them.
func TestTheTextIsReadByOperatorsOnly(t *testing.T) {
	s, _ := layersHubOf(t, false)
	const planted = "PLANTEDownerTEXT"
	if _, err := s.CreateClusterIntent(asFleetAdmin(), server.CreateClusterIntentRequestObject{ClusterId: "cl-1",
		Body: &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  env:\n    DB_PASSWORD: " + planted + "\n")}}); err != nil {
		t.Fatal(err)
	}
	layer := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine:\n  files:\n    - content: token=" + planted + "\n      path: /var/x\n      op: create\n"})
	as := func(role auth.Role, cluster string) context.Context {
		return auth.WithPrincipal(context.Background(), &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{cluster}}}})
	}
	callers := map[string]struct {
		ctx   context.Context
		reads bool
	}{
		"an admin of the fleet":          {asFleetAdmin(), true},
		"an operator of the cluster":     {as(auth.Operator, "cl-1"), true},
		"a viewer of the cluster":        {as(auth.Viewer, "cl-1"), false},
		"an operator of another cluster": {as(auth.Operator, "cl-2"), false},
		"no principal":                   {context.Background(), false},
	}
	for who, c := range callers {
		var texts, digests int
		count := func(text, digest *string) {
			if text != nil {
				texts++
				if !strings.Contains(*text, planted) {
					t.Errorf("%s: a text without what was saved: %q", who, *text)
				}
			}
			if digest != nil {
				digests++
			}
		}
		in, err := s.GetClusterIntent(c.ctx, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		r := in.(server.GetClusterIntent200JSONResponse)
		count(r.Body.Patches, r.Body.Digest)
		one, err := s.GetIntentLayer(c.ctx, server.GetIntentLayerRequestObject{ClusterId: "cl-1", LayerId: layer.Id})
		if err != nil {
			t.Fatal(err)
		}
		count(one.(server.GetIntentLayer200JSONResponse).Body.Patches, nil)
		list, err := s.ListIntentLayers(c.ctx, server.ListIntentLayersRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		count(list.(server.ListIntentLayers200JSONResponse).Items[0].Patches, nil)
		versions, err := s.ListClusterIntentVersions(c.ctx, server.ListClusterIntentVersionsRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range versions.(server.ListClusterIntentVersions200JSONResponse).Items {
			count(nil, v.Digest)
		}
		kept, err := s.GetClusterIntentVersion(c.ctx, server.GetClusterIntentVersionRequestObject{ClusterId: "cl-1", Version: 2})
		if err != nil {
			t.Fatal(err)
		}
		v := kept.(server.GetClusterIntentVersion200JSONResponse)
		count(v.Patches, v.Digest)
		for _, l := range *v.Layers {
			count(l.Patches, nil)
		}
		// The intent, the layer twice and the kept version with its layer;
		// the intent's digest, the two versions' and the kept one's.
		if c.reads && (texts != 5 || digests != 4) {
			t.Errorf("%s read %d texts and %d digests, want 5 and 4", who, texts, digests)
		}
		if !c.reads && (texts != 0 || digests != 0) {
			t.Errorf("%s read %d texts and %d digests, want none", who, texts, digests)
		}
	}
}

// TestTheCheckOfATextSaysNoOtherText: Talos quotes values in what it says of
// a configuration. A layer's value is in the answer to who may read the
// layer, and to nobody else.
func TestTheCheckOfATextSaysNoOtherText(t *testing.T) {
	s, db := layersHubOf(t, false)
	if err := db.Write(context.Background(), func(q store.Queries) error {
		return q.UpsertMachine(context.Background(), store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: `{"id":"mc-1","clusterId":"cl-1","hostname":"n","role":"controlplane","versions":{"talos":"v1.14.5"}}`})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateClusterIntent(asFleetAdmin(), server.CreateClusterIntentRequestObject{ClusterId: "cl-1",
		Body: &server.ClusterIntentCreate{Contract: ptr("1.13"), Patches: ptr("machine:\n  sysctls:\n    a.b: \"1\"\n")}}); err != nil {
		t.Fatal(err)
	}
	hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "controlplane"), Patches: "cluster:\n  network:\n    cni:\n      name: none\n"})
	as := func(role auth.Role) context.Context {
		return auth.WithPrincipal(context.Background(), &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{"cl-1"}}}})
	}
	for who, c := range map[string]struct {
		ctx   context.Context
		reads bool
	}{
		"an operator": {as(auth.Operator), true}, "a viewer": {as(auth.Viewer), false}, "no principal": {context.Background(), false},
	} {
		resp, err := s.ValidateIntentText(c.ctx, server.ValidateIntentTextRequestObject{ClusterId: "cl-1",
			Body: &server.IntentValidationRequest{Patches: "cluster:\n  network:\n    cni:\n      urls: [https://example.com/cni.yaml]\n"}})
		if err != nil {
			t.Fatal(err)
		}
		ok, isOK := resp.(server.ValidateIntentText200JSONResponse)
		if !isOK || len(ok.Lines) == 0 || !ok.Lines[0].Validated {
			t.Fatalf("%s: %T %+v", who, resp, resp)
		}
		said := false
		for _, l := range ok.Lines {
			for _, p := range l.Problems {
				said = said || strings.Contains(p.Message, `for "none" CNI`)
			}
		}
		if said != c.reads {
			t.Errorf("%s: the layer's value in the answer: %v, want %v: %+v", who, said, c.reads, ok.Lines)
		}
	}
}

// TestTheCheckOfATextSaysNothingOfOneThisHubRefuses: a text an earlier hub
// kept and this one refuses is hidden from every read. Talos quotes a
// WireGuard key of the wrong length, and the check of another text of the
// configuration must not.
func TestTheCheckOfATextSaysNothingOfOneThisHubRefuses(t *testing.T) {
	ctx := asFleetAdmin()
	s, db := layersHubOf(t, false)
	key := base64.StdEncoding.EncodeToString([]byte("too short " + unique(t)[:9]))
	stored := "machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: " + key + "\n"
	if err := db.Write(ctx, func(q store.Queries) error {
		return q.UpsertMachine(ctx, store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: `{"id":"mc-1","clusterId":"cl-1","hostname":"n","role":"controlplane","versions":{"talos":"v1.14.5"}}`})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: "cl-1",
		Body: &server.ClusterIntentCreate{Contract: ptr("1.13"), Patches: ptr("machine:\n  sysctls:\n    a.b: \"1\"\n")}}); err != nil {
		t.Fatal(err)
	}
	hides := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "controlplane"), Patches: "machine:\n  network:\n    interfaces: !remove\n"})
	if err := db.Write(ctx, func(q store.Queries) error {
		return q.PutIntentLayer(ctx, store.IntentLayer{ID: "ly-0", ClusterID: "cl-1", Target: `{"kind":"role","role":"controlplane"}`, Patches: stored,
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)), Etag: "e-old"})
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := s.ValidateIntentText(ctx, server.ValidateIntentTextRequestObject{ClusterId: "cl-1",
		Body: &server.IntentValidationRequest{LayerId: &hides.Id, Patches: "machine:\n  sysctls:\n    c.d: \"1\"\n"}})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.ValidateIntentText200JSONResponse)
	if !isOK || len(ok.Lines) != 1 || !ok.Lines[0].Validated {
		t.Fatalf("%T %+v", resp, resp)
	}
	for _, p := range ok.Lines[0].Problems {
		if strings.Contains(p.Message, key) || strings.Contains(p.Message, "private key") {
			t.Errorf("a problem of the hidden text is said: %q", strings.ReplaceAll(p.Message, key, "(the key)"))
		}
	}
}
