package hub

import (
	"bytes"
	"connectrpc.com/connect"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// taken returns an address something else listens on until the test ends.
func taken(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

func TestLinkSettings(t *testing.T) {
	base := []string{"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd"}
	with := func(more ...string) []string { return append(append([]string{}, base...), more...) }

	c, err := LoadConfig(with("--link-public-address", "hub.example.test:8443"), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.LinkListen != ":8443" || c.LinkCACertFile != "link-ca.crt" || c.LinkCAKeyFile != "link-ca.key" {
		t.Errorf("defaults: %q %q %q", c.LinkListen, c.LinkCACertFile, c.LinkCAKeyFile)
	}
	if names, ips, err := c.linkNames(); err != nil || len(names) != 1 || names[0] != "hub.example.test" || len(ips) != 0 {
		t.Errorf("a name: %v %v %v", names, ips, err)
	}
	// The accepted forms, each with what the certificate is issued for.
	for addr, want := range map[string]string{
		"hub.example.test:8443":                   "name hub.example.test",
		"HUB.Example.test:1":                      "name HUB.Example.test",
		"localhost:65535":                         "name localhost",
		"xn--hb-xka.example:8443":                 "name xn--hb-xka.example",
		"1a.example:8443":                         "name 1a.example",
		"1.2.3.example:8443":                      "name 1.2.3.example",
		strings.Repeat("a", 63) + ".example:8443": "name " + strings.Repeat("a", 63) + ".example",
		"192.0.2.7:8443":                          "address 192.0.2.7",
		"127.0.0.1:10":                            "address 127.0.0.1",
		"0x7f.example:8443":                       "name 0x7f.example",
		"hub.0x7g:8443":                           "name hub.0x7g",
		"[2001:db8::7]:443":                       "address 2001:db8::7",
		"[2001:DB8:0:0::7]:443":                   "address 2001:db8::7",
		"[::1]:8443":                              "address ::1",
	} {
		c, err := LoadConfig(with("--link-public-address", addr), noEnv, io.Discard)
		if err != nil {
			t.Errorf("%s is refused: %v", addr, err)
			continue
		}
		names, ips, err := c.linkNames()
		var got string
		switch {
		case err != nil:
			got = err.Error()
		case len(names) == 1 && len(ips) == 0:
			got = "name " + names[0]
		case len(names) == 0 && len(ips) == 1:
			got = "address " + ips[0].String()
		default:
			got = strconv.Itoa(len(names)) + " names and " + strconv.Itoa(len(ips)) + " addresses"
		}
		if got != want {
			t.Errorf("%s: the certificate is for %s, want %s", addr, got, want)
		}
	}
	// The refused forms: each is refused when the settings are read,
	// whatever the role, with the message about the form and what is wrong
	// with this one, and without the value in the message.
	for _, c := range []struct{ name, addr, why string }{
		{"brackets around a short IPv4 form", "[1.2.3]:8443", "brackets hold an IPv6 address and nothing else"},
		{"brackets around an IPv4 address", "[192.0.2.7]:8443", "an IPv4 address is written without brackets"},
		{"brackets around a name", "[hub.example.test]:8443", "brackets hold an IPv6 address and nothing else"},
		{"empty brackets", "[]:8443", "brackets hold an IPv6 address and nothing else"},
		{"brackets that do not close", "[2001:db8::7:8443", "brackets hold an IPv6 address and nothing else"},
		{"brackets with text after them", "[2001:db8::7]x:8443", "brackets hold an IPv6 address and nothing else"},
		{"brackets inside brackets", "[[2001:db8::7]]:8443", "brackets hold an IPv6 address and nothing else"},
		{"an IPv6 address without brackets", "2001:db8::7:8443", "an IPv6 address is written in brackets"},
		{"an IPv6 address with a zone", "[fe80::1%eth0]:8443", "with a zone"},
		{"an IPv6 address with a zone and no brackets", "fe80::1%eth0:8443", "an IPv6 address is written in brackets"},
		{"an IPv4 address in IPv6 form", "[::ffff:192.0.2.7]:8443", "an IPv4 address in IPv6 form"},
		{"a malformed IPv6 address", "[2001:db8:::7]:8443", "brackets hold an IPv6 address and nothing else"},
		{"the unspecified IPv4 address", "0.0.0.0:8443", "the unspecified address"},
		{"the unspecified IPv6 address", "[::]:8443", "the unspecified address"},
		{"the unspecified IPv6 address written long", "[0:0:0:0:0:0:0:0]:8443", "the unspecified address"},
		{"the unspecified IPv4 address in brackets", "[0.0.0.0]:8443", "an IPv4 address is written without brackets"},
		{"the unspecified address without brackets", ":::8443", "an IPv6 address is written in brackets"},
		{"a port with a leading zero", "hub.example.test:08443", "the port is missing, or is not"},
		{"a port with a plus sign", "hub.example.test:+8443", "the port is missing, or is not"},
		{"a port with a minus sign", "hub.example.test:-8443", "the port is missing, or is not"},
		{"a port of zeros", "hub.example.test:00", "the port is missing, or is not"},
		{"port 0", "hub.example.test:0", "the port is missing, or is not"},
		{"port 65536", "hub.example.test:65536", "the port is missing, or is not"},
		{"a port above 65535", "hub.example.test:70000", "the port is missing, or is not"},
		{"a port of many digits", "hub.example.test:18446744073709559811", "the port is missing, or is not"},
		{"a port with a space", "hub.example.test: 8443", "the port is missing, or is not"},
		{"a port in other digits", "hub.example.test:\u0668\u0664\u0664\u0663", "the port is missing, or is not"},
		{"a port that is a name", "hub.example.test:https", "the port is missing, or is not"},
		{"an empty port", "hub.example.test:", "the port is missing, or is not"},
		{"an address without a port", "hub.example.test", "the port is missing, or is not"},
		{"an IPv6 address without a port", "[2001:db8::7]", "the port is missing, or is not"},
		{"an address without a host", ":8443", "there is no host"},
		{"two ports", "hub.example.test:8443:8443", "not a name a certificate can carry"},
		{"a URL", "https://hub.example.test:8443", "not a name a certificate can carry"},
		{"a path", "hub.example.test:8443/", "the port is missing, or is not"},
		{"a wildcard", "*.example.test:8443", "not a name a certificate can carry"},
		{"a name with a final dot", "hub.example.test.:8443", "the name ends in a dot"},
		{"an address with a final dot", "192.0.2.7.:8443", "the name ends in a dot"},
		{"a name with an empty label", "hub..example.test:8443", "not a name a certificate can carry"},
		{"a name with an underscore", "hub_link.example.test:8443", "not a name a certificate can carry"},
		{"a name with a space", "hub.example.test :8443", "not a name a certificate can carry"},
		{"a name with a line end", "hub.example.test\n:8443", "not a name a certificate can carry"},
		{"a name that is not ASCII", "h\u00fcb.example.test:8443", "not a name a certificate can carry"},
		{"a label of 64 characters", strings.Repeat("a", 64) + ".example:8443", "not a name a certificate can carry"},
		{"a name of 255 characters", strings.Repeat("a.", 127) + "a:8443", "not a name a certificate can carry"},
		{"a short IPv4 form", "1.2.3:8443", "the last label of the name is a number"},
		{"an IPv4 address with a leading zero", "192.0.2.07:8443", "the last label of the name is a number"},
		{"an IPv4 address with an octet of 256", "256.0.2.7:8443", "the last label of the name is a number"},
		{"five numbers", "1.2.3.4.5:8443", "the last label of the name is a number"},
		{"a number as the host", "3232235521:8443", "the last label of the name is a number"},
		{"a name whose last label is a number", "hub.example.7:8443", "the last label of the name is a number"},
		{"two hexadecimal numbers", "0x7f.0x1:8443", "the last label of the name is a number"},
		{"a hexadecimal number as the host", "0x7f000001:8443", "the last label of the name is a number"},
		{"a short form that ends in a hexadecimal number", "1.2.0x3:8443", "the last label of the name is a number"},
		{"four numbers, the last hexadecimal", "1.2.3.0x4:8443", "the last label of the name is a number"},
		{"a name whose last label is a hexadecimal number", "hub.example.0X7F:8443", "the last label of the name is a number"},
		{"a name whose last label is 0x", "hub.example.0x:8443", "the last label of the name is a number"},
	} {
		for _, role := range []string{"all", "gateway", "api", "worker"} {
			_, err := LoadConfig(with("--role", role, "--link-public-address", c.addr), noEnv, io.Discard)
			switch {
			case err == nil:
				t.Errorf("role %s with %s (%q) is accepted", role, c.name, c.addr)
			case !errors.Is(err, errLinkPublicAddress):
				t.Errorf("role %s with %s (%q): refused for another reason: %v", role, c.name, c.addr, err)
			case !strings.Contains(err.Error(), c.why):
				t.Errorf("role %s with %s (%q): the refusal does not say %q: %v", role, c.name, c.addr, c.why, err)
			case strings.Contains(err.Error(), c.addr) || len(c.addr) > 5 && strings.Contains(err.Error(), strings.TrimSuffix(c.addr, ":8443")):
				t.Errorf("role %s with %s: the refusal repeats the value: %v", role, c.name, err)
			default:
				// Neither part of the value may be repeated: what lands
				// after the last colon can be a part of a credential.
				if i := strings.LastIndex(c.addr, ":"); i >= 0 {
					for _, part := range []string{c.addr[:i], c.addr[i+1:]} {
						if len(part) >= 3 && strings.Contains(err.Error(), part) {
							t.Errorf("role %s with %s: the refusal repeats %q of the value: %v", role, c.name, part, err)
						}
					}
				}
			}
		}
	}
	// The roles that do not run the link need none of it.
	for _, role := range []string{"api", "worker"} {
		if _, err := LoadConfig(with("--role", role, "--link-ca-key-file", "", "--link-listen", ""), noEnv, io.Discard); err != nil {
			t.Errorf("role %s without link settings: %v", role, err)
		}
	}
	for name, more := range map[string][]string{
		"no public address of the link": {},
		"no listen address":             {"--link-public-address", "hub.example.test:8443", "--link-listen", ""},
		"no key file":                   {"--link-public-address", "hub.example.test:8443", "--link-ca-key-file", ""},
		"no certificate file":           {"--link-public-address", "hub.example.test:8443", "--link-ca-cert-file", ""},
		"one file for both":             {"--link-public-address", "hub.example.test:8443", "--link-ca-cert-file", "/x/ca.pem", "--link-ca-key-file", "/x/./ca.pem"},
	} {
		for _, role := range []string{"all", "gateway"} {
			if _, err := LoadConfig(with(append([]string{"--role", role}, more...)...), noEnv, io.Discard); err == nil {
				t.Errorf("role %s with %s is accepted", role, name)
			}
		}
	}
}

// snapshot is every entry under dir with its kind, mode and content.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		line := strings.TrimPrefix(path, dir) + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			line += " -> " + target
		case info.Mode().IsRegular() && info.Mode().Perm()&0o400 != 0:
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += " " + string(b)
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// The hub creates its link CA when neither file exists, and loads the same
// one at every start after that.
func TestLinkCAIsCreatedOnceAndThenLoaded(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	first, created, err := openLinkCA(cert, key)
	if err != nil || !created {
		t.Fatalf("the first start: created %v, %v", created, err)
	}
	info, err := os.Stat(key)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v, %v", info, err)
	}
	before := snapshot(t, dir)
	for i := range 2 {
		again, created, err := openLinkCA(cert, key)
		if err != nil || created {
			t.Fatalf("start %d: created %v, %v", i+2, created, err)
		}
		if again.Fingerprint() != first.Fingerprint() || first.Fingerprint() == "" {
			t.Errorf("start %d has another CA", i+2)
		}
	}
	if snapshot(t, dir) != before {
		t.Error("loading the CA changed its files")
	}
}

// The store records the CA it was first started with, and the hub then runs
// with that CA or not at all: a CA whose files are lost is not replaced.
func TestLinkCAIsHeldToTheStoresRecord(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, cert, key := filepath.Join(dir, "minosd.db"), filepath.Join(dir, "ca", "link-ca.crt"), filepath.Join(dir, "ca", "link-ca.key")
	if err := os.Mkdir(filepath.Dir(cert), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	recorded := func() string {
		t.Helper()
		var f string
		if err := st.Read(ctx, func(q store.Queries) error {
			var err error
			var r store.LinkCA
			r, err = q.GetLinkCA(ctx)
			f = r.Fingerprint
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return f
	}

	first, created, err := recordedLinkCA(ctx, quiet(), st, cert, key)
	if err != nil || !created {
		t.Fatalf("the first start: created %v, %v", created, err)
	}
	if recorded() != first.Fingerprint() || len(recorded()) != 64 {
		t.Fatalf("the store records %q for the CA %s", recorded(), first.Fingerprint())
	}
	if again, created, err := recordedLinkCA(ctx, quiet(), st, cert, key); err != nil || created || again.Fingerprint() != first.Fingerprint() {
		t.Fatalf("the second start: created %v, %v", created, err)
	}
	certPEM, keyPEM := mustRead(t, cert), mustRead(t, key)
	put := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	// Another CA, of another hub.
	otherDir := t.TempDir()
	if _, _, err := openLinkCA(filepath.Join(otherDir, "ca.crt"), filepath.Join(otherDir, "ca.key")); err != nil {
		t.Fatal(err)
	}
	otherCert, otherKey := mustRead(t, filepath.Join(otherDir, "ca.crt")), mustRead(t, filepath.Join(otherDir, "ca.key"))

	for name, c := range map[string]struct {
		arrange func()
		want    string
	}{
		"both files removed":           {func() {}, "neither file exists"},
		"the key file removed":         {func() { put(cert, certPEM, 0o644) }, "the key file does not exist"},
		"the certificate file removed": {func() { put(key, keyPEM, 0o600) }, "the certificate file does not exist"},
		"the files of another CA": {func() {
			put(cert, otherCert, 0o644)
			put(key, otherKey, 0o600)
		}, "the files there are another CA's"},
	} {
		_ = os.Remove(cert)
		_ = os.Remove(key)
		c.arrange()
		before := snapshot(t, filepath.Dir(cert))
		ca, created, err := recordedLinkCA(ctx, quiet(), st, cert, key)
		if err == nil || ca != nil || created {
			t.Errorf("%s: the hub would start, created %v", name, created)
			continue
		}
		for _, want := range []string{"link CA: this store was started with the link CA whose certificate has the SHA-256 fingerprint " + first.Fingerprint(), c.want,
			"Nothing was created or changed. Restore the two files", "DELETE FROM link_ca", "restart every one of them", "every cluster must then be attached again"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the refusal lacks %q:\n  %v", name, want, err)
			}
		}
		if after := snapshot(t, filepath.Dir(cert)); after != before {
			t.Errorf("%s: the refusal changed the directory:\n%s\n--- was:\n%s", name, after, before)
		}
		if recorded() != first.Fingerprint() {
			t.Errorf("%s: the record changed", name)
		}
	}
	// The files restored: the hub starts again with its CA.
	put(cert, certPEM, 0o644)
	put(key, keyPEM, 0o600)
	if ca, created, err := recordedLinkCA(ctx, quiet(), st, cert, key); err != nil || created || ca.Fingerprint() != first.Fingerprint() {
		t.Errorf("after the restore: created %v, %v", created, err)
	}

	// Starting over on purpose, as the refusal says: both files and the
	// record removed. Then, and only then, a new CA is made.
	_ = os.Remove(cert)
	_ = os.Remove(key)
	raw, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "DELETE FROM link_ca"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	second, created, err := recordedLinkCA(ctx, quiet(), st, cert, key)
	if err != nil || !created || second.Fingerprint() == first.Fingerprint() || recorded() != second.Fingerprint() {
		t.Errorf("starting over: created %v, %v, recorded %q", created, err, recorded())
	}

	// A store without a record and a CA that is there: the first load
	// records it, and the store is then that CA's.
	st2, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if ca, created, err := recordedLinkCA(ctx, quiet(), st2, filepath.Join(otherDir, "ca.crt"), filepath.Join(otherDir, "ca.key")); err != nil || created {
		t.Fatalf("an existing CA on a store without a record: created %v, %v", created, err)
	} else if err := st2.Read(ctx, func(q store.Queries) error {
		r, err := q.GetLinkCA(ctx)
		if f := r.Fingerprint; err != nil || f != ca.Fingerprint() {
			t.Errorf("the first load recorded %q, %v", f, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := recordedLinkCA(ctx, quiet(), st2, cert, key); err == nil || !strings.Contains(err.Error(), "the files there are another CA's") {
		t.Errorf("that store with another CA: %v", err)
	}
}

// When both files go away between the look and the load, a CA is written
// before that is seen. It is refused, and the refusal does not say that
// nothing was created.
func TestLinkCAFilesThatVanishDuringTheStart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	st, err := sqlite.Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	first, _, err := recordedLinkCA(ctx, quiet(), st, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(cert)
	_ = os.Remove(key)
	defer func() { recordedFileThere = there }()
	recordedFileThere = func(string) (bool, error) { return true, nil }
	ca, created, err := recordedLinkCA(ctx, quiet(), st, cert, key)
	if err == nil || ca != nil || created {
		t.Fatalf("the hub would start with a CA that is not the recorded one: %v", err)
	}
	written, lerr := pki.LoadCA(cert, key)
	if lerr != nil {
		t.Fatalf("the test did not reach the path it is about: no CA was written: %v", lerr)
	}
	for _, want := range []string{first.Fingerprint(), "both files vanished while the hub was starting",
		"A new CA, with the fingerprint " + written.Fingerprint() + ", was written to the two paths", "Remove those two files, then restore the two files of that CA"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n  %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "Nothing was created") {
		t.Errorf("the refusal says nothing was created, and a CA was: %v", err)
	}
	// The record still names the first CA.
	if err := st.Read(ctx, func(q store.Queries) error {
		r, err := q.GetLinkCA(ctx)
		if f := r.Fingerprint; err != nil || f != first.Fingerprint() {
			t.Errorf("the record: %q, %v", f, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A CA found on a store without a record: its directory is synced before
// the record is written, a failed sync records nothing, and the log says
// when the CA is recorded.
func TestAFoundLinkCAIsSyncedThenRecorded(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	if _, _, err := openLinkCA(cert, key); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	recorded := func() string {
		var f string
		_ = st.Read(ctx, func(q store.Queries) error { r, _ := q.GetLinkCA(ctx); f = r.Fingerprint; return nil })
		return f
	}
	defer func(orig func(string) error) { syncLinkCADir = orig }(syncLinkCADir)
	real := syncLinkCADir
	syncLinkCADir = func(string) error { return errors.New("the disk is gone") }
	if ca, _, err := recordedLinkCA(ctx, quiet(), st, cert, key); err == nil || ca != nil || !strings.Contains(err.Error(), "could not be synced, so the CA there is not recorded") {
		t.Fatalf("with a directory that cannot be synced: %v", err)
	}
	if recorded() != "" {
		t.Fatal("a CA whose directory was not synced was recorded")
	}
	var synced []string
	syncLinkCADir = func(d string) error {
		if recorded() != "" {
			t.Error("the record was written before the directory was synced")
		}
		synced = append(synced, d)
		return real(d)
	}
	logs := &lockedBuffer{}
	ca, created, err := recordedLinkCA(ctx, slog.New(slog.NewJSONHandler(logs, nil)), st, cert, key)
	if err != nil || created || recorded() != ca.Fingerprint() {
		t.Fatalf("the found CA: created %v, %v, recorded %q", created, err, recorded())
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Errorf("synced %v, want the CA's directory once", synced)
	}
	if !strings.Contains(logs.String(), "is now recorded in the store") || !strings.Contains(logs.String(), ca.Fingerprint()) {
		t.Errorf("the log does not say that the CA was recorded: %s", logs)
	}
	// The next start finds the record: no sync, no such line.
	synced = nil
	logs = &lockedBuffer{}
	if _, _, err := recordedLinkCA(ctx, slog.New(slog.NewJSONHandler(logs, nil)), st, cert, key); err != nil || len(synced) != 0 || logs.String() != "" {
		t.Errorf("the start after: %v, synced %v, log %q", err, synced, logs)
	}
}

// A store whose record cannot be read is not a store without a record:
// nothing is loaded and nothing is created.
func TestLinkCANeedsTheStoresRecord(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ca, created, err := recordedLinkCA(ctx, quiet(), st, filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key"))
	if err == nil || ca != nil || created || !strings.Contains(err.Error(), "link CA: the store's record of it could not be read") {
		t.Errorf("with a store that cannot be read: created %v, %v", created, err)
	}
	if got := snapshot(t, dir); strings.Contains(got, "link-ca") {
		t.Errorf("a CA was created: %s", got)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A CA that was just created is loaded back before it is used: where the
// files do not keep their mode, the first start already refuses, and says
// that the files are left.
func TestANewLinkCAMustLoadBack(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	defer func() { createLinkCA = pki.CreateCA }()
	createLinkCA = func(certPath, keyPath string) (*pki.CA, error) {
		ca, err := pki.CreateCA(certPath, keyPath)
		if err == nil {
			// As a volume would that gives every file the group's bits.
			err = os.Chmod(keyPath, 0o660)
		}
		return ca, err
	}
	ca, created, err := openLinkCA(cert, key)
	if err == nil || ca != nil || created {
		t.Fatalf("a CA whose key file did not keep its mode is used: %v", err)
	}
	if !strings.Contains(err.Error(), "does not load back; the files are left as they are") || !strings.Contains(err.Error(), "mode 0600 or stricter") {
		t.Errorf("the refusal: %v", err)
	}
	before := snapshot(t, dir)
	if !strings.Contains(before, "link-ca.key") || !strings.Contains(before, "link-ca.crt") {
		t.Errorf("the files were removed: %s", before)
	}
	// The next start finds both files, and refuses again: it does not
	// create a second CA over the first.
	createLinkCA = pki.CreateCA
	if _, _, err := openLinkCA(cert, key); err == nil || !strings.Contains(err.Error(), "were not accepted, and nothing was changed") {
		t.Errorf("the start after: %v", err)
	}
	if snapshot(t, dir) != before {
		t.Error("the start after changed the files")
	}
}

// In every state but "neither file exists" the hub loads what is there or
// refuses to start. It never creates a CA because one failed to load, and
// it never touches a file it refuses.
func TestLinkCARefusals(t *testing.T) {
	// A good CA, and a second one, to take parts from.
	good, other := t.TempDir(), t.TempDir()
	for _, d := range []string{good, other} {
		if _, _, err := openLinkCA(filepath.Join(d, "ca.crt"), filepath.Join(d, "ca.key")); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	put := func(dir, name string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
			t.Fatal(err)
		}
		// WriteFile's mode passes through the umask.
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	// A certificate of the CA that is not a CA itself.
	ca, err := pki.LoadCA(filepath.Join(good, "ca.crt"), filepath.Join(good, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	chain, _, err := ca.IssueServer([]string{"hub.example.test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: chain[0]})
	root := os.Geteuid() == 0

	for name, c := range map[string]struct {
		// arrange puts the state into the directory; it returns false to
		// skip the case.
		arrange func(dir string) bool
		want    string
	}{
		"only the certificate": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			return true
		}, "the certificate file " + "DIR/ca.crt exists and the key file DIR/ca.key does not; a CA is created only when both are absent"},
		"only the key": {func(dir string) bool {
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return true
		}, "the key file DIR/ca.key exists and the certificate file DIR/ca.crt does not; a CA is created only when both are absent"},
		"a link that leads nowhere where the key should be, and no certificate": {func(dir string) bool {
			return os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "ca.key")) == nil
		}, "the key file DIR/ca.key exists and the certificate file DIR/ca.crt does not"},
		"a key file the group can read": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o640)
			return true
		}, "were not accepted, and nothing was changed: pki: the CA key file must be a regular file of the hub's own user with mode 0600 or stricter"},
		"a key file others can read": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o604)
			return true
		}, "pki: the CA key file must be a regular file"},
		"a key file that is a link to the key, as a Secret volume has it": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "..data-ca.key", read(good, "ca.key"), 0o600)
			return os.Symlink(filepath.Join(dir, "..data-ca.key"), filepath.Join(dir, "ca.key")) == nil
		}, "pki: the CA key file must be a regular file"},
		"a directory where the key should be": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			return os.Mkdir(filepath.Join(dir, "ca.key"), 0o700) == nil
		}, "pki: the CA key file must be a regular file"},
		"a key file of another user": {func(dir string) bool {
			if !root {
				return false // only root can give a file away
			}
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return os.Chown(filepath.Join(dir, "ca.key"), 65532, -1) == nil
		}, "pki: the CA key file must be a regular file of the hub's own user"},
		"a certificate file that cannot be read": {func(dir string) bool {
			if root {
				return false // root reads whatever the mode
			}
			put(dir, "ca.crt", read(good, "ca.crt"), 0o000)
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return true
		}, "pki: reading the CA certificate"},
		"a certificate that is not one": {func(dir string) bool {
			put(dir, "ca.crt", []byte("not a certificate\n"), 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return true
		}, "must hold exactly one certificate in PEM"},
		"an empty certificate file": {func(dir string) bool {
			put(dir, "ca.crt", nil, 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return true
		}, "must hold exactly one certificate in PEM"},
		"a certificate that is not a CA": {func(dir string) bool {
			put(dir, "ca.crt", leaf, 0o644)
			put(dir, "ca.key", read(good, "ca.key"), 0o600)
			return true
		}, "pki: the CA certificate is not a certificate authority"},
		"the key of another CA": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", read(other, "ca.key"), 0o600)
			return true
		}, "pki: the CA key does not belong to the CA certificate"},
		"a key file that holds no key": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", []byte("-----BEGIN PRIVATE KEY-----\nbm90IGEga2V5\n-----END PRIVATE KEY-----\n"), 0o600)
			return true
		}, "pki: the CA key file does not hold a PKCS #8 private key"},
		"an empty key file": {func(dir string) bool {
			put(dir, "ca.crt", read(good, "ca.crt"), 0o644)
			put(dir, "ca.key", nil, 0o600)
			return true
		}, "pki: the CA key file must hold exactly one PKCS #8 private key in PEM"},
	} {
		dir := t.TempDir()
		if !c.arrange(dir) {
			t.Logf("%s: not arranged here, skipped", name)
			continue
		}
		before := snapshot(t, dir)
		ca, created, err := openLinkCA(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
		if err == nil || ca != nil || created {
			t.Errorf("%s: the hub would start: CA %v, created %v", name, ca != nil, created)
		} else if got := strings.ReplaceAll(err.Error(), dir, "DIR"); !strings.HasPrefix(got, "link CA: ") || !strings.Contains(got, c.want) {
			t.Errorf("%s: refused with\n  %s\nwant it to say\n  %s", name, got, c.want)
		} else if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "bm90") {
			t.Errorf("%s: the refusal quotes the file: %v", name, err)
		}
		// Let the unreadable file be read again for the comparison.
		_ = os.Chmod(filepath.Join(dir, "ca.crt"), 0o644)
		restored := strings.ReplaceAll(before, "/ca.crt ----------", "/ca.crt -rw-r--r-- "+string(read(good, "ca.crt")))
		if after := snapshot(t, dir); after != before && after != restored {
			t.Errorf("%s: the refusal changed the directory:\n%s\n--- was:\n%s", name, after, before)
		}
	}

	// Neither file, in a directory that is not there: nothing can be
	// created, and nothing is.
	dir := t.TempDir()
	if _, _, err := openLinkCA(filepath.Join(dir, "missing", "ca.crt"), filepath.Join(dir, "missing", "ca.key")); err == nil || !strings.Contains(err.Error(), "none existed, and creating one failed") {
		t.Errorf("a directory that is not there: %v", err)
	}
	if got := snapshot(t, dir); strings.Contains(got, "missing") {
		t.Errorf("something was created: %s", got)
	}
	// A path through a file: whether anything is there cannot be told.
	put(dir, "file", []byte("x"), 0o600)
	if _, _, err := openLinkCA(filepath.Join(dir, "file", "ca.crt"), filepath.Join(dir, "ca.key")); err == nil || !strings.Contains(err.Error(), "cannot tell whether") {
		t.Errorf("a path through a file: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "ca.key")); err == nil {
		t.Error("a key was created beside a certificate path that could not be looked at")
	}
}

// TestRunServesTheAgentLink starts the hub as the binary does and connects
// as an agent would: the hub creates its CA, serves the link with a
// certificate of it, lets in the agent of an active binding, counts what it
// refuses, and loads the same CA at its next start.
func TestRunServesTheAgentLink(t *testing.T) {
	dir := t.TempDir()
	db, cert, key := filepath.Join(dir, "minosd.db"), filepath.Join(dir, "link-ca.crt"), filepath.Join(dir, "link-ca.key")
	fingerprint := regexp.MustCompile(`"fingerprint":"([0-9a-f]{64})"`)

	start := func() (linkAddr, ops string, logs *lockedBuffer, stop func()) {
		listeners, addrs := bound(t)
		linkAddr, ops = listeners.Link.Addr().String(), listeners.Ops.Addr().String()
		cfg, err := LoadConfig(append(addrs,
			"--store-path", db,
			"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
			"--link-public-address", "hub.example.test:8443", "--link-ca-cert-file", cert, "--link-ca-key-file", key,
			"--drain-delay", "0s", "--shutdown-grace", "2s", "--log-level", "debug",
		), noEnv, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Listeners = listeners
		logs = &lockedBuffer{}
		ctx, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		go func() { ended <- Run(ctx, cfg, "v0.0.0-test", logs) }()
		// The link's listener is the test's own, bound before the hub
		// started: the hub serves it once it says so.
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(logs.String(), "the agent link listens") {
			select {
			case err := <-ended:
				cancel()
				t.Fatalf("the hub stopped before the link listened: %v; log:\n%s", err, logs)
			default:
			}
			if time.Now().After(deadline) {
				cancel()
				t.Fatalf("the link did not listen; log:\n%s", logs)
			}
			time.Sleep(10 * time.Millisecond)
		}
		// A connection that never speaks TLS: the hub counts a refused
		// handshake, which /metrics shows below.
		conn, err := net.DialTimeout("tcp", linkAddr, 5*time.Second)
		if err != nil {
			cancel()
			t.Fatalf("the link: %v", err)
		}
		_ = conn.Close()
		stop = func() {
			cancel()
			select {
			case err := <-ended:
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the hub did not stop; log:\n%s", logs)
			}
		}
		return linkAddr, ops, logs, stop
	}

	linkAddr, ops, logs, stop := start()
	if !strings.Contains(logs.String(), "a new link CA was created") {
		t.Errorf("the first start does not say that it created the CA:\n%s", logs)
	}
	first := fingerprint.FindStringSubmatch(logs.String())
	if first == nil {
		t.Fatalf("the log does not name the CA's fingerprint:\n%s", logs)
	}

	// What an attach and a join will record, written beside the running
	// hub: a cluster with an active binding, and a certificate of it from
	// the hub's own CA.
	ca, err := pki.LoadCA(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	id := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	agentKey, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(agentKey, id.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	record := func(fn func(q store.Queries) error) {
		t.Helper()
		if err := st.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	record(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", AttachmentState: "attached"}); err != nil {
			return err
		}
		if err := q.InsertLinkBinding(ctx, string(id.Binding), "cl-1", 1); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, string(id.Binding))
		return err
	})

	client := func(certs ...tls.Certificate) *http.Client {
		tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool(), ServerName: "hub.example.test", Certificates: certs}}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr, Timeout: 10 * time.Second}
	}
	whoami := func(c *http.Client, addr string) (int, map[string]string, error) {
		resp, err := c.Get("https://" + addr + link.WhoAmIPath)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body, nil
	}
	agent := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: agentKey}
	if code, body, err := whoami(client(agent), linkAddr); err != nil || code != http.StatusOK || body["clusterId"] != "cl-1" || body["binding"] != string(id.Binding) {
		t.Fatalf("the agent of the active binding: %d %v, %v; log:\n%s", code, body, err, logs)
	}
	// A client without a certificate reaches the enrolment and nothing
	// else of the link.
	if code, body, err := whoami(client(), linkAddr); err != nil || code != http.StatusUnauthorized || body["refused"] != "certificate" || len(body) != 1 {
		t.Errorf("a client without a certificate: %d %v, %v; want 401 refused certificate", code, body, err)
	}
	// The same process runs the API, so the link also serves the attach
	// to such a client: the link CA as its file holds it, and the attach
	// paths with the public address's own answers.
	get := func(path string) (int, []byte) {
		resp, err := client().Get("https://" + linkAddr + path)
		if err != nil {
			t.Fatalf("GET %s on the link: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if code, b := get(apiserver.LinkCAPath); code != http.StatusOK || !bytes.Equal(b, mustRead(t, cert)) {
		t.Errorf("the link CA on the link: %d, %d bytes; want the file's %d", code, len(b), len(mustRead(t, cert)))
	}
	if code, b := get("/attach/minosd_attach_" + strings.Repeat("A", 43)); code != http.StatusNotFound || !strings.Contains(string(b), attachRefusal) {
		t.Errorf("an unknown attach link on the link: %d %s", code, b)
	}
	if code, b := get(ScriptPath); code != http.StatusNotFound || !strings.Contains(string(b), "carries no minosctl") {
		t.Errorf("attach.sh on the link of a hub without minosctl: %d %s", code, b)
	}
	// An agent enrols through the running hub: a join token as the API
	// records one (its hash), a certificate request, and the certificate
	// that comes back is served.
	joinToken, joinTokenHash := auth.NewSecret(auth.JoinTokenPrefix)
	record(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-2", Name: "two", Etag: "e", AttachmentState: "pending"}); err != nil {
			return err
		}
		now := time.Now()
		return q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-1", ClusterID: "cl-2", SecretHash: joinTokenHash, State: "active",
			ExpiresAt: store.Micros(now.Add(time.Hour)), CreatedAt: store.Micros(now)})
	})
	enrolKey, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	enrolCSR, err := pki.NewAgentCSR(enrolKey, "cl-2")
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := linkv1alpha1connect.NewAgentEnrolmentClient(client(), "https://"+linkAddr).Enrol(ctx,
		connect.NewRequest(&linkv1alpha1.EnrolRequest{JoinToken: joinToken, CertificateRequest: enrolCSR}))
	if err != nil {
		t.Fatalf("the enrolment through the running hub: %v; log:\n%s", err, logs)
	}
	newcomer := tls.Certificate{Certificate: [][]byte{enrolled.Msg.GetCertificate()}, PrivateKey: enrolKey}
	if code, body, err := whoami(client(newcomer), linkAddr); err != nil || code != http.StatusOK || body["clusterId"] != "cl-2" {
		t.Errorf("the enrolled agent: %d %v, %v", code, body, err)
	}
	hello, err := linkv1alpha1connect.NewAgentLinkClient(client(newcomer), "https://"+linkAddr).Hello(ctx,
		connect.NewRequest(&linkv1alpha1.HelloRequest{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}))
	if err != nil || hello.Msg.GetSession().GetEpoch() != 1 {
		t.Errorf("the enrolled agent's Hello: %v, %v; want a session with epoch 1", hello, err)
	}
	// The hub runs the API beside the link (--role all): the link is told
	// of apply requests, and its session says that it takes waits.
	if s := hello.Msg.GetSession(); !s.GetApplyRequests() || !s.GetApplyWait() {
		t.Errorf("the session of a hub with the API beside the link: %v; want apply requests and waits", s)
	}
	// And Run gives the link the hooks of agent updates and upgrade
	// requests: the session says it takes both.
	if s := hello.Msg.GetSession(); !s.GetAgentUpdates() || !s.GetUpgradeRequests() {
		t.Errorf("the session of the hub: %v; want agent updates and upgrade requests", s)
	}
	// It publishes a snapshot: the publication's turn reaches /metrics.
	if resp, err := linkv1alpha1connect.NewAgentLinkClient(client(newcomer), "https://"+linkAddr).SnapshotChunk(ctx,
		connect.NewRequest(&linkv1alpha1.SnapshotChunkRequest{Epoch: hello.Msg.GetSession().GetEpoch(), Stream: "s1", Snapshot: "snap-1",
			AsOf: 1, KeyGeneration: "k1", Index: 1, Count: 1})); err != nil || resp.Msg.GetChunkAck() == nil {
		t.Errorf("the enrolled agent's snapshot: %v, %v; log:\n%s", resp, err, logs)
	}
	if strings.Contains(logs.String(), joinToken) || strings.Contains(logs.String(), joinTokenHash) {
		t.Error("the join token is in the hub's log")
	}
	record(func(q store.Queries) error {
		_, err := q.RevokeLinkBindings(ctx, "cl-1", 2)
		return err
	})
	if code, body, err := whoami(client(agent), linkAddr); err != nil || code != http.StatusForbidden || body["refused"] != "revoked" {
		t.Errorf("after detach: %d %v, %v", code, body, err)
	}

	// The refusals are on /metrics, each reason from the start.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + ops + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		missing := ""
		// The start made a connection that never spoke TLS: a failed
		// handshake, so at least one.
		if !regexp.MustCompile(`minosd_link_refused_total\{reason="handshake"\} [1-9]`).Match(b) {
			missing = "a refused handshake"
		}
		for _, want := range []string{
			`minosd_link_refused_total{reason="revoked"} 1`,
			`minosd_link_refused_total{reason="unknown"} 0`,
			`minosd_link_refused_total{reason="certificate"} 1`,
			`minosd_link_refused_total{reason="unavailable"} 0`,
			`minosd_link_refused_total{reason="join"} 0`,
			`minosd_link_refused_total{reason="request"} 0`,
			`minosd_link_refused_total{reason="busy"} 0`,
			`minosd_link_refused_total{reason="overload"} 0`,
			// The one snapshot published above, once in each.
			`minosd_link_publication_gate_wait_seconds_count 1`,
			`minosd_link_publication_gate_held_seconds_count 1`,
		} {
			if !bytes.Contains(b, []byte(want)) {
				missing = want
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/metrics lacks %s", missing)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The API and the health endpoints are not on the link, whoever asks.
	for _, path := range []string{"/api/v1alpha1/clusters", "/healthz", "/metrics", "/"} {
		resp, err := client(agent).Get("https://" + linkAddr + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s on the link for a revoked binding: %d", path, resp.StatusCode)
		}
	}
	stop()

	// Nothing of the CA key or of a certificate is in the log.
	keyPEM, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	all := logs.String()
	for what, secret := range map[string]string{
		"the key file's text":     strings.TrimSpace(string(keyPEM)),
		"the key's encoding":      strings.Split(string(keyPEM), "\n")[1],
		"a binding":               string(id.Binding),
		"an encoded certificate":  "MII",
		"the key's bytes, quoted": string(block.Bytes[:8]),
	} {
		if strings.Contains(all, secret) {
			t.Errorf("the log holds %s", what)
		}
	}

	// A start without the two files refuses and makes no new CA; with them
	// back, the hub starts again.
	for _, path := range []string{cert, key} {
		if err := os.Rename(path, path+".away"); err != nil {
			t.Fatal(err)
		}
	}
	lostListeners, lostAddrs := bound(t)
	lostCfg, err := LoadConfig(append(lostAddrs,
		"--store-path", db,
		"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443", "--link-ca-cert-file", cert, "--link-ca-key-file", key,
	), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	lostCfg.Listeners = lostListeners
	lostCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err = Run(lostCtx, lostCfg, "v0.0.0-test", io.Discard)
	cancel()
	if err == nil || !strings.Contains(err.Error(), "neither file exists") || !strings.Contains(err.Error(), first[1]) {
		t.Errorf("a start without the CA files: %v", err)
	}
	for _, path := range []string{cert, key} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("the refused start created %s", filepath.Base(path))
		}
		if err := os.Rename(path+".away", path); err != nil {
			t.Fatal(err)
		}
	}

	// The second start loads the CA it made: the same fingerprint, the old
	// pin still good, the files as they were.
	certPEM, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	linkAddr, _, logs, stop = start()
	defer stop()
	second := fingerprint.FindStringSubmatch(logs.String())
	if second == nil || second[1] != first[1] || strings.Contains(logs.String(), "a new link CA was created") || !strings.Contains(logs.String(), "the link CA was loaded") {
		t.Errorf("the second start did not load the CA of the first:\n%s", logs)
	}
	if code, body, err := whoami(client(agent), linkAddr); err != nil || code != http.StatusForbidden || body["refused"] != "revoked" {
		t.Errorf("the detached agent after a restart: %d %v, %v", code, body, err)
	}
	for path, was := range map[string][]byte{cert: certPEM, key: keyPEM} {
		if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, was) {
			t.Errorf("%s changed at the second start: %v", filepath.Base(path), err)
		}
	}
}
