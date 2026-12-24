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

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/intentanswer"
	linkv1 "github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
)

// sizedHub answers every read of the intent with an answer of size bytes
// on the wire, as an earlier hub could give an intent it kept past the
// bound.
type sizedHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	size int
}

func (h sizedHub) Intent(context.Context, *connect.Request[linkv1.IntentRequest]) (*connect.Response[linkv1.IntentResponse], error) {
	return connect.NewResponse(answerOfSize(h.size)), nil
}

// answerOfSize is an intent's answer of exactly n bytes on the wire.
func answerOfSize(n int) *linkv1.IntentResponse {
	in := &linkv1.ClusterIntent{Version: 1, Digest: "sha256:" + strings.Repeat("0", 64), Form: "settings", Contract: "1.14"}
	in.Patches = strings.Repeat("#", n-intentanswer.Size(in))
	for d := intentanswer.Size(in) - n; d > 0; d = intentanswer.Size(in) - n {
		in.Patches = in.Patches[:len(in.Patches)-d]
	}
	return &linkv1.IntentResponse{Reply: &linkv1.IntentResponse_Intent{Intent: in}}
}

// The agent reads an answer of the bound the hub keeps every intent
// within, and of one byte more it takes nothing and says why: the intent
// is too large, not a failure of the link.
func TestTheAgentReadsTheBoundAndSaysWhenAnAnswerPassesIt(t *testing.T) {
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		size int
		want error
	}{
		{intentanswer.MaxBytes, nil},
		{intentanswer.MaxBytes + 1, ErrIntentTooLarge},
	} {
		if got := intentanswer.Size(answerOfSize(c.size).GetIntent()); got != c.size {
			t.Fatalf("an answer of %d bytes was made of %d", c.size, got)
		}
		path, handler := linkv1alpha1connect.NewAgentLinkHandler(sizedHub{size: c.size})
		mux := http.NewServeMux()
		mux.Handle(path, handler)
		hub := httptest.NewUnstartedServer(mux)
		hub.EnableHTTP2 = true
		hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
		hub.StartTLS()
		mem := &MemoryStore{}
		cl, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
		if err != nil {
			t.Fatal(err)
		}
		agentKey, der, _ := signed(t, ca, "cl-1", nil)
		if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
			t.Fatal(err)
		}
		if ok, err := cl.Load(context.Background()); !ok || err != nil {
			t.Fatalf("load: %v %v", ok, err)
		}
		in, ok, err := cl.Intent(context.Background(), 1, "s1")
		switch {
		case c.want == nil && (err != nil || !ok || in.Version != 1):
			t.Errorf("an answer of %d bytes: %v, %v; want it read", c.size, ok, err)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("an answer of %d bytes: %v, %v; want %v", c.size, ok, err, c.want)
		}
		cl.Close()
		hub.Close()
	}
}
