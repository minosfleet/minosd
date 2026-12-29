package link

import (
	"bytes"
	"context"
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	_ "modernc.org/sqlite"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres"
	"github.com/minosfleet/minosd/internal/store/postgres/pgtest"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// The rule of the keys of an agent that Talos runs, held by the hub. The
// expected states are written from the rule (K the current key, P the
// previous), never read from the code: a key is named by the SHA-256 of
// the SubjectPublicKeyInfo the standard library's parser reads out of a
// certificate or a request.

// spki names the key of a certificate in DER.
func spki(t *testing.T, der []byte) string {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// spkiOfRequest names the key of a certificate request in DER.
func spkiOfRequest(t *testing.T, csr []byte) string {
	t.Helper()
	r, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(r.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// recorded is the certificate as the store keeps it, written by hand.
func recorded(t *testing.T, der []byte) store.IssuedCertificate {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return store.IssuedCertificate{KeyFingerprint: spki(t, der), PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		NotBefore: c.NotBefore.Unix(), NotAfter: c.NotAfter.Unix()}
}

// request is a new key and its certificate request for the cluster.
func request(t *testing.T, clusterID string) (crypto.Signer, []byte) {
	t.Helper()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, clusterID)
	if err != nil {
		t.Fatal(err)
	}
	return key, csr
}

// nextSecond waits until the clock is in the next second: a certificate
// signed after it begins later than one signed before, as X.509 counts.
func nextSecond() {
	now := time.Now()
	time.Sleep(now.Truncate(time.Second).Add(time.Second + 10*time.Millisecond).Sub(now))
}

// pinnedAgent records an agent that Talos runs for the cluster, bound and
// active with cert as its first certificate (an agent certificate of the
// stand's CA for id), as an attach of that form leaves it.
func pinnedAgent(t *testing.T, st store.Store, id pki.AgentIdentity, der []byte) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(q store.Queries) error {
		if _, err := q.GetCluster(ctx, id.ClusterID); errors.Is(err, store.ErrNotFound) {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id.ClusterID, Name: "name-of-" + id.ClusterID, Etag: "e", AttachmentState: "pending"}); err != nil {
				return err
			}
		}
		if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: string(id.Binding), ClusterID: id.ClusterID, CreatedAt: 1, BoundBy: store.LinkBoundByAttach}); err != nil {
			return err
		}
		if ok, err := q.ActivateLinkBindingWithKey(ctx, string(id.Binding), recorded(t, der)); err != nil || !ok {
			return errors.Join(err, errors.New("not activated"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// pinned is an agent of the stand that Talos runs, with its first
// certificate.
func (s *stand) pinned(clusterID string) agent {
	s.t.Helper()
	a := issue(s.t, s.ca, pki.AgentIdentity{ClusterID: clusterID, Binding: pki.NewBinding()})
	pinnedAgent(s.t, s.store, a.id, a.cert.Certificate[0])
	s.keys = append(s.keys, keyForms(s.t, a.cert.PrivateKey)...)
	return a
}

func row(t *testing.T, st store.Store, binding string) store.LinkBinding {
	t.Helper()
	var b store.LinkBinding
	if err := st.Read(context.Background(), func(q store.Queries) error {
		var err error
		b, err = q.GetLinkBinding(context.Background(), binding)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

// wantKeys holds the binding's state, current key and previous key.
func wantKeys(t *testing.T, what string, b store.LinkBinding, state, k, p string) {
	t.Helper()
	if b.State != state || b.KeyFingerprint.String != k || b.PrevKeyFingerprint.String != p || b.PrevKeyFingerprint.Valid != (p != "") {
		t.Errorf("%s: the binding is %s with K %.8s, P %.8s (set %v); want %s with K %.8s, P %.8s", what, b.State,
			b.KeyFingerprint.String, b.PrevKeyFingerprint.String, b.PrevKeyFingerprint.Valid, state, k, p)
	}
}

// renewWith sends a renewal for csr over a connection that shows cert, as
// any caller may: what the agent's client would send, without its checks.
func (s *stand) renewWith(cert tls.Certificate, csr []byte) ([]byte, error) {
	s.t.Helper()
	raw := linkv1alpha1connect.NewAgentLinkClient(s.client(cert), "https://"+s.addr)
	resp, err := raw.Renew(context.Background(), connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: csr}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.GetCertificate(), nil
}

// refusedWith is the hub's word in a refusal; "" for none.
func refusedWith(err error) string {
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return cerr.Meta().Get(RefusedHeader)
	}
	return ""
}

func (s *stand) copiedOnes() (copied, announced []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.copied), slices.Clone(s.announced)
}

// Case 1: under the current key, for a new key: the new key is signed for
// seven days, the current key becomes the previous, and the record keeps
// the certificate issued.
func TestARenewalUnderTheCurrentKeySignsTheNextKey(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	k0 := spki(t, a.cert.Certificate[0])
	_, csr := request(t, "cl-1")
	asked := time.Now()
	der, err := s.renewWith(a.cert, csr)
	answered := time.Now()
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if spki(t, der) != spkiOfRequest(t, csr) {
		t.Error("the certificate is not for the key asked for")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.ca.Identify(cert); err != nil || id != a.id {
		t.Errorf("the certificate speaks for %+v, %v; want %+v", id, err, a.id)
	}
	// Seven days, by the requirement, from the moment it was signed: the
	// certificate's dates are whole seconds.
	week := 7 * 24 * time.Hour
	if cert.NotAfter.Before(asked.Add(week).Truncate(time.Second)) || cert.NotAfter.After(answered.Add(week)) {
		t.Errorf("the certificate ends %v, signed between %v and %v: not seven days", cert.NotAfter, asked, answered)
	}
	b := row(t, s.store, string(a.id.Binding))
	wantKeys(t, "after a renewal", b, store.LinkBindingActive, spkiOfRequest(t, csr), k0)
	if want := recorded(t, der); b.LastCert.String != want.PEM || b.CertNotBefore.Int64 != want.NotBefore || b.CertNotAfter.Int64 != want.NotAfter {
		t.Error("the record does not keep the certificate issued")
	}
	if c, _ := s.copiedOnes(); len(c) != 0 {
		t.Errorf("revocations recorded: %v", c)
	}
	s.noSecretIn("the log", s.logs.String())
}

// Case 2: the answer to case 1 was lost, and the same request comes again
// under what is now the previous key: it is answered with the certificate
// issued then, to the byte, and nothing changes.
func TestALostRenewalIsAnsweredAgain(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	_, csr := request(t, "cl-1")
	first, err := s.renewWith(a.cert, csr)
	if err != nil {
		t.Fatal(err)
	}
	// The first answer is dropped here: the agent never saw it.
	after := row(t, s.store, string(a.id.Binding))
	for i := range 2 {
		again, err := s.renewWith(a.cert, csr)
		if err != nil {
			t.Fatalf("the renewal sent again (%d): %v", i+1, err)
		}
		if !bytes.Equal(again, first) {
			t.Errorf("the renewal sent again (%d) was answered with another certificate", i+1)
		}
	}
	if got := row(t, s.store, string(a.id.Binding)); got != after {
		t.Errorf("the record changed:\n got %+v\nwant %+v", got, after)
	}
	if c, _ := s.copiedOnes(); len(c) != 0 {
		t.Errorf("revocations recorded: %v", c)
	}
}

// Case 3: a copy of the agent's directory renews after the original did:
// under the previous key, for another key. The binding is revoked, the
// owner can read why, and the original is refused from then on too.
func TestACopyThatRenewsSecondRevokesTheBinding(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	k0 := spki(t, a.cert.Certificate[0])
	key1, csr1 := request(t, "cl-1")
	der1, err := s.renewWith(a.cert, csr1)
	if err != nil {
		t.Fatal(err)
	}
	_, csr2 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr2); refusedWith(err) != string(RefusedRevoked) {
		t.Fatalf("the copy's renewal: %v, want revoked", err)
	}
	b := row(t, s.store, string(a.id.Binding))
	wantKeys(t, "after the copy's renewal", b, store.LinkBindingRevoked, spkiOfRequest(t, csr1), k0)
	if b.LastCert.String != recorded(t, der1).PEM {
		t.Error("the copy's renewal changed the certificate recorded")
	}
	want := []string{"cl-1 " + string(a.id.Binding)}
	if c, ann := s.copiedOnes(); !slices.Equal(c, want) || !slices.Equal(ann, want) {
		t.Errorf("the revocation was recorded %v and announced %v, want %v", c, ann, want)
	}
	var ev store.AuditEvent
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		var err error
		ev, err = q.GetAuditEvent(context.Background(), "copied-"+string(a.id.Binding))
		return err
	}); err != nil || ev.ResourceID.String != "cl-1" {
		t.Errorf("the owner has no record of why: %+v, %v", ev, err)
	}
	// The original, with the certificate the hub signed for it, is
	// refused: a copy that renews ends both at the second's renewal.
	orig := tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}
	if a, err := s.whoami(s.client(orig)); err != nil || a.status != 403 || a.body["refused"] != string(RefusedRevoked) {
		t.Errorf("the original after the copy's renewal: %+v, %v", a, err)
	}
	if _, err := s.renewWith(orig, csr2); refusedWith(err) != string(RefusedRevoked) {
		t.Errorf("the original's renewal after the revocation: %v", err)
	}
	if c, _ := s.copiedOnes(); len(c) != 1 {
		t.Errorf("a revoked binding was revoked again: %v", c)
	}
	s.noSecretIn("the log", s.logs.String())
}

// Under a key that is neither the current nor the previous and whose
// certificate is not newer than the record's, an ordinary call is refused
// and the binding stays: the owner is told once per key, however many
// calls come under it. A renewal under such a key is evidence of two
// holders: it revokes the binding, with its record for the owner, and the
// agent under the current key is refused from then on.
func TestACallUnderAKeyTheBindingNoLongerServesIsRefused(t *testing.T) {
	refusedAll := func(t *testing.T, s *stand, id pki.AgentIdentity, old, cur tls.Certificate) {
		t.Helper()
		before := row(t, s.store, string(id.Binding))
		for range 3 {
			a, err := s.whoami(s.client(old))
			s.wantRefused("a call under the old key", a, err, http.StatusUnauthorized, RefusedCertificate)
		}
		if got := row(t, s.store, string(id.Binding)); got != before {
			t.Error("a refused call changed the record")
		}
		if a, err := s.whoami(s.client(cur)); err != nil || a.status != http.StatusOK {
			t.Errorf("the agent under its current key: %+v, %v", a, err)
		}
		if c, _ := s.copiedOnes(); len(c) != 0 {
			t.Errorf("revocations recorded: %v", c)
		}
		leaf, err := x509.ParseCertificate(old.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		want := []string{id.ClusterID + " " + string(id.Binding) + " " + leaf.NotBefore.UTC().Format(time.RFC3339)}
		s.mu.Lock()
		got := slices.Clone(s.oldKeys)
		s.mu.Unlock()
		if !slices.Equal(got, want) {
			t.Errorf("the old key was told of as %v, want once: %v", got, want)
		}
		// The renewal under it.
		_, csr := request(t, id.ClusterID)
		if _, err := s.renewWith(old, csr); refusedWith(err) != string(RefusedRevoked) {
			t.Errorf("a renewal under the old key: %v, want revoked", err)
		}
		after := row(t, s.store, string(id.Binding))
		wantKeys(t, "after the renewal under the old key", after, store.LinkBindingRevoked, before.KeyFingerprint.String, before.PrevKeyFingerprint.String)
		if c, ann := s.copiedOnes(); !slices.Equal(c, []string{id.ClusterID + " " + string(id.Binding)}) || len(ann) != 1 {
			t.Errorf("the revocation was recorded %v and announced %v, want once", c, ann)
		}
		if a, err := s.whoami(s.client(cur)); err != nil || a.status != http.StatusForbidden || a.body["refused"] != string(RefusedRevoked) {
			t.Errorf("the agent under the current key after the revocation: %+v, %v", a, err)
		}
		s.mu.Lock()
		n := len(s.oldKeys)
		s.mu.Unlock()
		if n != 1 {
			t.Errorf("the renewal was also told of as a call under a replaced key: %d", n)
		}
		s.noSecretIn("the log", s.logs.String())
	}
	t.Run("a certificate older than the record's", func(t *testing.T) {
		s := newStand(t)
		id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
		older := issue(t, s.ca, id)
		nextSecond()
		first := issue(t, s.ca, id)
		pinnedAgent(t, s.store, id, first.cert.Certificate[0])
		refusedAll(t, s, id, older.cert, first.cert)
	})
	t.Run("a certificate of the same second as the record's", func(t *testing.T) {
		s := newStand(t)
		id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
		var same, first agent
		for {
			same, first = issue(t, s.ca, id), issue(t, s.ca, id)
			a, err1 := x509.ParseCertificate(same.cert.Certificate[0])
			b, err2 := x509.ParseCertificate(first.cert.Certificate[0])
			if err1 != nil || err2 != nil {
				t.Fatal(err1, err2)
			}
			if a.NotBefore.Equal(b.NotBefore) {
				break
			}
		}
		pinnedAgent(t, s.store, id, first.cert.Certificate[0])
		refusedAll(t, s, id, same.cert, first.cert)
	})
	t.Run("an original that renews twice, and a copy that did not", func(t *testing.T) {
		s := newStand(t)
		a := s.pinned("cl-1")
		key1, csr1 := request(t, "cl-1")
		der1, err := s.renewWith(a.cert, csr1)
		if err != nil {
			t.Fatal(err)
		}
		// After one renewal the copy's key is the previous one: served.
		if got, err := s.whoami(s.client(a.cert)); err != nil || got.status != http.StatusOK {
			t.Errorf("the previous key after one renewal: %+v, %v", got, err)
		}
		key2, csr2 := request(t, "cl-1")
		der2, err := s.renewWith(tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}, csr2)
		if err != nil {
			t.Fatal(err)
		}
		wantKeys(t, "after two renewals", row(t, s.store, string(a.id.Binding)), store.LinkBindingActive, spkiOfRequest(t, csr2), spkiOfRequest(t, csr1))
		refusedAll(t, s, a.id, a.cert, tls.Certificate{Certificate: [][]byte{der2}, PrivateKey: key2})
	})
}

// A call under a replaced key whose record for the owner fails is refused
// all the same, and the next call under it tries the record again.
func TestACallUnderAReplacedKeyNotRecordedIsRecordedLater(t *testing.T) {
	s := newStand(t)
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	older := issue(t, s.ca, id)
	nextSecond()
	first := issue(t, s.ca, id)
	pinnedAgent(t, s.store, id, first.cert.Certificate[0])
	s.mu.Lock()
	s.oldKeyErr = errors.New("the audit log is full")
	s.mu.Unlock()
	got, err := s.whoami(s.client(older.cert))
	s.wantRefused("a call under the old key", got, err, http.StatusUnauthorized, RefusedCertificate)
	s.mu.Lock()
	s.oldKeyErr = nil
	s.mu.Unlock()
	got, err = s.whoami(s.client(older.cert))
	s.wantRefused("a call under the old key again", got, err, http.StatusUnauthorized, RefusedCertificate)
	s.mu.Lock()
	n := len(s.oldKeys)
	s.mu.Unlock()
	if n != 1 {
		t.Errorf("the old key was told of %d times, want once after the record failed once", n)
	}
	if b := row(t, s.store, string(id.Binding)); b.State != store.LinkBindingActive || b.KeyFingerprint.String != spki(t, first.cert.Certificate[0]) {
		t.Errorf("the binding changed: %s", b.State)
	}
}

// Today's form keeps no key: an agent of it is served under any
// certificate the hub's CA issued for its binding, as always.
func TestTodaysFormIsServedUnderAnyCertificateOfItsBinding(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	older := a
	nextSecond()
	newer := issue(t, s.ca, a.id)
	for name, c := range map[string]tls.Certificate{"the older": older.cert, "the newer": newer.cert} {
		if got, err := s.whoami(s.client(c)); err != nil || got.status != http.StatusOK {
			t.Errorf("%s certificate of today's form: %+v, %v", name, got, err)
		}
	}
	if len(s.oldKeys) != 0 {
		t.Errorf("today's form was told of as replaced keys: %v", s.oldKeys)
	}
}

// Case 4: the hub's store was restored from a copy made before the agent's
// last renewal. The agent's certificate is of the hub's CA, for the
// binding, newer than the record's: its key is taken as the current one,
// and the renewal goes on as in case 1.
func TestARestoredHubTakesTheAgentsNewerCertificate(t *testing.T) {
	s := newStand(t)
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	restored := issue(t, s.ca, id)
	nextSecond()
	newer := issue(t, s.ca, id)
	pinnedAgent(t, s.store, id, restored.cert.Certificate[0])
	_, csr := request(t, "cl-1")
	der, err := s.renewWith(newer.cert, csr)
	if err != nil {
		t.Fatalf("the renewal of an agent newer than the restored record: %v", err)
	}
	if spki(t, der) != spkiOfRequest(t, csr) {
		t.Error("the certificate is not for the key asked for")
	}
	wantKeys(t, "after it", row(t, s.store, string(id.Binding)), store.LinkBindingActive, spkiOfRequest(t, csr), spki(t, newer.cert.Certificate[0]))
	// From here the rule is the ordinary one: the same request again is
	// answered again.
	again, err := s.renewWith(newer.cert, csr)
	if err != nil || !bytes.Equal(again, der) {
		t.Errorf("the renewal sent again after a restore: %v", err)
	}
}

// Under the current key, a request for a key the binding had is refused,
// and nothing changes: a next key is new.
func TestARenewalForAKeyTheBindingHadIsRefused(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	k0 := spki(t, a.cert.Certificate[0])
	same, err := pki.NewAgentCSR(a.cert.PrivateKey.(crypto.Signer), "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	before := row(t, s.store, string(a.id.Binding))
	if _, err := s.renewWith(a.cert, same); refusedWith(err) != string(RefusedRequest) {
		t.Errorf("a renewal for the current key: %v, want request", err)
	}
	if got := row(t, s.store, string(a.id.Binding)); got != before {
		t.Error("a refused renewal changed the record")
	}
	key1, csr1 := request(t, "cl-1")
	der1, err := s.renewWith(a.cert, csr1)
	if err != nil {
		t.Fatal(err)
	}
	before = row(t, s.store, string(a.id.Binding))
	if _, err := s.renewWith(tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}, same); refusedWith(err) != string(RefusedRequest) {
		t.Errorf("a renewal for the previous key: %v, want request", err)
	}
	if got := row(t, s.store, string(a.id.Binding)); got != before {
		t.Error("a refused renewal changed the record")
	}
	wantKeys(t, "after the refusals", before, store.LinkBindingActive, spkiOfRequest(t, csr1), k0)
	// A request of another cluster, under the current key: refused, and
	// nothing changes.
	_, other := request(t, "cl-2")
	if _, err := s.renewWith(tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}, other); refusedWith(err) != string(RefusedRequest) {
		t.Errorf("a renewal with another cluster's request: %v", err)
	}
	if got := row(t, s.store, string(a.id.Binding)); got != before {
		t.Error("a refused renewal changed the record")
	}
}

// A revocation that cannot be recorded for the owner is not made: the
// renewal is answered "unavailable", nothing is signed, and the record is
// as it was.
func TestARevocationThatCannotBeRecordedIsNotMade(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	_, csr1 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr1); err != nil {
		t.Fatal(err)
	}
	before := row(t, s.store, string(a.id.Binding))
	s.mu.Lock()
	s.copiedErr = errors.New("the audit log is full")
	s.mu.Unlock()
	_, csr2 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr2); refusedWith(err) != string(RefusedUnavailable) {
		t.Errorf("the copy's renewal while its revocation cannot be recorded: %v, want unavailable", err)
	}
	if got := row(t, s.store, string(a.id.Binding)); got != before {
		t.Error("the record changed")
	}
}

// Today's form, as agents in the field run it: a renewal whose answer was
// lost is sent again with a new key, and the hub signs it, as it always
// did; nothing of the keys is recorded.
func TestTodaysFormIsRenewedAsBefore(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	c, mem := s.enrolledAgent("cl-1")
	_, cert := s.identityOf(mem)
	for i := range 3 {
		_, csr := request(t, "cl-1")
		der, err := s.renewWith(cert, csr)
		if err != nil {
			t.Fatalf("renewal %d of today's form under the first certificate: %v", i+1, err)
		}
		if spki(t, der) != spkiOfRequest(t, csr) {
			t.Error("the certificate is not for the key asked for")
		}
	}
	if err := c.Renew(context.Background()); err != nil {
		t.Fatalf("today's client: %v", err)
	}
	b, _ := s.binding("cl-1")
	if b.Form != store.LinkFormDeployment || b.State != store.LinkBindingActive || b.KeyFingerprint.Valid || b.PrevKeyFingerprint.Valid || b.LastCert.Valid {
		t.Errorf("today's binding after its renewals: %+v", b)
	}
}

// An agent that sends the same request again (this version, pinned) to a
// hub that renews by today's rule, as every hub before this one does: the
// hub signs it again, and the agent takes it.
func TestAPinnedAgentRenewsWithAHubOfTodaysRule(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	_, mem := s.enrolledAgent("cl-1")
	saved, err := mem.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	key, csr := request(t, "cl-1")
	// Sent once by a process that ended before its answer came.
	if _, err := s.renewWith(tls.Certificate{Certificate: [][]byte{saved.Certificate}, PrivateKey: saved.Key}, csr); err != nil {
		t.Fatal(err)
	}
	if err := mem.SavePending(context.Background(), &linkclient.Pending{Key: key, Request: csr}); err != nil {
		t.Fatal(err)
	}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if ok, err := c.Load(context.Background()); err != nil || !ok {
		t.Fatal(err)
	}
	if err := c.Renew(context.Background()); err != nil {
		t.Fatalf("the pinned agent's renewal with a hub of today's rule: %v", err)
	}
	_, now := s.identityOf(mem)
	if spki(t, now.Certificate[0]) != spkiOfRequest(t, csr) {
		t.Error("the agent did not keep the certificate of the request it kept")
	}
	if p, err := mem.LoadPending(context.Background()); err != nil || p != nil {
		t.Errorf("the renewal is still kept: %v", err)
	}
}

// losingStore stands for a hub whose answer to a renewal is lost after
// its write was committed: while lose is set, a Write that committed waits
// until its caller has given up.
type losingStore struct {
	store.Store
	mu   sync.Mutex
	lose int
}

func (l *losingStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	err := l.Store.Write(ctx, fn)
	l.mu.Lock()
	lose := l.lose > 0
	if lose {
		l.lose--
	}
	l.mu.Unlock()
	if lose {
		time.Sleep(time.Second)
	}
	return err
}

// The agent's own client, its directory on disk, against the hub: a crash
// at each step of a renewal leaves the agent bound, with the key the hub
// recorded.
func TestAPinnedAgentSurvivesACrashAtEachStep(t *testing.T) {
	var losing *losingStore
	s := newStandOn(t, nil, func(st store.Store) store.Store { losing = &losingStore{Store: st}; return losing })
	a := s.pinned("cl-1")
	dir := filepath.Join(t.TempDir(), "state")
	fs, err := linkclient.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := fs.Save(ctx, &linkclient.Identity{Key: a.cert.PrivateKey.(crypto.Signer), Certificate: a.cert.Certificate[0]}); err != nil {
		t.Fatal(err)
	}
	start := func() *linkclient.Client {
		t.Helper()
		c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: fs, KeyPinned: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		if ok, err := c.Load(ctx); err != nil || !ok {
			t.Fatalf("load: %v, %v", ok, err)
		}
		return c
	}
	current := func() string {
		t.Helper()
		id, err := fs.Load(ctx)
		if err != nil || id == nil {
			t.Fatal(err)
		}
		return spki(t, id.Certificate)
	}
	k0 := current()

	// 1. A crash after the next key was kept, before it was sent.
	key1, csr1 := request(t, "cl-1")
	if err := fs.SavePending(ctx, &linkclient.Pending{Key: key1, Request: csr1}); err != nil {
		t.Fatal(err)
	}
	if err := start().Renew(ctx); err != nil {
		t.Fatalf("the renewal after a crash before the send: %v", err)
	}
	k1 := spkiOfRequest(t, csr1)
	if current() != k1 {
		t.Error("the agent does not hold the key it kept before the crash")
	}
	wantKeys(t, "after a crash before the send", row(t, s.store, string(a.id.Binding)), store.LinkBindingActive, k1, k0)

	// 2. A crash after the send, before the answer was kept: the answer is
	// lost, and the process that starts next sends the same again.
	losing.mu.Lock()
	losing.lose = 1
	losing.mu.Unlock()
	c := start()
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	err = c.Renew(short)
	cancel()
	if err == nil {
		t.Fatal("the renewal whose answer was lost succeeded")
	}
	signed := row(t, s.store, string(a.id.Binding))
	if signed.PrevKeyFingerprint.String != k1 || signed.KeyFingerprint.String == k1 {
		t.Fatal("the hub did not sign the renewal whose answer was lost")
	}
	c.Close()
	if err := start().Renew(ctx); err != nil {
		t.Fatalf("the renewal sent again after the restart: %v", err)
	}
	if current() != signed.KeyFingerprint.String {
		t.Error("the agent does not hold the key the hub signed")
	}
	if got := row(t, s.store, string(a.id.Binding)); got != signed {
		t.Error("the renewal sent again changed the record")
	}
	k2 := signed.KeyFingerprint.String

	// 3. A crash after the answer was kept, before the renewal was
	// forgotten: the renewal kept is for the key in use.
	id, err := fs.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := pki.NewAgentCSR(id.Key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.SavePending(ctx, &linkclient.Pending{Key: id.Key, Request: stale}); err != nil {
		t.Fatal(err)
	}
	if err := start().Renew(ctx); err != nil {
		t.Fatalf("the renewal after a crash before the renewal was forgotten: %v", err)
	}
	b := row(t, s.store, string(a.id.Binding))
	wantKeys(t, "after a crash before the renewal was forgotten", b, store.LinkBindingActive, current(), k2)
	if current() == k2 {
		t.Error("no new key was asked for")
	}
	if c, _ := s.copiedOnes(); len(c) != 0 {
		t.Errorf("revocations recorded: %v", c)
	}
	s.noSecretIn("the log", s.logs.String())
}

// openStore opens a store of each kind for the tests that run on both: a
// SQLite file, and a database of the PostgreSQL server of the tests (make
// store-postgres-test names one; without it the PostgreSQL half is
// skipped).
func openStore(t *testing.T, kind string) store.Store {
	t.Helper()
	ctx := context.Background()
	var (
		st  store.Store
		err error
	)
	switch kind {
	case "sqlite":
		st, err = sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	case "postgres":
		st, err = postgres.Open(ctx, pgtest.Get(t).Database(t))
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// Renewals of one binding at once, on both stores: they are decided one
// after the other, so they end in the cases of the rule and never in two
// certificates for two keys.
func TestRenewalsAtOnceOnBothStores(t *testing.T) {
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
			const at = 8
			renew := func(t *testing.T, a agent, csrs [][]byte) ([][]byte, []string) {
				t.Helper()
				presented, err := x509.ParseCertificate(a.cert.Certificate[0])
				if err != nil {
					t.Fatal(err)
				}
				certs, words := make([][]byte, at), make([]string, at)
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i := range at {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						der, err := srv.renewPinned(context.Background(), a.id, presented, csrs[i], "test")
						certs[i], words[i] = der, refusedWith(err)
						if err != nil && words[i] == "" {
							words[i] = err.Error()
						}
					}()
				}
				close(start)
				wg.Wait()
				return certs, words
			}
			t.Run("each for a key of its own", func(t *testing.T) {
				a := issue(t, ca, pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()})
				pinnedAgent(t, st, a.id, a.cert.Certificate[0])
				csrs := make([][]byte, at)
				for i := range csrs {
					_, csrs[i] = request(t, "cl-1")
				}
				certs, words := renew(t, a, csrs)
				var signed []int
				for i := range at {
					switch {
					case certs[i] != nil:
						signed = append(signed, i)
					case words[i] != string(RefusedRevoked):
						t.Errorf("renewal %d: %q, want a certificate or revoked", i, words[i])
					}
				}
				// The first decided signs (case 1); every other is under
				// what is then the previous key for another key (case 3).
				if len(signed) != 1 {
					t.Fatalf("%d renewals got a certificate, want exactly 1", len(signed))
				}
				w := signed[0]
				wantKeys(t, "after them", row(t, st, string(a.id.Binding)), store.LinkBindingRevoked, spkiOfRequest(t, csrs[w]), spki(t, a.cert.Certificate[0]))
			})
			t.Run("all for one key", func(t *testing.T) {
				a := issue(t, ca, pki.AgentIdentity{ClusterID: "cl-2", Binding: pki.NewBinding()})
				pinnedAgent(t, st, a.id, a.cert.Certificate[0])
				_, csr := request(t, "cl-2")
				certs, words := renew(t, a, slices.Repeat([][]byte{csr}, at))
				for i := range at {
					if certs[i] == nil || !bytes.Equal(certs[i], certs[0]) {
						t.Errorf("renewal %d: %q; want the one certificate", i, words[i])
					}
				}
				wantKeys(t, "after them", row(t, st, string(a.id.Binding)), store.LinkBindingActive, spkiOfRequest(t, csr), spki(t, a.cert.Certificate[0]))
			})
		})
	}
}

// heldStore holds the next held reads of the server for a while: a call in
// flight on a connection, which keeps that connection from being idle.
type heldStore struct {
	store.Store
	mu   sync.Mutex
	held int
}

func (h *heldStore) Read(ctx context.Context, fn func(store.Queries) error) error {
	h.mu.Lock()
	hold := h.held > 0
	if hold {
		h.held--
	}
	h.mu.Unlock()
	if hold {
		time.Sleep(1500 * time.Millisecond)
	}
	return h.Store.Read(ctx, fn)
}

// A connection that stays busy across a renewal still shows the certificate
// of before, which is then the previous key. The next renewal does not go
// over it: it would be, to the hub, a copy of the agent asking for a new
// key under the previous one. Nor does any call once that connection is
// free: after two renewals the hub refuses its key.
func TestARenewalIsNotSentOverAConnectionOfTheCertificateBefore(t *testing.T) {
	var held *heldStore
	s := newStandOn(t, nil, func(st store.Store) store.Store { held = &heldStore{Store: st}; return held })
	a := s.pinned("cl-1")
	mem := &linkclient.MemoryStore{}
	ctx := context.Background()
	if err := mem.Save(ctx, &linkclient.Identity{Key: a.cert.PrivateKey.(crypto.Signer), Certificate: a.cert.Certificate[0]}); err != nil {
		t.Fatal(err)
	}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if ok, err := c.Load(ctx); err != nil || !ok {
		t.Fatal(err)
	}
	held.mu.Lock()
	held.held = 1
	held.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Its answer does not matter: it holds its connection.
		_, _ = c.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
	}()
	time.Sleep(300 * time.Millisecond)
	if err := c.Renew(ctx); err != nil {
		t.Fatalf("the first renewal: %v", err)
	}
	if err := c.Renew(ctx); err != nil {
		t.Fatalf("the renewal after it, while a connection of the certificate before is busy: %v", err)
	}
	<-done
	// The busy connection showed the key replaced twice since: once its
	// call has ended it is not used again, and the next call is served
	// on a connection of the certificate in use.
	if _, err := c.Hello(ctx, linkclient.Hello{Stream: "s2", KeyGeneration: "k1", BufferedLow: 1}); errors.Is(err, linkclient.ErrCertificate) {
		t.Errorf("a call after two renewals went over the connection of the key before: %v", err)
	}
	b := row(t, s.store, string(a.id.Binding))
	if b.State != store.LinkBindingActive {
		t.Errorf("the binding is %s", b.State)
	}
	if c, _ := s.copiedOnes(); len(c) != 0 {
		t.Errorf("revocations recorded: %v", c)
	}
}

// setRecord sets the recorded certificate of a binding by hand, in the
// stand's database: what a fault of the record would leave. The times only
// go forward there.
func (s *stand) setRecord(binding string, der []byte) {
	s.t.Helper()
	r := recorded(s.t, der)
	s.rawExec(`UPDATE link_bindings SET last_cert = ?, cert_not_before = ?, cert_not_after = ? WHERE binding = ?`, r.PEM, r.NotBefore, r.NotAfter, binding)
}

// rawExec runs a statement on the stand's database by hand.
func (s *stand) rawExec(query string, args ...any) {
	s.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(s.path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	if res, err := db.Exec(query, args...); err != nil {
		s.t.Fatal(err)
	} else if n, err := res.RowsAffected(); err != nil || n != 1 {
		s.t.Fatalf("%d rows changed: %v", n, err)
	}
}

// Case 4 asks for a new key too: a request for the presented key, the
// record's current key or its previous key is refused, and nothing
// changes.
func TestARestoredHubRefusesAKeyTheBindingHad(t *testing.T) {
	s := newStand(t)
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	restored := issue(t, s.ca, id)
	pinnedAgent(t, s.store, id, restored.cert.Certificate[0])
	key1, csr1 := request(t, "cl-1")
	if _, err := s.renewWith(restored.cert, csr1); err != nil {
		t.Fatal(err)
	}
	nextSecond()
	newer := issue(t, s.ca, id)
	for name, key := range map[string]crypto.Signer{
		"the presented key": newer.cert.PrivateKey.(crypto.Signer),
		"the current key":   key1,
		"the previous key":  restored.cert.PrivateKey.(crypto.Signer),
	} {
		csr, err := pki.NewAgentCSR(key, "cl-1")
		if err != nil {
			t.Fatal(err)
		}
		before := row(t, s.store, string(id.Binding))
		if _, err := s.renewWith(newer.cert, csr); refusedWith(err) != string(RefusedRequest) {
			t.Errorf("a restored hub asked for %s: %v, want request", name, err)
		}
		if got := row(t, s.store, string(id.Binding)); got != before {
			t.Errorf("a refused renewal for %s changed the record", name)
		}
	}
	wantKeys(t, "after the refusals", row(t, s.store, string(id.Binding)), store.LinkBindingActive, spkiOfRequest(t, csr1), spki(t, restored.cert.Certificate[0]))
}

// A renewal asked again (case 2) is answered with the certificate recorded
// only when it is this CA's for the binding, of the recorded key and date:
// a record that is not is answered "unavailable", and is left as it is.
func TestARecordedCertificateNotInOrderIsNotTheAnswer(t *testing.T) {
	other, err := pki.CreateCA(filepath.Join(t.TempDir(), "ca.crt"), filepath.Join(t.TempDir(), "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	for name, forge := range map[string]func(s *stand, id pki.AgentIdentity, key1 crypto.Signer, csr1 []byte) []byte{
		"a certificate of another CA for the recorded key": func(s *stand, id pki.AgentIdentity, _ crypto.Signer, csr1 []byte) []byte {
			der, err := other.SignAgent(csr1, id)
			if err != nil {
				t.Fatal(err)
			}
			return der
		},
		"a certificate of this CA for another key": func(s *stand, id pki.AgentIdentity, _ crypto.Signer, _ []byte) []byte {
			return issue(t, s.ca, id).cert.Certificate[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStand(t)
			a := s.pinned("cl-1")
			key1, csr1 := request(t, "cl-1")
			if _, err := s.renewWith(a.cert, csr1); err != nil {
				t.Fatal(err)
			}
			nextSecond()
			forged := forge(s, a.id, key1, csr1)
			s.setRecord(string(a.id.Binding), forged)
			before := row(t, s.store, string(a.id.Binding))
			got, err := s.renewWith(a.cert, csr1)
			if refusedWith(err) != string(RefusedUnavailable) {
				t.Errorf("the renewal asked again over a record not in order: %v, want unavailable", err)
			}
			if bytes.Equal(got, forged) {
				t.Error("the record not in order was the answer")
			}
			if after := row(t, s.store, string(a.id.Binding)); after != before {
				t.Error("the record changed")
			}
		})
	}
}

// A hub whose clock was set back since the certificate it recorded signs
// nothing into the record, and revokes nothing on the store's refusal: a
// rightful renewal is answered "unavailable", with a line of its own, the
// record is as it was and nothing is recorded for the owner. Once the
// clock is right again, the same request is answered.
func TestAHubWhoseClockWentBackSignsNothing(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	// The record as a clock a few seconds ahead left it: its certificate
	// begins later than a certificate signed now would.
	s.rawExec(`UPDATE link_bindings SET cert_not_before = cert_not_before + 3, cert_not_after = cert_not_after + 3 WHERE binding = ?`, string(a.id.Binding))
	before := row(t, s.store, string(a.id.Binding))
	_, csr := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr); refusedWith(err) != string(RefusedUnavailable) {
		t.Fatalf("a renewal while the hub's clock is behind its record: %v, want unavailable", err)
	}
	if after := row(t, s.store, string(a.id.Binding)); after != before {
		t.Error("the record changed")
	}
	if !strings.Contains(s.logs.String(), "the hub's clock is behind") {
		t.Error("the log does not say that the hub's clock is behind")
	}
	s.mu.Lock()
	told := len(s.copied) + len(s.oldKeys)
	s.mu.Unlock()
	if told != 0 {
		t.Errorf("%d records for the owner of a renewal refused for the hub's clock", told)
	}
	// The clock right again: a certificate signed now begins at the
	// recorded one or later (the CA backdates by a minute).
	for time.Now().Add(-time.Minute).Unix() < before.CertNotBefore.Int64 {
		time.Sleep(100 * time.Millisecond)
	}
	der, err := s.renewWith(a.cert, csr)
	if err != nil {
		t.Fatalf("the same request once the clock is right: %v", err)
	}
	if spki(t, der) != spkiOfRequest(t, csr) {
		t.Error("the answer is not for the key asked for")
	}
	wantKeys(t, "after it", row(t, s.store, string(a.id.Binding)), store.LinkBindingActive, spkiOfRequest(t, csr), spki(t, a.cert.Certificate[0]))
}

// movedStore runs move once, at the first Write the server makes after it
// is armed: another renewal that moves the keys on between the check of a
// call and its renewal's write.
type movedStore struct {
	store.Store
	mu   sync.Mutex
	move func()
}

func (m *movedStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	m.mu.Lock()
	move := m.move
	m.move = nil
	m.mu.Unlock()
	if move != nil {
		move()
	}
	return m.Store.Write(ctx, fn)
}

// A renewal under P whose keys another renewal moved on after the check of
// the call is judged by the record its write reads: its key is now neither,
// a renewal under a replaced key, and it revokes. The store's own refusal
// is never what decides it.
func TestARenewalWhoseKeysMovedOnIsJudgedByTheRecordItWrites(t *testing.T) {
	var moved *movedStore
	s := newStandOn(t, nil, func(st store.Store) store.Store { moved = &movedStore{Store: st}; return moved })
	a := s.pinned("cl-1")
	_, csr1 := request(t, "cl-1")
	der1, err := s.renewWith(a.cert, csr1)
	if err != nil {
		t.Fatal(err)
	}
	_, csr2 := request(t, "cl-1")
	der2, err := s.ca.SignAgent(csr2, a.id)
	if err != nil {
		t.Fatal(err)
	}
	moved.mu.Lock()
	moved.move = func() {
		s.write(func(ctx context.Context, q store.Queries) error {
			if ok, err := q.RenewLinkBindingKey(ctx, string(a.id.Binding), spki(t, der1), recorded(t, der2)); err != nil || !ok {
				t.Errorf("the other renewal: %v, %v", ok, err)
			}
			return nil
		})
	}
	moved.mu.Unlock()
	// The answer to the first renewal asked again under P: case 2 at the
	// check, neither at the write.
	if _, err := s.renewWith(a.cert, csr1); refusedWith(err) != string(RefusedRevoked) {
		t.Errorf("a renewal whose keys moved on: %v, want revoked", err)
	}
	wantKeys(t, "after it", row(t, s.store, string(a.id.Binding)), store.LinkBindingRevoked, spkiOfRequest(t, csr2), spkiOfRequest(t, csr1))
	if c, _ := s.copiedOnes(); len(c) != 1 {
		t.Errorf("revocations recorded: %v, want one", c)
	}
}

// A copy of the directory that renews twice before the original renews
// once holds K and P: the original's key is then replaced twice. Its
// ordinary calls are refused; its renewal revokes the binding, with one
// record for the owner, and the copy is refused from then on.
func TestACopyThatRenewsTwiceFirstIsRevokedAtTheOriginalsRenewal(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	key1, csr1 := request(t, "cl-1")
	der1, err := s.renewWith(a.cert, csr1)
	if err != nil {
		t.Fatal(err)
	}
	key2, csr2 := request(t, "cl-1")
	der2, err := s.renewWith(tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}, csr2)
	if err != nil {
		t.Fatal(err)
	}
	copied := tls.Certificate{Certificate: [][]byte{der2}, PrivateKey: key2}
	got, err := s.whoami(s.client(a.cert))
	s.wantRefused("the original's call", got, err, http.StatusUnauthorized, RefusedCertificate)
	_, csr3 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr3); refusedWith(err) != string(RefusedRevoked) {
		t.Fatalf("the original's renewal: %v, want revoked", err)
	}
	wantKeys(t, "after it", row(t, s.store, string(a.id.Binding)), store.LinkBindingRevoked, spkiOfRequest(t, csr2), spkiOfRequest(t, csr1))
	if c, _ := s.copiedOnes(); len(c) != 1 {
		t.Errorf("%d revocations recorded, want one", len(c))
	}
	var n int
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		evs, err := q.ListAuditEvents(context.Background(), store.AuditFromStart(false, 100))
		for _, e := range evs {
			if e.Action == "revokeCopiedAgent" {
				n++
			}
		}
		return err
	}); err != nil || n != 1 {
		t.Errorf("%d audit entries of the revocation, want one: %v", n, err)
	}
	got, err = s.whoami(s.client(copied))
	s.wantRefused("the copy's next call", got, err, http.StatusForbidden, RefusedRevoked)
	_, csr4 := request(t, "cl-1")
	if _, err := s.renewWith(copied, csr4); refusedWith(err) != string(RefusedRevoked) {
		t.Errorf("the copy's next renewal: %v, want revoked", err)
	}
}

// The same after a restore of the hub: the record is of a time after the
// copy's first renewal, and the copy holds a certificate newer than it.
// The original's renewal, under the previous key for a new key, revokes;
// the copy's newer certificate is refused from then on.
func TestACopyThatRenewedIsRevokedAfterARestoreOfTheHub(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	_, csr1 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr1); err != nil {
		t.Fatal(err)
	}
	// What the copy got after the copy of the store was made.
	nextSecond()
	newer := issue(t, s.ca, a.id)
	_, csr3 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr3); refusedWith(err) != string(RefusedRevoked) {
		t.Fatalf("the original's renewal: %v, want revoked", err)
	}
	if b := row(t, s.store, string(a.id.Binding)); b.State != store.LinkBindingRevoked {
		t.Errorf("the binding is %s", b.State)
	}
	got, err := s.whoami(s.client(newer.cert))
	s.wantRefused("the copy's newer certificate", got, err, http.StatusForbidden, RefusedRevoked)
	if c, _ := s.copiedOnes(); len(c) != 1 {
		t.Errorf("%d revocations recorded, want one", len(c))
	}
}

// A holder of one binding's replaced keys fills only that binding's share
// of what the hub remembers: another binding's replaced key is still told
// of.
func TestTheKeysToldOfAreBoundForEachBinding(t *testing.T) {
	s := newStand(t)
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	var olds []agent
	for range maxOldKeysPerBinding + 2 {
		olds = append(olds, issue(t, s.ca, id))
	}
	nextSecond()
	first := issue(t, s.ca, id)
	pinnedAgent(t, s.store, id, first.cert.Certificate[0])
	for _, o := range olds {
		got, err := s.whoami(s.client(o.cert))
		s.wantRefused("a call under an old key", got, err, http.StatusUnauthorized, RefusedCertificate)
	}
	s.mu.Lock()
	n := len(s.oldKeys)
	s.mu.Unlock()
	if n != maxOldKeysPerBinding {
		t.Errorf("%d keys of one binding told of, want the bound of %d", n, maxOldKeysPerBinding)
	}
	other := pki.AgentIdentity{ClusterID: "cl-2", Binding: pki.NewBinding()}
	old2 := issue(t, s.ca, other)
	nextSecond()
	pinnedAgent(t, s.store, other, issue(t, s.ca, other).cert.Certificate[0])
	got, err := s.whoami(s.client(old2.cert))
	s.wantRefused("a call under another binding's old key", got, err, http.StatusUnauthorized, RefusedCertificate)
	s.mu.Lock()
	last := s.oldKeys[len(s.oldKeys)-1]
	n = len(s.oldKeys)
	s.mu.Unlock()
	if n != maxOldKeysPerBinding+1 || !strings.HasPrefix(last, "cl-2 ") {
		t.Errorf("another binding's old key was not told of: %d, %q", n, last)
	}
}

// On both stores: a copy's second renewal and the original's renewal at
// once end in a revocation whichever is decided first, and in one record.
func TestACopyAndItsOriginalRenewingAtOnceOnBothStores(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			st := openStore(t, kind)
			ca, err := pki.NewCA()
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var revoked []string
			srv, err := New(Options{CA: ca, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), IPs: []net.IP{net.ParseIP("127.0.0.1")},
				AgentRevoked: func(ctx context.Context, q store.Queries, clusterID, binding string, now time.Time) (func(), error) {
					mu.Lock()
					defer mu.Unlock()
					revoked = append(revoked, binding)
					return nil, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			for round := range 4 {
				a := issue(t, ca, pki.AgentIdentity{ClusterID: fmt.Sprintf("cl-%d", round), Binding: pki.NewBinding()})
				pinnedAgent(t, st, a.id, a.cert.Certificate[0])
				orig, err := x509.ParseCertificate(a.cert.Certificate[0])
				if err != nil {
					t.Fatal(err)
				}
				_, csr1 := request(t, a.id.ClusterID)
				der1, err := srv.renewPinned(context.Background(), a.id, orig, csr1, "test")
				if err != nil {
					t.Fatal(err)
				}
				copy1, err := x509.ParseCertificate(der1)
				if err != nil {
					t.Fatal(err)
				}
				_, csr2 := request(t, a.id.ClusterID)
				_, csr3 := request(t, a.id.ClusterID)
				words := make([]string, 2)
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i, r := range []struct {
					c   *x509.Certificate
					csr []byte
				}{{copy1, csr2}, {orig, csr3}} {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, err := srv.renewPinned(context.Background(), a.id, r.c, r.csr, "test")
						words[i] = refusedWith(err)
						if err != nil && words[i] == "" {
							words[i] = err.Error()
						}
					}()
				}
				close(start)
				wg.Wait()
				b := row(t, st, string(a.id.Binding))
				if b.State != store.LinkBindingRevoked {
					t.Errorf("round %d: the binding is %s (answers %v)", round, b.State, words)
				}
				if words[1] != string(RefusedRevoked) {
					t.Errorf("round %d: the original was answered %q, want revoked", round, words[1])
				}
				if words[0] != "" && words[0] != string(RefusedRevoked) {
					t.Errorf("round %d: the copy was answered %q, want a certificate or revoked", round, words[0])
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(revoked) != 4 {
				t.Errorf("%d revocations recorded in 4 rounds, want 4", len(revoked))
			}
		})
	}
}

// pinnedClient is the agent's own client for a, on a file store in dir
// holding a's identity when it is new.
func (s *stand) pinnedClient(a agent, dir string) *linkclient.Client {
	s.t.Helper()
	ctx := context.Background()
	fs, err := linkclient.NewFileStore(dir)
	if err != nil {
		s.t.Fatal(err)
	}
	if id, err := fs.Load(ctx); err != nil {
		s.t.Fatal(err)
	} else if id == nil {
		if err := fs.Save(ctx, &linkclient.Identity{Key: a.cert.PrivateKey.(crypto.Signer), Certificate: a.cert.Certificate[0]}); err != nil {
			s.t.Fatal(err)
		}
	}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: a.id.ClusterID, Store: fs, KeyPinned: true})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(c.Close)
	if ok, err := c.Load(ctx); err != nil || !ok {
		s.t.Fatal(err)
	}
	return c
}

// The agent's side, end to end: the original's directory was copied, and
// the copy renewed twice. The original's call is refused; its one renewal
// after the refusal revokes the binding; the copy is refused from then on.
func TestAnOriginalRefusedRenewsOnceAndRevokesTheCopy(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	ctx := context.Background()
	orig := s.pinnedClient(a, filepath.Join(t.TempDir(), "orig"))
	cp := s.pinnedClient(a, filepath.Join(t.TempDir(), "copy"))
	for range 2 {
		if err := cp.RenewRefused(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := orig.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrCertificate) {
		t.Fatalf("the original's call: %v, want ErrCertificate", err)
	}
	if err := orig.RenewRefused(ctx); !errors.Is(err, linkclient.ErrRevoked) {
		t.Fatalf("the original's renewal after the refusal: %v, want ErrRevoked", err)
	}
	if b := row(t, s.store, string(a.id.Binding)); b.State != store.LinkBindingRevoked {
		t.Errorf("the binding is %s", b.State)
	}
	if _, err := cp.Hello(ctx, linkclient.Hello{Stream: "s2", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrRevoked) {
		t.Errorf("the copy's call: %v, want ErrRevoked", err)
	}
	if c, _ := s.copiedOnes(); len(c) != 1 {
		t.Errorf("%d revocations recorded, want one", len(c))
	}
}

// Two processes of one agent on one directory: the first renewed twice, and
// the second, refused under the key it still held, takes the identity in the
// directory and sends nothing: the rightful agent never revokes itself.
func TestASecondProcessRefusedTakesTheIdentityAndRevokesNothing(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	first := s.pinnedClient(a, dir)
	second := s.pinnedClient(a, dir)
	for range 2 {
		if err := first.RenewRefused(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := second.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrCertificate) {
		t.Fatalf("the second process's call: %v, want ErrCertificate", err)
	}
	if err := second.RenewRefused(ctx); err != nil {
		t.Fatalf("the second process's renewal after the refusal: %v", err)
	}
	if b := row(t, s.store, string(a.id.Binding)); b.State != store.LinkBindingActive {
		t.Errorf("the binding is %s", b.State)
	}
	if _, err := second.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); errors.Is(err, linkclient.ErrCertificate) || errors.Is(err, linkclient.ErrRevoked) {
		t.Errorf("the second process's call after it took the identity: %v", err)
	}
	if c, _ := s.copiedOnes(); len(c) != 0 {
		t.Errorf("revocations recorded: %v", c)
	}
}

// A renewal under a replaced key is recorded once, as the revocation it
// makes, and not besides as a refused call.
func TestARenewalUnderAReplacedKeyIsRecordedAsItsRevocationOnly(t *testing.T) {
	s := newStand(t)
	a := s.pinned("cl-1")
	key1, csr1 := request(t, "cl-1")
	der1, err := s.renewWith(a.cert, csr1)
	if err != nil {
		t.Fatal(err)
	}
	_, csr2 := request(t, "cl-1")
	if _, err := s.renewWith(tls.Certificate{Certificate: [][]byte{der1}, PrivateKey: key1}, csr2); err != nil {
		t.Fatal(err)
	}
	_, csr3 := request(t, "cl-1")
	if _, err := s.renewWith(a.cert, csr3); refusedWith(err) != string(RefusedRevoked) {
		t.Fatalf("the renewal under the replaced key: %v, want revoked", err)
	}
	s.mu.Lock()
	told, copied := len(s.oldKeys), len(s.copied)
	s.mu.Unlock()
	if told != 0 || copied != 1 {
		t.Errorf("recorded as %d refused calls and %d revocations, want 0 and 1", told, copied)
	}
}
