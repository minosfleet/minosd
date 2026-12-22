package linkclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
)

// An offer names a request by the id the API gave it: the form the agent
// takes is that of the API's ids.
func TestTheAPIsRequestIDsAreInTheAgentsForm(t *testing.T) {
	for range 20 {
		if id := ids.New("ar"); !requestForm.MatchString(id) {
			t.Fatalf("the API's id %q is not in the form the agent takes", id)
		}
	}
}

// The machines of an offer limited to them are taken only in the form the
// hub sends: addresses as Go writes them, each once, at least one.
func TestChosenMachinesAreTakenOnlyInTheirForm(t *testing.T) {
	if !chosenForm([]string{"10.5.0.3", "fd00::1"}) {
		t.Error("two addresses refused")
	}
	for name, ms := range map[string][]string{
		"none":         nil,
		"twice":        {"10.5.0.3", "10.5.0.3"},
		"a name":       {"worker-1"},
		"a zone":       {"fe80::1%eth0"},
		"not as Go":    {"fd00:0::1"},
		"too many":     make([]string, maxChosen+1),
		"an empty one": {""},
	} {
		if chosenForm(ms) {
			t.Errorf("%s was taken", name)
		}
	}
}

// offerHub answers every ApplyPoll with resp.
type offerHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	resp *linkv1alpha1.ApplyPollResponse
}

func (h offerHub) ApplyPoll(context.Context, *connect.Request[linkv1alpha1.ApplyPollRequest]) (*connect.Response[linkv1alpha1.ApplyPollResponse], error) {
	return connect.NewResponse(h.resp), nil
}

// An offer limited to chosen machines comes in its own reply and gives the
// agent its machines; an offer of every machine that names machines, or a
// chosen reply whose machines are out of form, is not an answer the agent
// runs.
func TestAnOfferOfChosenMachinesIsTakenOnlyAsSuch(t *testing.T) {
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("0", 64)
	offer := func(ms ...string) *linkv1alpha1.ApplyOffer {
		return &linkv1alpha1.ApplyOffer{Request: "ar-000000000000000000000001", IntentVersion: 1, IntentDigest: digest, Machines: ms}
	}
	batch := func(o *linkv1alpha1.ApplyOffer, count, percent uint32) *linkv1alpha1.ApplyOffer {
		o.BatchCount, o.BatchPercent = count, percent
		return o
	}
	read := "0123456789abcdef:" + strings.Repeat("b", 64)
	reads := map[string]string{"10.5.0.3": read}
	bound := func(o *linkv1alpha1.ApplyOffer) *linkv1alpha1.ApplyOffer {
		o.Shown = []*linkv1alpha1.MachineShown{{Machine: "10.5.0.3", Digest: strings.Repeat("a", 64), Read: read}}
		o.Values = []*linkv1alpha1.MachineValues{{Machine: "10.5.0.3", Digest: read}}
		return o
	}
	for name, c := range map[string]struct {
		resp           *linkv1alpha1.ApplyPollResponse
		want           []string
		bad            bool
		count, percent int
		reads          map[string]string
	}{
		"chosen, bound to a read":        {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: bound(offer("10.5.0.3"))}}, want: []string{"10.5.0.3"}, reads: reads},
		"every machine, bound to a read": {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: bound(offer())}}, reads: reads},
		"chosen":                         {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: offer("10.5.0.3")}}, want: []string{"10.5.0.3"}},
		"every machine":                  {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: offer()}}},
		"every machine, with some":       {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: offer("10.5.0.3")}}, bad: true},
		"chosen, with none":              {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: offer()}}, bad: true},
		"chosen, a name":                 {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: offer("worker-1")}}, bad: true},
		"chosen, twice the same one":     {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: offer("10.5.0.3", "10.5.0.3")}}, bad: true},
		"a batch":                        {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: batch(offer(), 5, 0)}}, count: 5},
		"a batch by percentage":          {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: batch(offer("10.5.0.3"), 0, 50)}}, want: []string{"10.5.0.3"}, percent: 50},
		"a batch both ways":              {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: batch(offer(), 5, 10)}}, bad: true},
		"a batch too large":              {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: batch(offer(), 51, 0)}}, bad: true},
		"a percentage too large":         {resp: &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: batch(offer("10.5.0.3"), 0, 51)}}, bad: true},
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
			case !c.bad && (err != nil || !ok || !slices.Equal(got.Machines, c.want) || got.BatchCount != c.count || got.BatchPercent != c.percent || !maps.Equal(got.Reads, c.reads) || !maps.Equal(got.Values, c.reads)):
				t.Errorf("the offer: %+v %v %v", got, ok, err)
			}
		})
	}
}

func TestWhatARequestWasJudgedOnIsTakenOnlyInItsForm(t *testing.T) {
	d := strings.Repeat("a", 64)
	shown := func(ms ...*linkv1alpha1.MachineShown) *linkv1alpha1.ApplyOffer {
		return &linkv1alpha1.ApplyOffer{Shown: ms}
	}
	m := func(addr, digest string) *linkv1alpha1.MachineShown {
		return &linkv1alpha1.MachineShown{Machine: addr, Digest: digest}
	}
	read := "0123456789abcdef:" + strings.Repeat("b", 64)
	r := func(addr, digest, read string) *linkv1alpha1.MachineShown {
		return &linkv1alpha1.MachineShown{Machine: addr, Digest: digest, Read: read}
	}
	if got, reads, ok := shownForm(shown()); !ok || got != nil || reads != nil {
		t.Errorf("none: %v %v %v", got, reads, ok)
	}
	if got, reads, ok := shownForm(shown(m("10.0.0.1", d), m("fd00::1", d))); !ok || len(got) != 2 || got["10.0.0.1"] != d || reads != nil {
		t.Errorf("two machines: %v %v %v", got, reads, ok)
	}
	if got, reads, ok := shownForm(shown(r("10.0.0.1", d, read), m("fd00::1", d))); !ok || len(got) != 2 || len(reads) != 1 || reads["10.0.0.1"] != read {
		t.Errorf("one machine with its read: %v %v %v", got, reads, ok)
	}
	many := make([]*linkv1alpha1.MachineShown, 0, maxChosen+1)
	for i := range maxChosen + 1 {
		many = append(many, m(fmt.Sprintf("10.0.%d.%d", i/256, i%256), d))
	}
	for name, o := range map[string]*linkv1alpha1.ApplyOffer{
		"a machine twice":              shown(m("10.0.0.1", d), m("10.0.0.1", d)),
		"a name, not an address":       shown(m("node-1", d)),
		"an address with a zone":       shown(m("fe80::1%eth0", d)),
		"an address written otherwise": shown(m("010.0.0.1", d)),
		"a short digest":               shown(m("10.0.0.1", d[:63])),
		"an upper-case digest":         shown(m("10.0.0.1", strings.Repeat("A", 64))),
		"more than a report":           shown(many...),
		"a read without its key":       shown(r("10.0.0.1", d, strings.Repeat("b", 64))),
		"a read of a short key":        shown(r("10.0.0.1", d, "0123:"+strings.Repeat("b", 64))),
		"an upper-case read":           shown(r("10.0.0.1", d, "0123456789abcdef:"+strings.Repeat("B", 64))),
	} {
		if _, _, ok := shownForm(o); ok {
			t.Errorf("%s: taken", name)
		}
	}
}

// The digests of the machines' values are taken only in their form.
func TestTheValuesOfAnOfferAreTakenOnlyInTheirForm(t *testing.T) {
	d := "0123456789abcdef:" + strings.Repeat("b", 64)
	of := func(vs ...string) *linkv1alpha1.ApplyOffer {
		o := &linkv1alpha1.ApplyOffer{}
		for i := 0; i < len(vs); i += 2 {
			o.Values = append(o.Values, &linkv1alpha1.MachineValues{Machine: vs[i], Digest: vs[i+1]})
		}
		return o
	}
	if got, ok := valuesForm(of()); !ok || got != nil {
		t.Errorf("none: %v %v", got, ok)
	}
	if got, ok := valuesForm(of("10.0.0.1", d, "fd00::1", d)); !ok || len(got) != 2 || got["fd00::1"] != d {
		t.Errorf("two machines: %v %v", got, ok)
	}
	many := make([]string, 0, 2*maxLast+2)
	for i := range maxLast + 1 {
		many = append(many, fmt.Sprintf("10.0.%d.%d", i/256, i%256), d)
	}
	for name, o := range map[string]*linkv1alpha1.ApplyOffer{
		"a machine twice":        of("10.0.0.1", d, "10.0.0.1", d),
		"a name, not an address": of("node-1", d),
		"a digest without a key": of("10.0.0.1", strings.Repeat("b", 64)),
		"no digest":              of("10.0.0.1", ""),
		"too many":               of(many...),
	} {
		if _, ok := valuesForm(o); ok {
			t.Errorf("%s: taken", name)
		}
	}
}

// The client's form of a read digest is the intent package's: the client
// keeps its own copy so as to import nothing of the hub.
func TestTheReadDigestFormIsTheIntents(t *testing.T) {
	if readDigestForm.String() != intent.ReadDigestForm.String() {
		t.Errorf("the client takes %s, the intent says %s", readDigestForm, intent.ReadDigestForm)
	}
}
