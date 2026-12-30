package storetest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// The keys of the tests below, by the fingerprint the store keeps of each:
// the SHA-256, in lower-case hexadecimal, of the key's SubjectPublicKeyInfo
// as a certificate of it carries it.
var (
	testKeys                     = map[string]*ecdsa.PrivateKey{}
	testCertificates             = map[string]string{}
	testCertificatesMu           sync.Mutex
	keyA, keyB, keyC, keyD, keyE = newKey(), newKey(), newKey(), newKey(), newKey()
)

const (
	machine1 = "mc-0000000000000001"
	machine2 = "mc-0000000000000002"
)

// newKey makes a P-256 key and returns its fingerprint, read from a
// certificate of it.
func newKey() string {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	cert, err := x509.ParseCertificate(certificateOf(k, 1))
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	fp := hex.EncodeToString(sum[:])
	testKeys[fp] = k
	return fp
}

// certificateOf is a self-signed certificate of k from notBefore, for
// seven days.
func certificateOf(k *ecdsa.PrivateKey, notBefore int64) []byte {
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(notBefore), Subject: pkix.Name{CommonName: "agent"},
		NotBefore: time.Unix(notBefore, 0), NotAfter: time.Unix(notBefore+7*24*3600, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k)
	if err != nil {
		panic(err)
	}
	return der
}

// largeCertificate is a certificate of the key with fingerprint key, from
// notBefore, for seven days, whose PEM is longer than the store keeps: in
// every other way it is as the store is given it.
func largeCertificate(key string, notBefore int64) store.IssuedCertificate {
	names := make([]string, 1200)
	for i := range names {
		names[i] = fmt.Sprintf("n%04d.agent.invalid", i)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(notBefore), Subject: pkix.Name{CommonName: "agent"},
		NotBefore: time.Unix(notBefore, 0), NotAfter: time.Unix(notBefore+7*24*3600, 0), DNSNames: names}
	k := testKeys[key]
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k)
	if err != nil {
		panic(err)
	}
	return store.IssuedCertificate{KeyFingerprint: key, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		NotBefore: notBefore, NotAfter: notBefore + 7*24*3600}
}

// issued is a certificate of the key with fingerprint key, from notBefore,
// for seven days, as the store is given it.
// The same key and time give the same certificate: an ECDSA signature is
// made anew each time, so each is made once.
func issued(key string, notBefore int64) store.IssuedCertificate {
	id := fmt.Sprintf("%s %d", key, notBefore)
	testCertificatesMu.Lock()
	defer testCertificatesMu.Unlock()
	text, ok := testCertificates[id]
	if !ok {
		text = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateOf(testKeys[key], notBefore)}))
		testCertificates[id] = text
	}
	return store.IssuedCertificate{KeyFingerprint: key, PEM: text, NotBefore: notBefore, NotAfter: notBefore + 7*24*3600}
}

// withCert is b with c as its current key and last certificate.
func withCert(b store.LinkBinding, c store.IssuedCertificate) store.LinkBinding {
	b.KeyFingerprint, b.LastCert, b.CertNotBefore, b.CertNotAfter = ns(c.KeyFingerprint), ns(c.PEM), ni(c.NotBefore), ni(c.NotAfter)
	return b
}

// agents holds the bindings of a cluster whose agents Talos runs: one for
// each agent, none of which revokes another, and the rule of one binding
// for today's form unchanged beside them.
func agents(t *testing.T, d Dialect) {
	ctx := context.Background()
	s := d.Open(t)
	const (
		a1, a2, a3 = "0000000000000000000000000000a0a1", "0000000000000000000000000000a0a2", "0000000000000000000000000000a0a3"
		dep        = "0000000000000000000000000000d0d1"
		dep2       = "0000000000000000000000000000d0d2"
		depWaiting = "0000000000000000000000000000d0d3"
	)
	bindings := func(clusterID string) []store.LinkBinding {
		t.Helper()
		var out []store.LinkBinding
		read(t, s, func(q store.Queries) error {
			var err error
			out, err = q.ListLinkBindings(ctx, clusterID)
			return err
		})
		return out
	}
	session := func(clusterID string) store.LinkSession {
		t.Helper()
		var out store.LinkSession
		read(t, s, func(q store.Queries) error {
			var err error
			out, err = q.GetLinkSession(ctx, clusterID)
			return err
		})
		return out
	}
	write(t, s, func(q store.Queries) error {
		for _, c := range []store.Cluster{cluster("cl-t", "talos"), cluster("cl-d", "deployment"), cluster("cl-x", "other"), cluster("cl-w", "waiting")} {
			if err := q.InsertCluster(ctx, c); err != nil {
				return err
			}
		}
		for _, b := range []store.NewAgentBinding{
			{Binding: a1, ClusterID: "cl-t", CreatedAt: 10, BoundBy: store.LinkBoundByAttach, MachineID: ns(machine1)},
			{Binding: a2, ClusterID: "cl-t", CreatedAt: 11, BoundBy: store.LinkBoundByAttach, MachineID: ns(machine2)},
			{Binding: a3, ClusterID: "cl-t", CreatedAt: 12, BoundBy: store.LinkBoundBySibling},
		} {
			if err := q.InsertAgentBinding(ctx, b); err != nil {
				return err
			}
		}
		if err := q.InsertLinkBinding(ctx, dep, "cl-d", 20); err != nil {
			return err
		}
		if err := q.InsertLinkBinding(ctx, depWaiting, "cl-w", 21); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, dep)
		return err
	})

	// Three agents of one cluster, each with a binding of its own, all live.
	want := []store.LinkBinding{
		{Binding: a1, ClusterID: "cl-t", State: store.LinkBindingPending, CreatedAt: 10, Form: store.LinkFormTalosContainer,
			BoundBy: store.LinkBoundByAttach, MachineID: ns(machine1)},
		{Binding: a2, ClusterID: "cl-t", State: store.LinkBindingPending, CreatedAt: 11, Form: store.LinkFormTalosContainer,
			BoundBy: store.LinkBoundByAttach, MachineID: ns(machine2)},
		{Binding: a3, ClusterID: "cl-t", State: store.LinkBindingPending, CreatedAt: 12, Form: store.LinkFormTalosContainer,
			BoundBy: store.LinkBoundBySibling},
	}
	same(t, "the bindings of three agents", bindings("cl-t"), want)

	// A binding of this form is made active only with its key: the plain
	// activation of today's form is refused, and the binding stays pending.
	if err := s.Write(ctx, func(q store.Queries) error { _, err := q.ActivateLinkBinding(ctx, a1); return err }); err == nil {
		t.Error("a binding of the form talosContainer was made active without a key")
	}
	same(t, "the bindings after an activation without a key", bindings("cl-t"), want)
	// Only a certificate as given is kept: one CERTIFICATE block alone, of
	// the key and times it is given with. The binding stays pending.
	good := issued(keyA, 100)
	keyPEM := "-----BEGIN PRIVATE KEY-----\nMIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQg\n-----END PRIVATE KEY-----\n"
	block, _ := pem.Decode([]byte(good.PEM))
	large := largeCertificate(keyA, 100)
	if len(large.PEM) <= store.MaxCertificate {
		t.Fatalf("the large certificate is %d bytes, not over %d", len(large.PEM), store.MaxCertificate)
	}
	for what, c := range map[string]store.IssuedCertificate{
		"base64 of a key header and private key text after a certificate header": {KeyFingerprint: keyA,
			PEM:       "-----BEGIN CERTIFICATE-----\nLS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0t\n-----BEGIN EC PRIVATE  KEY-----\n-----BEGIN PRIVATE\tKEY-----\nprivate key",
			NotBefore: 100, NotAfter: good.NotAfter},
		"a certificate and a private key after it": {KeyFingerprint: keyA, PEM: good.PEM + keyPEM, NotBefore: 100, NotAfter: good.NotAfter},
		"a private key before a certificate":       {KeyFingerprint: keyA, PEM: keyPEM + good.PEM, NotBefore: 100, NotAfter: good.NotAfter},
		"text before a certificate":                {KeyFingerprint: keyA, PEM: "x\n" + good.PEM, NotBefore: 100, NotAfter: good.NotAfter},
		"two certificates":                         {KeyFingerprint: keyA, PEM: good.PEM + good.PEM, NotBefore: 100, NotAfter: good.NotAfter},
		"a certificate with headers": {KeyFingerprint: keyA, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE",
			Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: block.Bytes})), NotBefore: 100, NotAfter: good.NotAfter},
		"a certificate in a block of another type": {KeyFingerprint: keyA, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY",
			Bytes: block.Bytes})), NotBefore: 100, NotAfter: good.NotAfter},
		"a block that is not a certificate": {KeyFingerprint: keyA, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE",
			Bytes: []byte("not a certificate")})), NotBefore: 100, NotAfter: good.NotAfter},
		"another key's fingerprint":         {KeyFingerprint: keyB, PEM: good.PEM, NotBefore: 100, NotAfter: good.NotAfter},
		"another NotBefore":                 {KeyFingerprint: keyA, PEM: good.PEM, NotBefore: 101, NotAfter: good.NotAfter},
		"another NotAfter":                  {KeyFingerprint: keyA, PEM: good.PEM, NotBefore: 100, NotAfter: good.NotAfter + 1},
		"a text over the size bound":        {KeyFingerprint: keyA, PEM: good.PEM + strings.Repeat(" ", store.MaxCertificate), NotBefore: 100, NotAfter: good.NotAfter},
		"a certificate over the size bound": large,
	} {
		err := s.Write(ctx, func(q store.Queries) error { _, err := q.ActivateLinkBindingWithKey(ctx, a1, c); return err })
		if !errors.Is(err, store.ErrCertificate) {
			t.Errorf("%s: %v, want ErrCertificate", what, err)
		}
	}
	same(t, "the bindings after refused certificates", bindings("cl-t"), want)
	write(t, s, func(q store.Queries) error {
		for i, b := range []string{a1, a2, a3} {
			ok, err := q.ActivateLinkBindingWithKey(ctx, b, issued([]string{keyA, keyB, keyC}[i], int64(100+i)))
			if err != nil || !ok {
				t.Errorf("activate %s with its key: %v, %v", b, ok, err)
			}
		}
		if ok, err := q.ActivateLinkBindingWithKey(ctx, a1, issued(keyB, 200)); err != nil || ok {
			t.Errorf("activating an active binding again: %v, %v", ok, err)
		}
		return nil
	})
	for i := range want {
		want[i].State = store.LinkBindingActive
		want[i] = withCert(want[i], issued([]string{keyA, keyB, keyC}[i], int64(100+i)))
		// The first key is the key of the first certificate.
		want[i].FirstKeyFingerprint = ns([]string{keyA, keyB, keyC}[i])
	}
	same(t, "the bindings made active with their keys", bindings("cl-t"), want)

	// Today's form records no key: a pending binding of it is not made active
	// with one, and stays pending. No pending binding holds a key.
	waiting := store.LinkBinding{Binding: depWaiting, ClusterID: "cl-w", State: store.LinkBindingPending, CreatedAt: 21,
		Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach}
	if err := s.Write(ctx, func(q store.Queries) error {
		_, err := q.ActivateLinkBindingWithKey(ctx, depWaiting, issued(keyA, 100))
		return err
	}); err == nil {
		t.Error("a binding of today's form was made active with a key")
	}
	same(t, "today's pending binding after an activation with a key", bindings("cl-w"), []store.LinkBinding{waiting})
	for _, statement := range []string{
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form, key_fingerprint, last_cert, cert_not_before, cert_not_after)
		 VALUES ('0000000000000000000000000000d0d4', 'cl-x', 'pending', 1, 'talosContainer', '` + keyA + `', '-----BEGIN CERTIFICATE-----', 1, 2)`,
		`UPDATE link_bindings SET key_fingerprint = '` + keyA + `', last_cert = '-----BEGIN CERTIFICATE-----', cert_not_before = 1, cert_not_after = 2
		 WHERE binding = '` + dep + `'`,
	} {
		if err := d.Exec(ctx, s, statement); err == nil {
			t.Errorf("the database accepted: %s", statement)
		}
	}
	same(t, "today's bindings after refused keys", append(bindings("cl-d"), bindings("cl-x")...), []store.LinkBinding{
		{Binding: dep, ClusterID: "cl-d", State: store.LinkBindingActive, CreatedAt: 20, Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach}})

	// The live bindings of a cluster are of one form: neither form is let in
	// beside the other, through the interface or around it.
	for what, fn := range map[string]func(q store.Queries) error{
		"a binding of today's form beside agents of the new one": func(q store.Queries) error {
			return q.InsertLinkBinding(ctx, dep2, "cl-t", 30)
		},
		"an agent of the new form beside a binding of today's": func(q store.Queries) error {
			return q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: dep2, ClusterID: "cl-d", CreatedAt: 30, BoundBy: store.LinkBoundByOwner})
		},
		"a second binding of today's form": func(q store.Queries) error { return q.InsertLinkBinding(ctx, dep2, "cl-d", 30) },
	} {
		if err := s.Write(ctx, fn); err == nil {
			t.Errorf("%s was recorded", what)
		}
	}
	if err := s.Write(ctx, func(q store.Queries) error { return q.InsertLinkBinding(ctx, dep2, "cl-d", 30) }); !errors.Is(err, store.ErrConflict) {
		t.Errorf("a second binding of today's form: %v, want ErrConflict", err)
	}
	same(t, "the agents after the refusals", bindings("cl-t"), want)
	if got := bindings("cl-d"); len(got) != 1 || got[0].Binding != dep || got[0].State != store.LinkBindingActive {
		t.Errorf("today's binding after the refusals: %+v", got)
	}
	for _, statement := range []string{
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form) VALUES ('` + dep2 + `', 'cl-t', 'pending', 30, 'deployment')`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form) VALUES ('` + dep2 + `', 'cl-d', 'pending', 30, 'talosContainer')`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form) VALUES ('` + dep2 + `', 'cl-x', 'pending', 30, 'kubernetes')`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form, bound_by) VALUES ('` + dep2 + `', 'cl-x', 'pending', 30, 'talosContainer', 'hub')`,
		// Today's form is always made by an attach.
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, bound_by) VALUES ('` + dep2 + `', 'cl-x', 'pending', 30, 'sibling')`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, bound_by) VALUES ('` + dep2 + `', 'cl-x', 'pending', 30, 'owner')`,
		// Today's form names no machine: its agent moves between nodes.
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at, machine_id) VALUES ('` + dep2 + `', 'cl-x', 'pending', 30, '` + machine1 + `')`,
	} {
		if err := d.Exec(ctx, s, statement); err == nil {
			t.Errorf("the database accepted: %s", statement)
		}
	}
	if got := bindings("cl-x"); len(got) != 0 {
		t.Errorf("bindings of a cluster after refused inserts: %+v", got)
	}

	// What a binding is never changed to, around the interface.
	for _, statement := range []string{
		`UPDATE link_bindings SET form = 'deployment' WHERE binding = '` + a1 + `'`,
		// a3 names no machine yet, and depWaiting is pending: only the rule
		// that a form never changes stands in the way.
		`UPDATE link_bindings SET form = 'deployment' WHERE binding = '` + a3 + `'`,
		`UPDATE link_bindings SET form = 'talosContainer' WHERE binding = '` + depWaiting + `'`,
		`UPDATE link_bindings SET key_fingerprint = NULL, prev_key_fingerprint = NULL, last_cert = NULL, cert_not_before = NULL,
		 cert_not_after = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET bound_by = 'owner' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET key_fingerprint = NULL, cert_not_after = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET key_fingerprint = '` + strings.ToUpper(keyB) + `' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET key_fingerprint = '` + keyB[:63] + `' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET cert_not_after = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET cert_not_before = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET cert_not_after = cert_not_before WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET last_cert = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET last_cert = 'MIIB' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET last_cert = '-----BEGIN CERTIFICATE-----
-----BEGIN PRIVATE KEY-----' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET prev_key_fingerprint = key_fingerprint WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET prev_key_fingerprint = '` + keyB + `' WHERE binding = '` + dep + `'`,
		`UPDATE link_bindings SET machine_id = 'mc-000000000000000G' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET machine_id = 'mc-00000000000000011' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET machine_id = 'aa-0000000000000001' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET machine_id = '` + machine1 + `' WHERE binding = '` + dep + `'`,
		`UPDATE link_bindings SET key_fingerprint = NULL WHERE binding = '` + a1 + `'`,
		// The first key: never another, never none, only beside a current
		// key, and the current key itself while there is no previous one.
		`UPDATE link_bindings SET first_key_fingerprint = '` + keyB + `' WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET first_key_fingerprint = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET first_key_fingerprint = '` + keyB + `' WHERE binding = '` + dep + `'`,
		`UPDATE link_bindings SET first_key_fingerprint = '` + strings.ToUpper(keyA) + `' WHERE binding = '` + a1 + `'`,
		// a3 has no previous key yet: only the rule that a key is never
		// taken away stands in the way of a revoke that wipes it.
		`UPDATE link_bindings SET state = 'revoked', revoked_at = 40, key_fingerprint = NULL, last_cert = NULL,
		 cert_not_before = NULL, cert_not_after = NULL WHERE binding = '` + a3 + `'`,
	} {
		if err := d.Exec(ctx, s, statement); err == nil {
			t.Errorf("the database accepted: %s", statement)
		}
	}
	same(t, "the agents after refused updates", bindings("cl-t"), want)
	same(t, "today's pending binding after refused updates", bindings("cl-w"), []store.LinkBinding{waiting})

	// A renewal (the store's part of it): only one presented under the
	// current key is recorded, and the current key becomes the previous. One
	// presented again under what is now the previous key (its answer was
	// lost) changes nothing: the hub answers it with the certificate kept.
	renew := func(binding, presented string, c store.IssuedCertificate) (bool, error) {
		var ok bool
		err := s.Write(ctx, func(q store.Queries) error {
			var err error
			ok, err = q.RenewLinkBindingKey(ctx, binding, presented, c)
			return err
		})
		return ok, err
	}
	bad := issued(keyD, 200)
	bad.KeyFingerprint = keyE
	if ok, err := renew(a1, keyA, bad); !errors.Is(err, store.ErrCertificate) || ok {
		t.Errorf("a renewal with a certificate of another key than it says: %v, %v", ok, err)
	}
	if ok, err := renew(a1, keyB, issued(keyD, 200)); err != nil || ok {
		t.Errorf("a renewal under a key that is not the current one: %v, %v", ok, err)
	}
	same(t, "after a renewal under another key", bindings("cl-t")[0], want[0])
	if ok, err := renew(a1, keyA, issued(keyD, 200)); err != nil || !ok {
		t.Errorf("a renewal under the current key: %v, %v", ok, err)
	}
	want[0] = withCert(want[0], issued(keyD, 200))
	want[0].PrevKeyFingerprint = ns(keyA)
	same(t, "after a renewal", bindings("cl-t")[0], want[0])
	if ok, err := renew(a1, keyA, issued(keyD, 201)); err != nil || ok {
		t.Errorf("the same renewal again under the previous key: %v, %v", ok, err)
	}
	if ok, err := renew(a1, keyD, issued(keyD, 202)); err == nil || ok {
		t.Errorf("a renewal that keeps the current key: %v, %v", ok, err)
	}
	same(t, "after the renewal sent again, and one for the same key", bindings("cl-t")[0], want[0])
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET prev_key_fingerprint = NULL WHERE binding = '`+a1+`'`); err == nil {
		t.Error("the database took the previous key away")
	}
	// With a previous key there, only the rule that the first key never
	// changes stands in the way.
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET first_key_fingerprint = '`+keyB+`' WHERE binding = '`+a1+`'`); err == nil {
		t.Error("the database changed the first key of a renewed binding")
	}
	if ok, err := renew(a1, keyD, issued(keyE, 300)); err != nil || !ok {
		t.Errorf("the next renewal: %v, %v", ok, err)
	}
	want[0] = withCert(want[0], issued(keyE, 300))
	want[0].PrevKeyFingerprint = ns(keyD)
	same(t, "after the next renewal", bindings("cl-t")[0], want[0])
	// A renewal never goes back: not to a NotBefore before the one recorded,
	// through the store or around it, and not to the previous key. One in the
	// same second is let in.
	if ok, err := renew(a1, keyE, issued(keyC, 299)); err != nil || ok {
		t.Errorf("a renewal whose certificate is older than the one recorded: %v, %v", ok, err)
	}
	if ok, err := renew(a1, keyE, issued(keyD, 301)); err != nil || ok {
		t.Errorf("a renewal back to the previous key: %v, %v", ok, err)
	}
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET cert_not_before = 299 WHERE binding = '`+a1+`'`); err == nil {
		t.Error("the database took the certificate's NotBefore back")
	}
	same(t, "after renewals that go back", bindings("cl-t")[0], want[0])
	if ok, err := renew(a1, keyE, issued(keyC, 300)); err != nil || !ok {
		t.Errorf("a renewal in the same second: %v, %v", ok, err)
	}
	want[0] = withCert(want[0], issued(keyC, 300))
	want[0].PrevKeyFingerprint = ns(keyE)
	same(t, "after a renewal in the same second", bindings("cl-t")[0], want[0])

	// A renewal from an agent whose key the record does not hold, newer
	// than the record (a hub restored from an older copy): the presented key
	// becomes the previous one and the certificate's the current, only while
	// the current key is the one the caller read.
	restore := func(binding, current, restored string, c store.IssuedCertificate) (bool, error) {
		var ok bool
		err := s.Write(ctx, func(q store.Queries) error {
			var err error
			ok, err = q.RestoreLinkBindingKey(ctx, binding, current, restored, c)
			return err
		})
		return ok, err
	}
	if ok, err := restore(a1, keyA, keyB, issued(keyD, 400)); err != nil || ok {
		t.Errorf("a restore while the current key is another than the one read: %v, %v", ok, err)
	}
	same(t, "after a restore read on another current key", bindings("cl-t")[0], want[0])
	if ok, err := restore(a1, keyC, keyD, issued(keyD, 400)); err == nil || ok {
		t.Errorf("a restore whose new key is the presented one: %v, %v", ok, err)
	}
	same(t, "after a restore for the presented key", bindings("cl-t")[0], want[0])
	if ok, err := restore(a1, keyC, keyB, issued(keyD, 299)); err != nil || ok {
		t.Errorf("a restore whose certificate is older than the one recorded: %v, %v", ok, err)
	}
	bad = issued(keyD, 400)
	bad.NotBefore = 401
	if ok, err := restore(a1, keyC, keyB, bad); !errors.Is(err, store.ErrCertificate) || ok {
		t.Errorf("a restore with a certificate of other times than it says: %v, %v", ok, err)
	}
	same(t, "after refused restores", bindings("cl-t")[0], want[0])
	if ok, err := restore(a1, keyC, keyB, issued(keyD, 400)); err != nil || !ok {
		t.Errorf("a restore: %v, %v", ok, err)
	}
	want[0] = withCert(want[0], issued(keyD, 400))
	want[0].PrevKeyFingerprint = ns(keyB)
	same(t, "after a restore", bindings("cl-t")[0], want[0])

	// The machine of an agent is recorded where it was not known; never in
	// today's form.
	write(t, s, func(q store.Queries) error {
		if ok, err := q.SetLinkBindingMachine(ctx, a3, "mc-00000000000000a3"); err != nil || !ok {
			t.Errorf("set the machine of a3: %v, %v", ok, err)
		}
		// A machine recorded is not moved.
		if ok, err := q.SetLinkBindingMachine(ctx, a1, machine2); err != nil || ok {
			t.Errorf("moving a1 to another machine: %v, %v", ok, err)
		}
		return nil
	})
	want[2].MachineID = ns("mc-00000000000000a3")
	if err := s.Write(ctx, func(q store.Queries) error { _, err := q.SetLinkBindingMachine(ctx, dep, machine1); return err }); err == nil {
		t.Error("a machine was recorded for today's form")
	}
	for _, statement := range []string{
		`UPDATE link_bindings SET machine_id = NULL WHERE binding = '` + a1 + `'`,
		`UPDATE link_bindings SET machine_id = '` + machine2 + `' WHERE binding = '` + a1 + `'`,
	} {
		if err := d.Exec(ctx, s, statement); err == nil {
			t.Errorf("the database accepted: %s", statement)
		}
	}
	same(t, "the agents with a machine set", bindings("cl-t"), want)

	// Revoking one agent: a2 does not hold the session, so the session of a1
	// and its epoch go on, and a3 is untouched. Revoking the holder ends the
	// epoch.
	write(t, s, func(q store.Queries) error {
		_, err := q.OpenLinkSession(ctx, "cl-t", a1, "s-1")
		return err
	})
	before := session("cl-t")
	write(t, s, func(q store.Queries) error {
		if ok, err := q.RevokeLinkBinding(ctx, "cl-x", a2, 40); err != nil || ok {
			t.Errorf("revoking an agent under another cluster: %v, %v", ok, err)
		}
		return nil
	})
	same(t, "the agents after a revocation under another cluster", bindings("cl-t"), want)
	write(t, s, func(q store.Queries) error {
		if ok, err := q.RevokeLinkBinding(ctx, "cl-t", a2, 41); err != nil || !ok {
			t.Errorf("revoke a2: %v, %v", ok, err)
		}
		if ok, err := q.RevokeLinkBinding(ctx, "cl-t", a2, 42); err != nil || ok {
			t.Errorf("revoke a2 again: %v, %v", ok, err)
		}
		return nil
	})
	want[1].State, want[1].RevokedAt = store.LinkBindingRevoked, ni(41)
	same(t, "the agents after one was revoked", bindings("cl-t"), want)
	same(t, "the session after a standby was revoked", session("cl-t"), before)
	// A standby revoked with raw SQL, around the interface, ends no epoch
	// either.
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET state = 'revoked', revoked_at = 43 WHERE binding = '`+a3+`'`); err != nil {
		t.Fatal(err)
	}
	want[2].State, want[2].RevokedAt = store.LinkBindingRevoked, ni(43)
	same(t, "the session after a raw revocation of a standby", session("cl-t"), before)
	write(t, s, func(q store.Queries) error {
		if ok, err := q.RevokeLinkBinding(ctx, "cl-t", a1, 44); err != nil || !ok {
			t.Errorf("revoke a1: %v, %v", ok, err)
		}
		return nil
	})
	want[0].State, want[0].RevokedAt = store.LinkBindingRevoked, ni(44)
	same(t, "the agents all revoked", bindings("cl-t"), want)
	same(t, "the session after its holder was revoked", session("cl-t"), store.LinkSession{ClusterID: "cl-t", Epoch: before.Epoch + 1})
	if ok, err := renew(a1, keyD, issued(keyA, 500)); err != nil || ok {
		t.Errorf("a renewal of a revoked agent: %v, %v", ok, err)
	}
	if ok, err := restore(a1, keyD, keyE, issued(keyA, 500)); err != nil || ok {
		t.Errorf("a restore of a revoked agent: %v, %v", ok, err)
	}
	same(t, "a revoked agent after a renewal", bindings("cl-t")[0], want[0])

	// Today's form: revoking its one binding ends the epoch, held or not.
	write(t, s, func(q store.Queries) error {
		if ok, err := q.RevokeLinkBinding(ctx, "cl-d", dep, 50); err != nil || !ok {
			t.Errorf("revoke today's binding: %v, %v", ok, err)
		}
		return nil
	})
	same(t, "the session after today's binding was revoked", session("cl-d"), store.LinkSession{ClusterID: "cl-d", Epoch: 1})

	// The database's own bound on a certificate's text, around the store's
	// check: 16384 bytes are kept, one more is not.
	const a6 = "0000000000000000000000000000a0a6"
	write(t, s, func(q store.Queries) error {
		if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: a6, ClusterID: "cl-x", CreatedAt: 57, BoundBy: store.LinkBoundByOwner}); err != nil {
			return err
		}
		_, err := q.ActivateLinkBindingWithKey(ctx, a6, issued(keyB, 57))
		return err
	})
	// A renewal in the second of the activation is let in; one a second
	// older (the hub's clock stepped back) is refused and changes nothing.
	row := func() string {
		got, err := d.One(ctx, s, `SELECT key_fingerprint || ' ' || COALESCE(prev_key_fingerprint, '-') || ' ' || CAST(cert_not_before AS TEXT) || ' ' || CAST(cert_not_after AS TEXT) FROM link_bindings WHERE binding = '`+a6+`'`)
		if err != nil {
			t.Fatalf("read a6: %v", err)
		}
		return got
	}
	activated := keyB + " - 57 " + fmt.Sprint(57+7*24*3600)
	if got := row(); got != activated {
		t.Errorf("a6 after its activation: %s, want %s", got, activated)
	}
	if ok, err := renew(a6, keyB, issued(keyC, 56)); err != nil || ok {
		t.Errorf("a renewal a second older than the activation: %v, %v", ok, err)
	}
	if got := row(); got != activated {
		t.Errorf("a6 after a renewal a second older was refused: %s, want %s", got, activated)
	}
	if ok, err := renew(a6, keyB, issued(keyC, 57)); err != nil || !ok {
		t.Errorf("a renewal in the second of the activation: %v, %v", ok, err)
	}
	if got, want := row(), keyC+" "+keyB+" 57 "+fmt.Sprint(57+7*24*3600); got != want {
		t.Errorf("a6 after a renewal in the second of the activation: %s, want %s", got, want)
	}
	header := "-----BEGIN CERTIFICATE-----"
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET last_cert = '`+header+strings.Repeat("A", 16385-len(header))+`' WHERE binding = '`+a6+`'`); err == nil {
		t.Error("the database kept a certificate's text of 16385 bytes")
	}
	if got, err := d.One(ctx, s, `SELECT last_cert FROM link_bindings WHERE binding = '`+a6+`'`); err != nil || got != issued(keyC, 57).PEM {
		t.Errorf("the certificate after a refused one: %v", err)
	}
	if err := d.Exec(ctx, s, `UPDATE link_bindings SET last_cert = '`+header+strings.Repeat("A", 16384-len(header))+`' WHERE binding = '`+a6+`'`); err != nil {
		t.Errorf("the database refused a certificate's text of 16384 bytes: %v", err)
	}
	write(t, s, func(q store.Queries) error { _, err := q.RevokeLinkBinding(ctx, "cl-x", a6, 58); return err })

	// A revoked agent gets no machine: false, not an error, and nothing
	// changed.
	const a5 = "0000000000000000000000000000a0a5"
	write(t, s, func(q store.Queries) error {
		if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: a5, ClusterID: "cl-x", CreatedAt: 55, BoundBy: store.LinkBoundByOwner}); err != nil {
			return err
		}
		_, err := q.RevokeLinkBinding(ctx, "cl-x", a5, 56)
		return err
	})
	write(t, s, func(q store.Queries) error {
		if ok, err := q.SetLinkBindingMachine(ctx, a5, machine1); err != nil || ok {
			t.Errorf("a machine for a revoked agent: %v, %v", ok, err)
		}
		return nil
	})
	same(t, "a revoked agent after a machine was set", bindings("cl-x")[0], store.LinkBinding{Binding: a5, ClusterID: "cl-x",
		State: store.LinkBindingRevoked, CreatedAt: 55, RevokedAt: ni(56), Form: store.LinkFormTalosContainer, BoundBy: store.LinkBoundByOwner})

	// Once the agents of the new form are all revoked, the cluster may be
	// attached in today's form again, and the other way round.
	write(t, s, func(q store.Queries) error {
		if err := q.InsertLinkBinding(ctx, dep2, "cl-t", 60); err != nil {
			return err
		}
		return q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: "0000000000000000000000000000a0a4", ClusterID: "cl-d", CreatedAt: 60,
			BoundBy: store.LinkBoundByOwner})
	})
}

// agentStatus holds the agents' status, a cache: written only for an active
// binding and never back in time, and gone with its binding.
func agentStatus(t *testing.T, d Dialect) {
	ctx := context.Background()
	s := d.Open(t)
	const active, pending, revoked = "0000000000000000000000000000c0c1", "0000000000000000000000000000c0c2", "0000000000000000000000000000c0c3"
	const other = "0000000000000000000000000000c0c4"
	write(t, s, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
			return err
		}
		for _, b := range []string{active, pending, revoked} {
			if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: b, ClusterID: "cl-1", CreatedAt: 1, BoundBy: store.LinkBoundByAttach}); err != nil {
				return err
			}
		}
		for _, b := range []string{active, revoked} {
			if _, err := q.ActivateLinkBindingWithKey(ctx, b, issued(keyA, 9)); err != nil {
				return err
			}
		}
		if _, err := q.RevokeLinkBinding(ctx, "cl-1", revoked, 2); err != nil {
			return err
		}
		// Another cluster with an agent heard: never in cl-1's list.
		if err := q.InsertCluster(ctx, cluster("cl-2", "two")); err != nil {
			return err
		}
		if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: other, ClusterID: "cl-2", CreatedAt: 1, BoundBy: store.LinkBoundByAttach}); err != nil {
			return err
		}
		if _, err := q.ActivateLinkBindingWithKey(ctx, other, issued(keyB, 9)); err != nil {
			return err
		}
		ok, err := q.PutLinkAgentStatus(ctx, store.LinkAgentStatus{Binding: other, HeardAt: 50, Mode: "manage", AgentVersion: "v0.3.0", AgentImage: "i", Ready: false})
		if err != nil || !ok {
			t.Errorf("the status of another cluster's agent: %v, %v", ok, err)
		}
		return err
	})
	// The table is a cache, and the bindings are what the hub owns.
	classes, err := s.TableClasses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{{"link_agent_status", store.ClassCache}, {"link_bindings", store.ClassOwned}} {
		if !slices.ContainsFunc(classes, func(c store.TableClass) bool { return c.Name == want[0] && c.Class == want[1] }) {
			t.Errorf("table %s is not of class %s", want[0], want[1])
		}
	}
	list := func() []store.LinkAgentStatus {
		t.Helper()
		var out []store.LinkAgentStatus
		read(t, s, func(q store.Queries) error {
			var err error
			out, err = q.ListLinkAgentStatus(ctx, "cl-1")
			return err
		})
		return out
	}
	if got := list(); len(got) != 0 {
		t.Errorf("the status of agents never heard: %+v", got)
	}
	heard := store.LinkAgentStatus{Binding: active, HeardAt: 100, Mode: "observe", AgentVersion: "v0.3.0", AgentImage: "ghcr.io/minosfleet/minosd-agent@sha256:" + keyA, Ready: true}
	write(t, s, func(q store.Queries) error {
		if ok, err := q.PutLinkAgentStatus(ctx, heard); err != nil || !ok {
			t.Errorf("put: %v, %v", ok, err)
		}
		for _, b := range []string{pending, revoked} {
			other := heard
			other.Binding = b
			if ok, err := q.PutLinkAgentStatus(ctx, other); err != nil || ok {
				t.Errorf("the status of a binding that is not active (%s): %v, %v", b, ok, err)
			}
		}
		older := heard
		older.HeardAt, older.Mode, older.Ready = 99, "manage", false
		if ok, err := q.PutLinkAgentStatus(ctx, older); err != nil || ok {
			t.Errorf("a status older than the one held: %v, %v", ok, err)
		}
		return nil
	})
	same(t, "the status after the refusals", list(), []store.LinkAgentStatus{heard})
	for what, st := range map[string]store.LinkAgentStatus{
		"a mode not in the list":    {Binding: active, HeardAt: 200, Mode: "watch", AgentVersion: "v", AgentImage: "i"},
		"a version of 65 bytes":     {Binding: active, HeardAt: 200, Mode: "observe", AgentVersion: strings.Repeat("v", 65), AgentImage: "i"},
		"no version":                {Binding: active, HeardAt: 200, Mode: "observe", AgentImage: "i"},
		"an image of 513 bytes":     {Binding: active, HeardAt: 200, Mode: "observe", AgentVersion: "v", AgentImage: strings.Repeat("i", 513)},
		"a version with a NUL byte": {Binding: active, HeardAt: 200, Mode: "observe", AgentVersion: "v\x00", AgentImage: "i"},
		"a time before the epoch":   {Binding: active, HeardAt: -1, Mode: "observe", AgentVersion: "v", AgentImage: "i"},
	} {
		if err := s.Write(ctx, func(q store.Queries) error { _, err := q.PutLinkAgentStatus(ctx, st); return err }); err == nil {
			t.Errorf("%s was recorded", what)
		}
	}
	same(t, "the status after the refused values", list(), []store.LinkAgentStatus{heard})
	later := heard
	later.HeardAt, later.Mode, later.Ready = 160, "manage", false
	write(t, s, func(q store.Queries) error {
		ok, err := q.PutLinkAgentStatus(ctx, later)
		if err != nil || !ok {
			t.Errorf("a later status: %v, %v", ok, err)
		}
		return nil
	})
	same(t, "a later status in place of the one before", list(), []store.LinkAgentStatus{later})
	write(t, s, func(q store.Queries) error { _, err := q.DeleteCluster(ctx, "cl-1"); return err })
	if got := list(); len(got) != 0 {
		t.Errorf("the status after its cluster was deleted: %+v", got)
	}
	// Counted around the store: no row of the deleted cluster's agents is
	// left, and the other cluster's is.
	for _, c := range []struct{ binding, want string }{{active, "0"}, {other, "1"}} {
		got, err := d.One(ctx, s, `SELECT CAST(count(*) AS TEXT) FROM link_agent_status WHERE binding = '`+c.binding+`'`)
		if err != nil || got != c.want {
			t.Errorf("rows of status of %s after cl-1 was deleted: %s, %v, want %s", c.binding, got, err, c.want)
		}
	}
}

// HardwareNames returns, of the tables and columns given, those whose name
// says it holds a hardware identifier of a machine (its SMBIOS UUID, serial
// or MAC) or a list of machines the owner took the agent off. The hub keeps
// neither: a UUID is key material for one of Talos's disk encryption keys,
// and the memory of machines is the cluster's own.
func HardwareNames(columns map[string][]string) []string {
	var out []string
	word := func(name string, words ...string) bool {
		for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '_' || r == '-' }) {
			if slices.Contains(words, w) {
				return true
			}
		}
		return false
	}
	within := func(name string, parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(strings.ToLower(name), p) })
	}
	named := func(name string) bool {
		return within(name, "uuid", "smbios", "hwaddr", "macaddr", "serialno", "systemid", "system_id", "hwid", "hw_id", "exclu") ||
			word(name, "mac", "macs", "serial", "serials", "sn", "hardware", "hw", "nic")
	}
	for table, cols := range columns {
		if named(table) {
			out = append(out, table)
		}
		for _, c := range cols {
			if named(c) {
				out = append(out, table+"."+c)
			}
		}
	}
	slices.Sort(out)
	return out
}

// NoHardwareIdentifiers holds the schema to HardwareNames: columns lists
// every table of a store with its columns, and planted is the same after a
// migration that adds the names wanted, which must all be found.
func NoHardwareIdentifiers(t *testing.T, columns, planted map[string][]string, wanted []string) {
	t.Helper()
	if len(columns) < 10 {
		t.Fatalf("%d tables read: the schema was not read", len(columns))
	}
	if got := HardwareNames(columns); len(got) != 0 {
		t.Errorf("the schema names hardware identifiers or a list of machines taken off: %q", got)
	}
	if got := HardwareNames(planted); !slices.Equal(got, wanted) {
		t.Errorf("planted names found: %q, want %q", got, wanted)
	}
}

// PlantedHardware is the statements of a migration that adds what
// NoHardwareIdentifiers must find, and the names it must find.
var PlantedHardware = struct {
	Statements []string
	Names      []string
}{
	Statements: []string{
		"ALTER TABLE link_bindings ADD COLUMN machine_uuid TEXT",
		"ALTER TABLE link_bindings ADD COLUMN serial TEXT",
		"ALTER TABLE link_bindings ADD COLUMN mac TEXT",
		"ALTER TABLE link_bindings ADD COLUMN macaddr TEXT",
		"ALTER TABLE link_bindings ADD COLUMN serialno TEXT",
		"ALTER TABLE link_bindings ADD COLUMN machine_sn TEXT",
		"ALTER TABLE link_bindings ADD COLUMN system_id TEXT",
		"ALTER TABLE link_bindings ADD COLUMN board_serial TEXT",
		"ALTER TABLE link_bindings ADD COLUMN hw_id TEXT",
		"ALTER TABLE link_bindings ADD COLUMN nic_address TEXT",
		"CREATE TABLE agent_exclusions (cluster_id TEXT PRIMARY KEY, machine TEXT NOT NULL)",
	},
	Names: []string{"agent_exclusions", "link_bindings.board_serial", "link_bindings.hw_id", "link_bindings.mac", "link_bindings.macaddr", "link_bindings.machine_sn",
		"link_bindings.machine_uuid", "link_bindings.nic_address", "link_bindings.serial", "link_bindings.serialno",
		"link_bindings.system_id"},
}

// Raw is a way around the store to a database at an earlier schema.
type Raw struct {
	// Exec runs one statement.
	Exec func(statement string) error
	// One runs a query of one row and one column and returns it as text.
	One func(query string) (string, error)
}

// The last release's schema is that of the migrations up to this one.
const lastReleaseSchema = 66

// LastReleaseSchema is the last migration of the last release.
func LastReleaseSchema() int { return lastReleaseSchema }

// AgentsMigration holds the migration that gives each agent a binding of its
// own to what a hub in use has. before opens the database at the last
// release's schema; broken opens it with that migration and a statement that
// fails at its end, and must fail; after opens it with every migration; and
// older opens it again as the last release would and must be refused. Each
// opens the same database; before's and after's stores are closed here.
func AgentsMigration(t *testing.T, before func(t *testing.T) (store.Store, Raw), broken func(t *testing.T) error,
	after func(t *testing.T) store.Store, older func(t *testing.T) error) {
	t.Helper()
	ctx := context.Background()
	const (
		r1, r2, live, waiting = "000000000000000000000000000000f1", "000000000000000000000000000000f2", "000000000000000000000000000000f3", "000000000000000000000000000000f4"
	)
	old, raw := before(t)
	write(t, old, func(q store.Queries) error {
		for _, c := range []store.Cluster{cluster("cl-1", "one"), cluster("cl-2", "two")} {
			if err := q.InsertCluster(ctx, c); err != nil {
				return err
			}
		}
		return nil
	})
	// As the last release writes them: two attaches revoked, the third
	// active with a session and a mark, and a pending one of another
	// cluster.
	for _, stmt := range []string{
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('` + r1 + `', 'cl-1', 'pending', 1)`,
		`UPDATE link_bindings SET state = 'active' WHERE binding = '` + r1 + `'`,
		`UPDATE link_bindings SET state = 'revoked', revoked_at = 2 WHERE binding = '` + r1 + `'`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('` + r2 + `', 'cl-1', 'pending', 3)`,
		`UPDATE link_bindings SET state = 'revoked', revoked_at = 4 WHERE binding = '` + r2 + `'`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('` + live + `', 'cl-1', 'pending', 5)`,
		`UPDATE link_bindings SET state = 'active' WHERE binding = '` + live + `'`,
		`UPDATE link_sessions SET epoch = 7, binding = '` + live + `', stream = 's-1' WHERE cluster_id = 'cl-1'`,
		`INSERT INTO link_stream_marks (binding, stream, mark) VALUES ('` + live + `', 's-1', 42)`,
		`INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('` + waiting + `', 'cl-2', 'pending', 6)`,
	} {
		if err := raw.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	// What the old schema says, to compare after a failed migration.
	snapshot := func() string {
		t.Helper()
		var parts []string
		for _, q := range []string{
			`SELECT CAST(max(version_id) AS TEXT) FROM goose_db_version`,
			`SELECT CAST(count(*) AS TEXT) FROM link_bindings WHERE state = 'revoked'`,
			`SELECT binding || ' ' || state FROM link_bindings WHERE state <> 'revoked' AND cluster_id = 'cl-1'`,
			`SELECT binding || ' ' || state FROM link_bindings WHERE cluster_id = 'cl-2'`,
			`SELECT CAST(epoch AS TEXT) || ' ' || binding || ' ' || stream FROM link_sessions WHERE cluster_id = 'cl-1'`,
			`SELECT CAST(mark AS TEXT) FROM link_stream_marks WHERE binding = '` + live + `'`,
		} {
			v, err := raw.One(q)
			if err != nil {
				t.Fatalf("%v\n%s", err, q)
			}
			parts = append(parts, v)
		}
		return strings.Join(parts, "; ")
	}
	was := snapshot()
	if want := fmt.Sprintf("%d; 2; %s active; %s pending; 7 %s s-1; 42", lastReleaseSchema, live, waiting, live); was != want {
		t.Fatalf("the store of the last release: %s, want %s", was, want)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// A migration that fails at its end leaves the store as it was.
	if err := broken(t); err == nil {
		t.Fatal("a migration with a failing statement was applied")
	}
	old, raw = before(t)
	if got := snapshot(); got != was {
		t.Errorf("after a failed migration: %s, want %s", got, was)
	}
	for _, stmt := range []string{`SELECT form FROM link_bindings`, `SELECT 1 FROM link_agent_status`} {
		if err := raw.Exec(stmt); err == nil {
			t.Errorf("after a failed migration the new schema is there: %s", stmt)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	check := func(s store.Store, epoch int64) {
		t.Helper()
		read(t, s, func(q store.Queries) error {
			got, err := q.ListLinkBindings(ctx, "cl-1")
			same(t, "the bindings after the migration", got, []store.LinkBinding{
				{Binding: r1, ClusterID: "cl-1", State: store.LinkBindingRevoked, CreatedAt: 1, RevokedAt: ni(2), Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach},
				{Binding: r2, ClusterID: "cl-1", State: store.LinkBindingRevoked, CreatedAt: 3, RevokedAt: ni(4), Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach},
				{Binding: live, ClusterID: "cl-1", State: store.LinkBindingActive, CreatedAt: 5, Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach},
			})
			cur, cerr := q.GetCurrentLinkBinding(ctx, "cl-1")
			same(t, "the current binding after the migration", cur.Binding, live)
			w, werr := q.GetLinkBinding(ctx, waiting)
			same(t, "the pending binding after the migration", w, store.LinkBinding{Binding: waiting, ClusterID: "cl-2", State: store.LinkBindingPending,
				CreatedAt: 6, Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach})
			sess, serr := q.GetLinkSession(ctx, "cl-1")
			same(t, "the session after the migration", sess, store.LinkSession{ClusterID: "cl-1", Epoch: epoch, Binding: ns(live), Stream: ns("s-1")})
			mark, merr := q.GetLinkStreamMark(ctx, live, "s-1")
			same(t, "the mark after the migration", mark, int64(42+epoch-7))
			st, lerr := q.ListLinkAgentStatus(ctx, "cl-1")
			same(t, "the status after the migration", len(st), 0)
			return errors.Join(err, cerr, werr, serr, merr, lerr)
		})
	}
	s := after(t)
	check(s, 7)
	// The agent goes on: its next session follows the epoch, its marks go
	// on, and a second attach is still refused while it is bound.
	write(t, s, func(q store.Queries) error {
		epoch, err := q.OpenLinkSession(ctx, "cl-1", live, "s-1")
		if err != nil || epoch != 8 {
			t.Errorf("the agent's next session: %d, %v, want 8", epoch, err)
		}
		return q.RaiseLinkStreamMark(ctx, live, "s-1", 43)
	})
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertLinkBinding(ctx, "000000000000000000000000000000f5", "cl-1", 9)
	}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("a second attach after the migration: %v, want ErrConflict", err)
	}
	check(s, 8)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// A second start changes nothing.
	s = after(t)
	check(s, 8)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The last release does not start on the migrated store.
	if err := older(t); err == nil || !strings.Contains(err.Error(), "belongs to a newer version of minosd") {
		t.Errorf("the last release on the migrated store: %v", err)
	}
	s = after(t)
	check(s, 8)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// FirstKeyMigration holds the migration that gives each binding of an agent
// that Talos runs its first key, on a store at the schema before it
// (before, which writes the rows as that schema's hub does). Each binding
// with a key is given its previous key, or its current one when it has no
// previous; a binding without a key, of either form, is given none; a
// revoked binding is given its first key as a live one is. after opens the
// same database with every migration; both stores are closed here.
func FirstKeyMigration(t *testing.T, before func(t *testing.T) (store.Store, Raw), after func(t *testing.T) (store.Store, Raw)) {
	t.Helper()
	ctx := context.Background()
	const (
		once, renewed, gone, never, dep = "000000000000000000000000000000e1", "000000000000000000000000000000e2", "000000000000000000000000000000e3",
			"000000000000000000000000000000e4", "000000000000000000000000000000e5"
	)
	old, raw := before(t)
	write(t, old, func(q store.Queries) error {
		for _, c := range []store.Cluster{cluster("cl-t", "talos"), cluster("cl-d", "deployment")} {
			if err := q.InsertCluster(ctx, c); err != nil {
				return err
			}
		}
		return nil
	})
	activate := func(binding, key string, notBefore int64) string {
		c := issued(key, notBefore)
		return fmt.Sprintf(`UPDATE link_bindings SET state = 'active', key_fingerprint = '%s', last_cert = '%s', cert_not_before = %d, cert_not_after = %d WHERE binding = '%s'`,
			c.KeyFingerprint, c.PEM, c.NotBefore, c.NotAfter, binding)
	}
	renew := func(binding, key string, notBefore int64) string {
		c := issued(key, notBefore)
		return fmt.Sprintf(`UPDATE link_bindings SET prev_key_fingerprint = key_fingerprint, key_fingerprint = '%s', last_cert = '%s', cert_not_before = %d, cert_not_after = %d WHERE binding = '%s'`,
			c.KeyFingerprint, c.PEM, c.NotBefore, c.NotAfter, binding)
	}
	insert := func(binding, clusterID, form string, at int) string {
		return fmt.Sprintf(`INSERT INTO link_bindings (binding, cluster_id, state, created_at, form) VALUES ('%s', '%s', 'pending', %d, '%s')`,
			binding, clusterID, at, form)
	}
	// As the schema before writes them: one agent that never renewed, one
	// that renewed twice (A, then D, then E), one that renewed once and was
	// revoked, one revoked before it was active, and an agent of today's
	// form in another cluster.
	for _, stmt := range []string{
		insert(once, "cl-t", "talosContainer", 1), activate(once, keyB, 100),
		insert(renewed, "cl-t", "talosContainer", 2), activate(renewed, keyA, 100), renew(renewed, keyD, 200), renew(renewed, keyE, 300),
		insert(gone, "cl-t", "talosContainer", 3), activate(gone, keyC, 100), renew(gone, keyA, 200),
		`UPDATE link_bindings SET state = 'revoked', revoked_at = 400 WHERE binding = '` + gone + `'`,
		insert(never, "cl-t", "talosContainer", 4),
		`UPDATE link_bindings SET state = 'revoked', revoked_at = 400 WHERE binding = '` + never + `'`,
		insert(dep, "cl-d", "deployment", 5), `UPDATE link_bindings SET state = 'active' WHERE binding = '` + dep + `'`,
	} {
		if err := raw.Exec(stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, raw := after(t)
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	first := map[string]sql.NullString{}
	read(t, s, func(q store.Queries) error {
		for _, c := range []string{"cl-t", "cl-d"} {
			bs, err := q.ListLinkBindings(ctx, c)
			if err != nil {
				return err
			}
			for _, b := range bs {
				first[b.Binding] = b.FirstKeyFingerprint
			}
		}
		return nil
	})
	same(t, "the first keys after the migration", first, map[string]sql.NullString{
		once:    ns(keyB),
		renewed: ns(keyD), // the previous key: A, before it, was never kept
		gone:    ns(keyC),
		never:   {},
		dep:     {},
	})
	// From here on the rule holds for the rows that were there: a first key
	// given is not changed, also for a revoked binding.
	for _, stmt := range []string{
		`UPDATE link_bindings SET first_key_fingerprint = '` + keyA + `' WHERE binding = '` + renewed + `'`,
		`UPDATE link_bindings SET first_key_fingerprint = NULL WHERE binding = '` + once + `'`,
	} {
		if err := raw.Exec(stmt); err == nil {
			t.Errorf("the database accepted after the migration: %s", stmt)
		}
	}
}
