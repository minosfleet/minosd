package linkclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
)

const updImage = "registry.example/minosd/minosd-agent-manage:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"

// An update names itself by the id the API gave it.
func TestTheAPIsUpdateIDsAreInTheAgentsForm(t *testing.T) {
	for range 20 {
		if id := ids.New("au"); !updateForm.MatchString(id) {
			t.Fatalf("the API's id %q is not in the form the agent takes", id)
		}
	}
}

// The image is said only in the manage mode, and only in its pinned form.
func TestTheImageIsSaidOnlyInTheManageMode(t *testing.T) {
	if imageIf(false, updImage) != "" {
		t.Error("an image is said outside the manage mode")
	}
	if imageIf(true, "registry.example/minosd/minosd-agent-manage:v2") != "" {
		t.Error("an image not pinned by digest is said")
	}
	if imageIf(true, updImage) != updImage {
		t.Error("the image of the manage mode is not said")
	}
}

// An update comes in its own reply and is taken only in its form.
func TestAnUpdateOfferIsTakenOnlyInItsForm(t *testing.T) {
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	bundle := []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)
	update := func(id, image string) *linkv1alpha1.ApplyPollResponse {
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Update{Update: &linkv1alpha1.AgentUpdateOffer{Request: id, Image: image, Bundle: bundle}}}
	}
	withBundle := func(b []byte) *linkv1alpha1.ApplyPollResponse {
		r := update("au-000000000000000000000001", updImage)
		r.GetUpdate().Bundle = b
		return r
	}
	for name, c := range map[string]struct {
		resp *linkv1alpha1.ApplyPollResponse
		bad  bool
	}{
		"an update":               {resp: update("au-000000000000000000000001", updImage)},
		"an apply request's id":   {resp: update("ar-000000000000000000000001", updImage), bad: true},
		"no digest":               {resp: update("au-000000000000000000000001", strings.Split(updImage, "@")[0]), bad: true},
		"no image":                {resp: update("au-000000000000000000000001", ""), bad: true},
		"a bundle over the bound": {resp: withBundle(make([]byte, agentimage.MaxBundle+1)), bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			path, handler := linkv1alpha1connect.NewAgentLinkHandler(offerHub{resp: c.resp})
			mux := http.NewServeMux()
			mux.Handle(path, handler)
			hub := httptest.NewUnstartedServer(mux)
			hub.EnableHTTP2 = true
			hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
			hub.StartTLS()
			defer hub.Close()
			mem := &MemoryStore{}
			cl, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
			if err != nil {
				t.Fatal(err)
			}
			defer cl.Close()
			agentKey, der, _ := signed(t, ca, "cl-1", nil)
			if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
				t.Fatal(err)
			}
			if ok, err := cl.Load(context.Background()); !ok || err != nil {
				t.Fatalf("load: %v %v", ok, err)
			}
			got, ok, err := cl.ApplyPoll(context.Background(), 1, "s1")
			switch {
			case c.bad && (!errors.Is(err, ErrBadAnswer) || ok):
				t.Errorf("taken: %+v %v %v", got, ok, err)
			case !c.bad && (err != nil || !ok || got.Update == nil || got.Update.Image != updImage || string(got.Update.Bundle) != string(bundle) || got.Request != ""):
				t.Errorf("the update: %+v %v %v", got, ok, err)
			}
		})
	}
}
