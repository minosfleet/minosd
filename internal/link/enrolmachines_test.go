package link

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The first certificates of the agents that Talos runs: the owner's
// EnrolMachines and each agent's Pickup. What is expected comes from the
// rule (ADR 0258 and the protocol page): one binding for each request, none
// revoked; the certificate collected only with a proof of the key on the
// connection asked over, the same at every Pickup; a join token refused for
// such a cluster, and EnrolMachines for a cluster of today's form. A key is
// named by the SHA-256 of the SubjectPublicKeyInfo the standard library's
// parser reads (spkiOfRequest), never by the hub's own function.

// freshPinned is the agent's end of the link for an agent that Talos runs,
// its directory in memory.
func (s *stand) freshPinned(clusterID string) (*linkclient.Client, *linkclient.MemoryStore) {
	s.t.Helper()
	mem := &linkclient.MemoryStore{}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: clusterID, Store: mem, KeyPinned: true})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(c.Close)
	return c, mem
}

// firstRequests makes n agents of the cluster, each with its first request
// kept, and returns them with the requests as the owner reads them.
func (s *stand) firstRequests(clusterID string, n int) ([]*linkclient.Client, []*linkclient.MemoryStore, []attach.AgentRequest) {
	s.t.Helper()
	var (
		cs   []*linkclient.Client
		mems []*linkclient.MemoryStore
		reqs []attach.AgentRequest
	)
	for range n {
		c, mem := s.freshPinned(clusterID)
		if _, err := c.FirstRequest(context.Background()); err != nil {
			s.t.Fatalf("first request: %v", err)
		}
		file := pemRequest(mem.Request())
		r, err := attach.ReadAgentRequest(clusterID, file)
		if err != nil {
			s.t.Fatalf("the owner reads the request: %v", err)
		}
		cs, mems, reqs = append(cs, c), append(mems, mem), append(reqs, r)
	}
	return cs, mems, reqs
}

// firstKey is the key an agent kept beside its first request, read before
// it collects.
func firstKey(t *testing.T, mem *linkclient.MemoryStore) crypto.Signer {
	t.Helper()
	p, err := mem.LoadPending(context.Background())
	if err != nil || p == nil {
		t.Fatalf("no first key kept: %v", err)
	}
	return p.Key
}

func pemRequest(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// ownerToken is a join token of the cluster given to minosctl by value.
func (s *stand) ownerToken(clusterID string) (token, *attach.JoinToken) {
	s.t.Helper()
	tk := s.joinToken(clusterID, time.Hour)
	jt, err := attach.NewJoinToken([]byte(tk.value))
	if err != nil {
		s.t.Fatal(err)
	}
	return tk, jt
}

// enrolMachines is the owner's call, as minosctl makes it.
func (s *stand) enrolMachines(clusterID string, jt *attach.JoinToken, reqs []attach.AgentRequest) ([]attach.EnrolledAgent, error) {
	s.t.Helper()
	return attach.EnrolMachines(context.Background(), "https://"+s.addr, s.ca.CertificatePEM(), clusterID, jt, reqs, nil)
}

// rawEnrolMachines sends the call as it is given, past minosctl's checks.
func (s *stand) rawEnrolMachines(value string, csrs [][]byte) (*linkv1alpha1.EnrolMachinesResponse, error) {
	s.t.Helper()
	c := linkv1alpha1connect.NewAgentEnrolmentClient(s.client(), "https://"+s.addr)
	resp, err := c.EnrolMachines(context.Background(), connect.NewRequest(&linkv1alpha1.EnrolMachinesRequest{JoinToken: value, CertificateRequests: csrs}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// pickupConn is a connection to the stand's hub as an agent dials it for a
// Pickup: pinned, without a certificate, HTTP/1.1.
func (s *stand) pickupConn() (*tls.Conn, []byte) {
	s.t.Helper()
	conn, err := tls.Dial("tcp", s.addr, &tls.Config{RootCAs: s.ca.Pool(), ServerName: "hub.example.test", NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS13})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { conn.Close() })
	st := conn.ConnectionState()
	exported, err := st.ExportKeyingMaterial("EXPORTER-Channel-Binding", nil, 32)
	if err != nil {
		s.t.Fatal(err)
	}
	return conn, exported
}

// rawPickupOn sends a Pickup over conn.
func (s *stand) rawPickupOn(conn *tls.Conn, req *linkv1alpha1.PickupRequest) (*linkv1alpha1.PickupResponse, error) {
	s.t.Helper()
	var once sync.Once
	tr := &http.Transport{DisableKeepAlives: true, DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
		var c net.Conn
		once.Do(func() { c = conn })
		if c == nil {
			return nil, errors.New("one connection")
		}
		return c, nil
	}}
	defer tr.CloseIdleConnections()
	c := linkv1alpha1connect.NewAgentEnrolmentClient(&http.Client{Transport: tr, Timeout: 10 * time.Second}, "https://hub.example.test")
	resp, err := c.Pickup(context.Background(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// proofOf signs a pickup proof as the protocol page writes it, here by
// hand: the SHA-256 of the text, a zero byte, the export, and the SHA-256
// of the request.
func proofOf(t *testing.T, key crypto.Signer, exported, csr []byte) []byte {
	t.Helper()
	reqSum := sha256.Sum256(csr)
	msg := append([]byte("minosd link pickup v1\x00"), exported...)
	msg = append(msg, reqSum[:]...)
	digest := sha256.Sum256(msg)
	sig, err := key.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// rawPickup collects with a proof made on its own connection.
func (s *stand) rawPickup(clusterID string, key crypto.Signer, csr []byte) (*linkv1alpha1.PickupResponse, error) {
	s.t.Helper()
	conn, exported := s.pickupConn()
	return s.rawPickupOn(conn, &linkv1alpha1.PickupRequest{ClusterId: clusterID, CertificateRequest: csr, Proof: proofOf(s.t, key, exported, csr)})
}

func (s *stand) bindings(clusterID string) []store.LinkBinding {
	s.t.Helper()
	var out []store.LinkBinding
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		var err error
		out, err = q.ListLinkBindings(context.Background(), clusterID)
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// whoamiAs is WhoAmI with the agent's identity, as the hub verifies it now.
func (s *stand) whoamiAs(mem *linkclient.MemoryStore) (answer, error) {
	s.t.Helper()
	_, cert := s.identityOf(mem)
	return s.whoami(s.client(cert))
}

func bindingURI(clusterID, binding string) string {
	return "minosd://cluster/" + clusterID + "/binding/" + binding
}

// The owner's one call binds every agent, one binding each; each agent
// collects its own certificate, for its own key, under the name the hub
// wrote; each is served and renews under the rule of its keys, and none is
// cut off by another.
func TestTheOwnersCallBindsEachAgentAndEachCollectsItsOwn(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	cs, mems, reqs := s.firstRequests("cl-1", 3)
	lying := s.joinToken("cl-1", time.Hour)
	tk, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, reqs)
	if err != nil {
		t.Fatalf("enrol machines: %v", err)
	}
	if got := s.tokenState(tk.id); got != "used" {
		t.Errorf("the token is %q after the call, want used", got)
	}
	// A token issued and left lying could bind an agent of anyone's
	// choosing: it ends with the call, as at an enrolment.
	if got := s.tokenState(lying.id); got != "gone" {
		t.Errorf("the cluster's other unused token is %q after the call, want gone", got)
	}
	seen := map[string]bool{}
	for i, b := range bound {
		if b.BoundBefore || seen[b.Binding] || b.KeyFingerprint != spkiOfRequest(t, reqs[i].DER) {
			t.Fatalf("agent %d: %+v; want a new binding of its own for its own key", i, b)
		}
		seen[b.Binding] = true
		r := row(t, s.store, b.Binding)
		if r.State != store.LinkBindingActive || r.Form != store.LinkFormTalosContainer || r.BoundBy != store.LinkBoundByAttach ||
			r.KeyFingerprint.String != b.KeyFingerprint || r.PrevKeyFingerprint.Valid || !r.LastCert.Valid {
			t.Fatalf("binding %d in the record: %+v", i, r)
		}
	}
	for i, c := range cs {
		if err := c.Pickup(context.Background()); err != nil {
			t.Fatalf("agent %d collects: %v", i, err)
		}
		saved, _ := mems[i].Load(context.Background())
		cert, err := x509.ParseCertificate(saved.Certificate)
		if err != nil {
			t.Fatal(err)
		}
		if spki(t, saved.Certificate) != reqs[i].KeyFingerprint {
			t.Errorf("agent %d got a certificate for another key", i)
		}
		// The hub wrote the name and the subject: the cluster and the
		// binding it made, nothing of the request.
		if len(cert.URIs) != 1 || cert.URIs[0].String() != bindingURI("cl-1", bound[i].Binding) || cert.Subject.String() != "CN=cl-1" ||
			len(cert.DNSNames)+len(cert.IPAddresses)+len(cert.EmailAddresses) != 0 {
			t.Errorf("agent %d's certificate names %v, subject %q", i, cert.URIs, cert.Subject)
		}
		if mems[i].Request() != nil {
			t.Errorf("agent %d still shows its request after it collected", i)
		}
	}
	// Every one of them is served, the first as the last.
	for i, mem := range mems {
		a, err := s.whoamiAs(mem)
		if err != nil || a.status != http.StatusOK || a.body["binding"] != bound[i].Binding {
			t.Errorf("agent %d is not served: %+v %v", i, a, err)
		}
	}
	// Each renews under the rule of its keys: its first key becomes its
	// previous one.
	for i, c := range cs {
		if err := c.Renew(context.Background()); err != nil {
			t.Fatalf("agent %d renews: %v", i, err)
		}
		saved, _ := mems[i].Load(context.Background())
		wantKeys(t, fmt.Sprintf("agent %d after its renewal", i), row(t, s.store, bound[i].Binding), store.LinkBindingActive, spki(t, saved.Certificate), reqs[i].KeyFingerprint)
	}
	for i, mem := range mems {
		if a, err := s.whoamiAs(mem); err != nil || a.status != http.StatusOK {
			t.Errorf("agent %d is not served after the renewals: %+v %v", i, a, err)
		}
	}
	if logs := s.logs.String(); strings.Contains(logs, tk.value) {
		t.Error("the join token's value is in the hub's log")
	}
}

// A machine that did not answer at the attach is bound by a later call; the
// agents bound before are not revoked, and the one sent again is answered
// with its binding of before.
func TestALaterCallBindsALaterMachineAndRevokesNoSibling(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	cs, mems, reqs := s.firstRequests("cl-1", 3)
	_, jt := s.ownerToken("cl-1")
	first, err := s.enrolMachines("cl-1", jt, reqs[:2])
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs[:2] {
		if err := c.Pickup(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	_, jt2 := s.ownerToken("cl-1")
	second, err := s.enrolMachines("cl-1", jt2, []attach.AgentRequest{reqs[1], reqs[2]})
	if err != nil {
		t.Fatalf("the later call: %v", err)
	}
	if !second[0].BoundBefore || second[0].Binding != first[1].Binding {
		t.Errorf("the agent bound before: %+v, want its binding %s again", second[0], first[1].Binding)
	}
	if second[1].BoundBefore || second[1].Binding == first[0].Binding || second[1].Binding == first[1].Binding {
		t.Errorf("the later machine: %+v, want a binding of its own", second[1])
	}
	if got := len(s.bindings("cl-1")); got != 3 {
		t.Errorf("%d bindings in the record, want 3", got)
	}
	for _, b := range s.bindings("cl-1") {
		if b.State != store.LinkBindingActive {
			t.Errorf("binding %s is %s", b.Binding, b.State)
		}
	}
	if err := cs[2].Pickup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, mem := range mems {
		if a, err := s.whoamiAs(mem); err != nil || a.status != http.StatusOK {
			t.Errorf("agent %d is not served: %+v %v", i, a, err)
		}
	}
}

// A Pickup is answered only with a proof by the request's key over this
// connection's channel binding: none, one by another key, one over another
// request and one made on another connection are refused alike, before
// anything is read, and nothing changes.
func TestAPickupWithoutItsProofIsRefusedAndChangesNothing(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	key, csr := request(t, "cl-1")
	other, otherCSR := request(t, "cl-1")
	_, jt := s.ownerToken("cl-1")
	r, err := attach.ReadAgentRequest("cl-1", pemRequest(csr))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := s.enrolMachines("cl-1", jt, []attach.AgentRequest{r})
	if err != nil {
		t.Fatal(err)
	}
	before := row(t, s.store, bound[0].Binding)
	_, exportedElsewhere := s.pickupConn()
	cases := map[string]func(exported []byte) []byte{
		"no proof":             func([]byte) []byte { return nil },
		"by another key":       func(e []byte) []byte { return proofOf(t, other, e, csr) },
		"over another request": func(e []byte) []byte { return proofOf(t, key, e, otherCSR) },
		"made on another connection, sent again here": func([]byte) []byte { return proofOf(t, key, exportedElsewhere, csr) },
		"over no channel binding":                     func([]byte) []byte { return proofOf(t, key, make([]byte, 32), csr) },
		"garbage":                                     func([]byte) []byte { return bytes.Repeat([]byte{0x30}, 72) },
	}
	for name, proof := range cases {
		t.Run(name, func(t *testing.T) {
			conn, exported := s.pickupConn()
			_, err := s.rawPickupOn(conn, &linkv1alpha1.PickupRequest{ClusterId: "cl-1", CertificateRequest: csr, Proof: proof(exported)})
			if got := refusedWith(err); got != string(RefusedUnknown) {
				t.Errorf("refused %q (%v), want unknown", got, err)
			}
			if after := row(t, s.store, bound[0].Binding); !slices.Equal(fieldsOfRow(after), fieldsOfRow(before)) {
				t.Errorf("the binding changed: %+v, was %+v", after, before)
			}
		})
	}
	// The same proof on its own connection is answered: what was refused
	// was the proof, not the agent.
	if resp, err := s.rawPickup("cl-1", key, csr); err != nil || spki(t, resp.GetCertificate()) != spkiOfRequest(t, csr) {
		t.Fatalf("the proof on its own connection: %v", err)
	}
}

// fieldsOfRow is what a binding's record holds, as text to compare.
func fieldsOfRow(b store.LinkBinding) []string {
	return []string{b.Binding, b.ClusterID, b.State, b.Form, b.BoundBy, b.KeyFingerprint.String, fmt.Sprint(b.PrevKeyFingerprint), b.LastCert.String,
		fmt.Sprint(b.CertNotBefore), fmt.Sprint(b.CertNotAfter), fmt.Sprint(b.RevokedAt)}
}

// A Pickup sent again, after its answer was lost, is answered with the same
// certificate: Pickup signs nothing and writes nothing.
func TestAPickupSentAgainGetsTheSameCertificate(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	key, csr := request(t, "cl-1")
	r, _ := attach.ReadAgentRequest("cl-1", pemRequest(csr))
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, []attach.AgentRequest{r})
	if err != nil {
		t.Fatal(err)
	}
	before := row(t, s.store, bound[0].Binding)
	first, err := s.rawPickup("cl-1", key, csr)
	if err != nil {
		t.Fatal(err)
	}
	nextSecond()
	second, err := s.rawPickup("cl-1", key, csr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.GetCertificate(), second.GetCertificate()) {
		t.Error("a Pickup sent again got another certificate")
	}
	if block, _ := pem.Decode([]byte(before.LastCert.String)); block == nil || !bytes.Equal(block.Bytes, first.GetCertificate()) {
		t.Error("the certificate collected is not the one the record holds")
	}
	if after := row(t, s.store, bound[0].Binding); !slices.Equal(fieldsOfRow(after), fieldsOfRow(before)) {
		t.Errorf("a Pickup changed the binding: %+v, was %+v", after, before)
	}
}

// A certificate waits for its agent only until the agent renews, and only
// while it is inside its dates: then a Pickup has nothing to give. A key
// nobody bound gets the same answer as a key whose certificate ended; a
// key whose binding was revoked is told so.
func TestACertificateWaitsABoundedTime(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	cs, mems, reqs := s.firstRequests("cl-1", 2)
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, reqs)
	if err != nil {
		t.Fatal(err)
	}
	nobody, nobodyCSR := request(t, "cl-1")
	if _, err := s.rawPickup("cl-1", nobody, nobodyCSR); refusedWith(err) != string(RefusedUnknown) {
		t.Errorf("a key nobody bound: %q, want unknown", refusedWith(err))
	}
	first, second := firstKey(t, mems[0]), firstKey(t, mems[1])
	// Renewed: its first key is its previous one now.
	if err := cs[0].Pickup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := cs[0].Renew(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rawPickup("cl-1", first, reqs[0].DER); refusedWith(err) != string(RefusedUnknown) {
		t.Errorf("after the renewal: %q, want unknown", refusedWith(err))
	}
	// Revoked.
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.RevokeLinkBinding(ctx, "cl-1", bound[1].Binding, store.Micros(time.Now()))
		return err
	})
	if _, err := s.rawPickup("cl-1", second, reqs[1].DER); refusedWith(err) != string(RefusedRevoked) {
		t.Errorf("revoked: %q, want revoked", refusedWith(err))
	}
}

// A certificate whose dates ended uncollected is not handed out, and a
// request for its key is refused by the owner's next call: the agent makes
// a new key.
func TestACertificateNotCollectedInItsDatesIsGone(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	key, csr := request(t, "cl-1")
	r, _ := attach.ReadAgentRequest("cl-1", pemRequest(csr))
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, []attach.AgentRequest{r})
	if err != nil {
		t.Fatal(err)
	}
	// The record's certificate ends now: the same row with its dates past.
	s.rawExec("UPDATE link_bindings SET cert_not_after = cert_not_before + 1 WHERE binding = ?", bound[0].Binding)
	if _, err := s.rawPickup("cl-1", key, csr); refusedWith(err) != string(RefusedUnknown) {
		t.Errorf("past its dates: %q, want unknown", refusedWith(err))
	}
	tk2, jt2 := s.ownerToken("cl-1")
	if _, err := s.enrolMachines("cl-1", jt2, []attach.AgentRequest{r}); !errors.Is(err, attach.ErrEnrolRequest) {
		t.Errorf("the owner's call again: %v, want the request refused", err)
	}
	if got := s.tokenState(tk2.id); got != "active" {
		t.Errorf("the refused call left its token %q, want active", got)
	}
}

// What the owner's call refuses, it refuses whole: the token is not spent,
// no binding is made or changed, no other token or link is revoked.
func TestARefusedCallOfTheOwnerChangesNothing(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-2")
	// An agent bound and renewed, and one revoked: their keys never come
	// back.
	cs, _, reqs := s.firstRequests("cl-1", 2)
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, reqs)
	if err != nil {
		t.Fatal(err)
	}
	if err := cs[0].Pickup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := cs[0].Renew(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.RevokeLinkBinding(ctx, "cl-1", bound[1].Binding, 5)
		return err
	})
	fresh := func() []byte { _, c := request(t, "cl-1"); return c }
	_, foreign := request(t, "cl-2")
	dup := fresh()
	tooMany := make([][]byte, MaxAgentsPerCluster+1)
	for i := range tooMany {
		tooMany[i] = fresh()
	}
	withName := requestWith(t, "cl-1", func(r *x509.CertificateRequest) { r.DNSNames = []string{"hub.example.test"} })
	cases := []struct {
		name string
		csrs [][]byte
		want Refusal
	}{
		{"a request of another cluster", [][]byte{fresh(), foreign}, RefusedRequest},
		{"a request that names a host", [][]byte{withName}, RefusedRequest},
		{"not a request", [][]byte{[]byte("not a request")}, RefusedRequest},
		{"one key twice", [][]byte{dup, dup}, RefusedRequest},
		{"no request", nil, RefusedSize},
		{"more than a cluster has", tooMany, RefusedSize},
		{"the key of a renewed agent's first certificate", [][]byte{fresh(), reqs[0].DER}, RefusedRequest},
		{"the key of a revoked agent", [][]byte{reqs[1].DER}, RefusedRequest},
		{"a key of a weak curve", [][]byte{requestOnCurve(t, "cl-1", elliptic.P224())}, RefusedRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := s.bindings("cl-1")
			tk := s.joinToken("cl-1", time.Hour)
			other := s.joinToken("cl-1", time.Hour)
			_, err := s.rawEnrolMachines(tk.value, c.csrs)
			if got := refusedWith(err); got != string(c.want) {
				t.Errorf("refused %q (%v), want %q", got, err, c.want)
			}
			if s.tokenState(tk.id) != "active" || s.tokenState(other.id) != "active" {
				t.Errorf("tokens after the refusal: %s, %s; want both active", s.tokenState(tk.id), s.tokenState(other.id))
			}
			after := s.bindings("cl-1")
			if len(after) != len(before) {
				t.Fatalf("%d bindings after, %d before", len(after), len(before))
			}
			for i := range after {
				if !slices.Equal(fieldsOfRow(after[i]), fieldsOfRow(before[i])) {
					t.Errorf("binding %s changed", after[i].Binding)
				}
			}
		})
	}
	if len(s.bindings("cl-2")) != 0 {
		t.Error("cl-2 got a binding")
	}
}

// requestWith is a request of the cluster's form changed by edit, signed.
func requestWith(t *testing.T, clusterID string, edit func(*x509.CertificateRequest)) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("minosd://cluster/" + clusterID)
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: clusterID}, URIs: []*url.URL{u}, SignatureAlgorithm: x509.ECDSAWithSHA256}
	edit(tmpl)
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func requestOnCurve(t *testing.T, clusterID string, curve elliptic.Curve) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("minosd://cluster/" + clusterID)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: clusterID}, URIs: []*url.URL{u}, SignatureAlgorithm: x509.ECDSAWithSHA256}, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// A cluster whose agents Talos runs refuses an enrolment by join token, with
// the word today's agents know, and the token is not spent; its agents go
// on. It refuses it also when every one of its agents was revoked.
func TestAJoinTokenIsRefusedForAClusterWhoseAgentsTalosRuns(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	cs, mems, reqs := s.firstRequests("cl-1", 2)
	_, jt := s.ownerToken("cl-1")
	if _, err := s.enrolMachines("cl-1", jt, reqs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if err := c.Pickup(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	before := s.bindings("cl-1")
	stray := s.joinToken("cl-1", time.Hour)
	today, _ := s.agentClient("cl-1")
	if err := today.Enrol(context.Background(), stray.file); !errors.Is(err, linkclient.ErrJoinRefused) {
		t.Fatalf("an enrolment by token: %v, want the token refused", err)
	}
	if got := s.tokenState(stray.id); got != "active" {
		t.Errorf("the stray token is %q, want active", got)
	}
	after := s.bindings("cl-1")
	if len(after) != len(before) {
		t.Fatalf("%d bindings, %d before", len(after), len(before))
	}
	for i := range after {
		if !slices.Equal(fieldsOfRow(after[i]), fieldsOfRow(before[i])) {
			t.Errorf("binding %s changed", after[i].Binding)
		}
	}
	for i, mem := range mems {
		if a, err := s.whoamiAs(mem); err != nil || a.status != http.StatusOK {
			t.Errorf("agent %d is not served after the refusal: %+v %v", i, a, err)
		}
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		for _, b := range before {
			if _, err := q.RevokeLinkBinding(ctx, "cl-1", b.Binding, 9); err != nil {
				return err
			}
		}
		return nil
	})
	if err := today.Enrol(context.Background(), stray.file); !errors.Is(err, linkclient.ErrJoinRefused) {
		t.Errorf("with every agent revoked: %v, want the token refused", err)
	}
	if got := s.tokenState(stray.id); got != "active" {
		t.Errorf("the stray token is %q, want active", got)
	}
}

// A cluster of today's form refuses the owner's call, and nothing changes:
// its agent goes on, the token is not spent.
func TestAClusterOfTodaysFormRefusesTheOwnersCall(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	_, mem := s.enrolledAgent("cl-1")
	before := s.bindings("cl-1")
	_, _, reqs := s.firstRequests("cl-1", 1)
	tk, jt := s.ownerToken("cl-1")
	if _, err := s.enrolMachines("cl-1", jt, reqs); !errors.Is(err, attach.ErrEnrolForm) {
		t.Fatalf("the owner's call: %v, want the form refused", err)
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token is %q, want active", got)
	}
	after := s.bindings("cl-1")
	if len(after) != 1 || !slices.Equal(fieldsOfRow(after[0]), fieldsOfRow(before[0])) {
		t.Errorf("the bindings changed: %+v", after)
	}
	if a, err := s.whoamiAs(mem); err != nil || a.status != http.StatusOK {
		t.Errorf("today's agent is not served: %+v %v", a, err)
	}
}

// An attach cut after the hub's commit, run again with a new token, binds
// nothing twice: each agent's binding of before is the answer, and the
// certificate that waits is still the one.
func TestAnAttachRunAgainBindsNothingTwice(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	cs, _, reqs := s.firstRequests("cl-1", 2)
	_, jt := s.ownerToken("cl-1")
	first, err := s.enrolMachines("cl-1", jt, reqs)
	if err != nil {
		t.Fatal(err)
	}
	before := s.bindings("cl-1")
	_, jt2 := s.ownerToken("cl-1")
	again, err := s.enrolMachines("cl-1", jt2, reqs)
	if err != nil {
		t.Fatal(err)
	}
	for i := range again {
		if !again[i].BoundBefore || again[i].Binding != first[i].Binding {
			t.Errorf("agent %d: %+v, want its binding %s again", i, again[i], first[i].Binding)
		}
	}
	after := s.bindings("cl-1")
	if len(after) != len(before) {
		t.Fatalf("%d bindings, %d before", len(after), len(before))
	}
	for i := range after {
		if !slices.Equal(fieldsOfRow(after[i]), fieldsOfRow(before[i])) {
			t.Errorf("binding %s changed", after[i].Binding)
		}
	}
	for _, c := range cs {
		if err := c.Pickup(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// Two owner's calls at once, each with a token of its own, for the same
// agents, on both stores: they are decided one after the other; one binds
// them, the other finds its token revoked by the first, and the agents have
// one binding each.
func TestTwoCallsOfTheOwnerAtOnceOnBothStores(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			st := openStore(t, kind)
			ca, err := pki.NewCA()
			if err != nil {
				t.Fatal(err)
			}
			srv, err := New(Options{CA: ca, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), IPs: []net.IP{net.ParseIP("127.0.0.1")}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			now := time.Now()
			values := make([]string, 2)
			if err := st.Write(ctx, func(q store.Queries) error {
				if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "n", Etag: "e", AttachmentState: "pending"}); err != nil {
					return err
				}
				for i := range values {
					v, hash := auth.NewSecret(auth.JoinTokenPrefix)
					values[i] = v
					if err := q.InsertJoinToken(ctx, store.JoinToken{ID: fmt.Sprintf("jt-%d", i), ClusterID: "cl-1", SecretHash: hash, State: "active",
						ExpiresAt: store.Micros(now.Add(time.Hour)), CreatedAt: store.Micros(now)}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var csrs [][]byte
			for range 3 {
				_, c := request(t, "cl-1")
				csrs = append(csrs, c)
			}
			words := make([]string, 2)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, err := srv.enrolMachines(ctx, values[i], csrs, nil, fmt.Sprintf("192.0.2.%d:1", i+1))
					words[i] = refusedWith(err)
					if err == nil {
						words[i] = "bound"
					}
				}()
			}
			close(start)
			wg.Wait()
			slices.Sort(words)
			if !slices.Equal(words, []string{"bound", "join"}) {
				t.Errorf("the calls ended %v, want one bound and one join", words)
			}
			var bs []store.LinkBinding
			if err := st.Read(ctx, func(q store.Queries) error {
				var err error
				bs, err = q.ListLinkBindings(ctx, "cl-1")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(bs) != 3 {
				t.Errorf("%d bindings, want 3", len(bs))
			}
		})
	}
}

// The calls a stranger can make besides the enrolment are bounded for each
// source, and for all of them; a source over its bound spends nothing of
// another's.
func TestTheStrangersCallsAreBounded(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	l := newStrangerLimits(func() time.Time { return at })
	for i := range 32 {
		if !l.allow("192.0.2.1:4000") {
			t.Fatalf("call %d of a source refused, the burst is 32", i+1)
		}
	}
	if l.allow("192.0.2.1:4001") {
		t.Error("the 33rd call of a source at once was let in")
	}
	if !l.allow("192.0.2.2:4000") {
		t.Error("another source was refused for the first's calls")
	}
	// An IPv6 source is its /64.
	for range 32 {
		l.allow("[2001:db8::1]:1")
	}
	if l.allow("[2001:db8::ffff]:1") {
		t.Error("another address of the same /64 was let in past the bound")
	}
	at = at.Add(time.Second)
	if !l.allow("192.0.2.1:4000") {
		t.Error("a source was refused after a second, which gives it two calls")
	}
	// All of them: past 200 at once, none.
	all := newStrangerLimits(func() time.Time { return at })
	let := 0
	for i := range 300 {
		if all.allow(fmt.Sprintf("198.51.100.%d:1", i%250)) && all.allow(fmt.Sprintf("203.0.113.%d:1", i%250)) {
			let++
		}
	}
	if let > 100 {
		t.Errorf("%d pairs let in at once, want at most 100 (200 calls)", let)
	}
}

// Over the network the bound of a source holds too, and a refused Pickup
// changes nothing.
func TestAFloodOfPickupsIsRefused(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	key, csr := request(t, "cl-1")
	overload := 0
	for range 80 {
		if _, err := s.rawPickup("cl-1", key, csr); refusedWith(err) == string(RefusedOverload) {
			overload++
		}
	}
	if overload == 0 {
		t.Error("80 Pickups at once from one source were all served")
	}
	if len(s.bindings("cl-1")) != 0 {
		t.Error("a binding was made")
	}
}

// The hub signs the name of the binding it made, and takes nothing of the
// request but its key.
func TestTheHubWritesTheNameOfTheCertificate(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	key, csr := request(t, "cl-1")
	r, _ := attach.ReadAgentRequest("cl-1", pemRequest(csr))
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, []attach.AgentRequest{r})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.rawPickup("cl-1", key, csr)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(resp.GetCertificate())
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.URIs) != 1 || cert.URIs[0].String() != bindingURI("cl-1", bound[0].Binding) {
		t.Errorf("the certificate names %v, want only %s", cert.URIs, bindingURI("cl-1", bound[0].Binding))
	}
	if cert.Subject.String() != "CN=cl-1" || cert.IsCA || len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("subject %q, CA %v, uses %v", cert.Subject, cert.IsCA, cert.ExtKeyUsage)
	}
}

// The owner's call and the Pickup are reached only by a connection without
// a certificate, at their exact paths; with a certificate there is neither,
// so that a certificate never stands in for a join token or a proof.
func TestTheOwnersCallAndThePickupNeedNoCertificateAndTakeNone(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	none := s.client()
	for _, path := range []string{EnrolMachinesPath + "/", PickupPath + "/", "/" + strings.ToUpper(PickupPath[1:])} {
		status, reason, _ := s.post(none, http.MethodPost, path, nil, nil)
		if status != http.StatusUnauthorized || reason != string(RefusedCertificate) {
			t.Errorf("POST %s without a certificate: %d, reason %q", path, status, reason)
		}
	}
	if status, reason, _ := s.post(none, http.MethodPost, EnrolMachinesPath, nil, nil); reason != string(RefusedJoin) {
		t.Errorf("the owner's call without a certificate: %d, reason %q; want its own refusal %q", status, reason, RefusedJoin)
	}
	if status, reason, _ := s.post(none, http.MethodPost, PickupPath, nil, nil); reason != string(RefusedRequest) {
		t.Errorf("the pickup without a certificate: %d, reason %q; want its own refusal %q", status, reason, RefusedRequest)
	}
	s.cluster("cl-2")
	tk := s.joinToken("cl-2", time.Hour)
	_, csr := request(t, "cl-2")
	body, err := proto.Marshal(&linkv1alpha1.EnrolMachinesRequest{JoinToken: tk.value, CertificateRequests: [][]byte{csr}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{EnrolMachinesPath, PickupPath} {
		if status, _, answer := s.post(s.client(a.cert), http.MethodPost, path, body, nil); status != http.StatusNotFound {
			t.Errorf("%s on a connection with a certificate: %d %s, want 404", path, status, answer)
		}
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token is %q: a call over a certificate spent it", got)
	}
}

// An agent with its directory on disk: the request the owner reads is the
// one file of RequestFile, a request and nothing else, the key in another
// file; made once; and once the certificate is collected, the identity is
// kept and the request and the first key are gone from the directory.
func TestAnAgentCollectsIntoItsDirectory(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	dir := filepath.Join(t.TempDir(), "agent")
	fs, err := linkclient.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: fs, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx := context.Background()
	if err := c.Pickup(ctx); !errors.Is(err, linkclient.ErrNoRequest) {
		t.Errorf("a pickup before any request: %v, want ErrNoRequest", err)
	}
	made, err := c.FirstRequest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.FirstRequest(ctx)
	if err != nil || !bytes.Equal(made, again) {
		t.Fatalf("a second FirstRequest made another request: %v", err)
	}
	file, err := os.ReadFile(filepath.Join(dir, linkclient.RequestFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(file, []byte("PRIVATE KEY")) || strings.Count(string(file), "-----BEGIN") != 1 {
		t.Fatalf("the request file holds more than a request:\n%d bytes", len(file))
	}
	r, err := attach.ReadAgentRequest("cl-1", file)
	if err != nil || !bytes.Equal(r.DER, made) {
		t.Fatalf("the owner reads %v", err)
	}
	// Before the owner binds it, nothing waits.
	if err := c.Pickup(ctx); !errors.Is(err, linkclient.ErrUnknown) {
		t.Errorf("a pickup before the owner's call: %v, want ErrUnknown", err)
	}
	_, jt := s.ownerToken("cl-1")
	bound, err := s.enrolMachines("cl-1", jt, []attach.AgentRequest{r})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Pickup(ctx); err != nil {
		t.Fatalf("pickup: %v", err)
	}
	if c.Binding() != bindingURI("cl-1", bound[0].Binding) {
		t.Errorf("the client uses %q, want the binding %s", c.Binding(), bound[0].Binding)
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, n := range names {
		left = append(left, n.Name())
	}
	if !slices.Equal(left, []string{"link-identity.pem"}) {
		t.Errorf("the directory holds %v after the pickup, want the identity alone", left)
	}
	// A new process on the directory takes the identity and asks nothing.
	c2, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: fs, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c2.Close)
	if ok, err := c2.Load(ctx); !ok || err != nil {
		t.Fatalf("load: %v %v", ok, err)
	}
	if _, err := c2.FirstRequest(ctx); err == nil {
		t.Error("an agent with an identity made a first request")
	}
}
