package hub

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// linkCAStore is an empty store, and the record of the link CA in it.
func linkCAStore(t *testing.T) (store.Store, func() store.LinkCA) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, func() store.LinkCA {
		t.Helper()
		r, err := readLinkCARecord(ctx, st)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
}

// writePEM writes b to a new file and returns its path.
func writePEM(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "link-ca.crt")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The gateway records the link CA's certificate beside its fingerprint: at
// the first start, and once on a record an earlier version made without
// it. A record whose certificate is not the CA's stops the start.
func TestTheGatewayRecordsTheLinkCACertificate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")

	st, record := linkCAStore(t)
	ca, created, err := recordedLinkCA(ctx, quiet(), st, cert, key)
	if err != nil || !created {
		t.Fatalf("the first start: created %v, %v", created, err)
	}
	if got := record(); got.Fingerprint != ca.Fingerprint() || got.Certificate != string(ca.CertificatePEM()) {
		t.Errorf("the first start recorded %+v", got)
	}

	// A record of an earlier version: the fingerprint alone.
	older, record := linkCAStore(t)
	if err := older.Write(ctx, func(q store.Queries) error {
		return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: ca.Fingerprint()}, 1)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recordedLinkCA(ctx, quiet(), older, cert, key); err != nil {
		t.Fatal(err)
	}
	if got := record(); got.Certificate != string(ca.CertificatePEM()) {
		t.Errorf("a record without the certificate was not filled: %+v", got)
	}
	// The next start finds it filled and changes nothing.
	if _, _, err := recordedLinkCA(ctx, quiet(), older, cert, key); err != nil {
		t.Errorf("a start on a filled record: %v", err)
	}

	// A record whose certificate is another CA's under this one's
	// fingerprint: the store was changed outside the hub.
	other, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := linkCAStore(t)
	if err := forged.Write(ctx, func(q store.Queries) error {
		return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: ca.Fingerprint(), Certificate: string(other.CertificatePEM())}, 1)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recordedLinkCA(ctx, quiet(), forged, cert, key); err == nil || !strings.Contains(err.Error(), "changed outside the hub") {
		t.Errorf("a record with another CA's certificate: %v", err)
	}
}

// A process without the agent link takes the link CA certificate from the
// store; a file given to it must be one plain CA certificate and the one the
// store records, or the start is refused.
func TestAProcessWithoutTheLinkTakesTheLinkCAFromTheStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	missing := filepath.Join(dir, "missing.crt")

	// Nothing recorded yet, no file: the read waits for the record.
	st, _ := linkCAStore(t)
	load, recorded, err := apiLinkCA(ctx, st, missing)
	if err != nil || recorded || load == nil {
		t.Fatalf("an empty store: recorded %v, loader %v, %v", recorded, load != nil, err)
	}
	if got, err := load(ctx); err != nil || got != nil {
		t.Errorf("before the gateway started: %d bytes, %v", len(got), err)
	}
	// A file with nothing to compare it with is refused.
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := apiLinkCA(ctx, st, writePEM(t, ca.CertificatePEM())); err == nil || !strings.Contains(err.Error(), "records no link CA") {
		t.Errorf("a file and no record: %v", err)
	}

	// The gateway starts and records its CA: the loader now finds it.
	gw, created, err := recordedLinkCA(ctx, quiet(), st, certPath, keyPath)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	if got, err := load(ctx); err != nil || string(got) != string(gw.CertificatePEM()) {
		t.Errorf("after the gateway recorded it: %d bytes, %v", len(got), err)
	}
	// A process started after that finds it recorded at its start.
	load, recorded, err = apiLinkCA(ctx, st, missing)
	if err != nil || !recorded {
		t.Fatalf("a recorded certificate: recorded %v, %v", recorded, err)
	}
	if got, err := load(ctx); err != nil || string(got) != string(gw.CertificatePEM()) {
		t.Errorf("a recorded certificate: %d bytes, %v", len(got), err)
	}

	// A file: the gateway's own certificate is taken.
	load, recorded, err = apiLinkCA(ctx, st, certPath)
	if err != nil || !recorded {
		t.Fatalf("the gateway's certificate file: recorded %v, %v", recorded, err)
	}
	if got, err := load(ctx); err != nil || string(got) != string(gw.CertificatePEM()) {
		t.Errorf("the gateway's certificate file: %d bytes, %v", len(got), err)
	}
	// Another CA's certificate is refused, and the refusal names both.
	err = func() error { _, _, err := apiLinkCA(ctx, st, writePEM(t, ca.CertificatePEM())); return err }()
	if err == nil || !strings.Contains(err.Error(), "is not this hub's link CA") ||
		!strings.Contains(err.Error(), ca.Fingerprint()) || !strings.Contains(err.Error(), gw.Fingerprint()) {
		t.Errorf("another CA's certificate file: %v", err)
	}
	// What the read of the link CA would refuse is refused at the start: a
	// bundle, a key beside the certificate, text around it.
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		"a bundle of two":             append(append([]byte{}, gw.CertificatePEM()...), ca.CertificatePEM()...),
		"the certificate and its key": append(append([]byte{}, gw.CertificatePEM()...), keyPEM...),
		"text before the certificate": append([]byte("the link CA\n"), gw.CertificatePEM()...),
		"the key alone":               keyPEM,
	} {
		_, _, err := apiLinkCA(ctx, st, writePEM(t, b))
		if err == nil || !strings.Contains(err.Error(), "not exactly one plain CA certificate") {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("%s: the refusal repeats the file: %v", name, err)
		}
	}

	// A record whose certificate is not the one its fingerprint names
	// stops the start, file or not.
	forged, _ := linkCAStore(t)
	if err := forged.Write(ctx, func(q store.Queries) error {
		return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: gw.Fingerprint(), Certificate: string(ca.CertificatePEM())}, 1)
	}); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{missing, certPath} {
		if _, _, err := apiLinkCA(ctx, forged, file); err == nil || !strings.Contains(err.Error(), "changed outside the hub") {
			t.Errorf("a forged record, file %s: %v", filepath.Base(file), err)
		}
	}
}

// A process without the agent link serves the CA the store records at the
// moment of each use, not the one it found at its start: after the CA is
// started over on purpose (the record removed, the gateway started on new
// files), the new CA is served without a restart, and a certificate file
// that named the old one is refused, never served.
func TestAProcessWithoutTheLinkServesTheCARecordedNow(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir1, dir2 := t.TempDir(), t.TempDir()
	first, _, err := recordedLinkCA(ctx, quiet(), st, filepath.Join(dir1, "link-ca.crt"), filepath.Join(dir1, "link-ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	fromStore, _, err := apiLinkCA(ctx, st, filepath.Join(dir1, "missing.crt"))
	if err != nil {
		t.Fatal(err)
	}
	fromFile, _, err := apiLinkCA(ctx, st, filepath.Join(dir1, "link-ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	for name, load := range map[string]func(context.Context) ([]byte, error){"store": fromStore, "file": fromFile} {
		if got, err := load(ctx); err != nil || string(got) != string(first.CertificatePEM()) {
			t.Errorf("%s, before: %d bytes, %v", name, len(got), err)
		}
	}

	// The owner starts over: the record goes.
	raw, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "DELETE FROM link_ca"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if got, err := fromStore(ctx); err != nil || got != nil {
		t.Errorf("store, no record: %d bytes, %v", len(got), err)
	}
	if got, err := fromFile(ctx); err == nil || got != nil || !strings.Contains(err.Error(), "the store now records no link CA") {
		t.Errorf("file, no record: %d bytes, %v", len(got), err)
	}

	// The gateway starts on new files and records a new CA.
	second, created, err := recordedLinkCA(ctx, quiet(), st, filepath.Join(dir2, "link-ca.crt"), filepath.Join(dir2, "link-ca.key"))
	if err != nil || !created || second.Fingerprint() == first.Fingerprint() {
		t.Fatalf("the new CA: created %v, %v", created, err)
	}
	if got, err := fromStore(ctx); err != nil || string(got) != string(second.CertificatePEM()) {
		t.Errorf("store, the new CA: served the old one %v, %d bytes, %v", string(got) == string(first.CertificatePEM()), len(got), err)
	}
	got, err := fromFile(ctx)
	if err == nil || got != nil || !strings.Contains(err.Error(), "the store now records the link CA "+second.Fingerprint()) ||
		!strings.Contains(err.Error(), "restart this process") {
		t.Errorf("file, the new CA: served the old one %v, %v", string(got) == string(first.CertificatePEM()), err)
	}
}
