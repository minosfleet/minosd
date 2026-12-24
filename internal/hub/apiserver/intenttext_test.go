package apiserver

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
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
