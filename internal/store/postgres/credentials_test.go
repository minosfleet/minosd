package postgres

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fileWith writes content to a new file of mode 0600 and returns its path.
func fileWith(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// closedAddr is an address where nothing listens.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// TestAValueFileLosesOneLineEndAndNothingElse: a password may have spaces,
// a line end inside or at its end beyond the last; only the one line end an
// editor or echo leaves is taken off. An empty file, or one with a NUL, is
// refused, and no refusal repeats a byte of the file. Needs no server.
func TestAValueFileLosesOneLineEndAndNothingElse(t *testing.T) {
	const marker = "pw-marker-91b2e0"
	for content, want := range map[string]string{
		marker:                    marker,
		marker + "\n":             marker,
		marker + "\r\n":           marker,
		" " + marker + " \n":      " " + marker + " ",
		marker + "\n\n":           marker + "\n",
		marker + "\r\n\r\n":       marker + "\r\n",
		marker + "\r":             marker + "\r",
		"a b\tc '\\\" $" + marker: "a b\tc '\\\" $" + marker,
	} {
		got, err := readValueFile(fileWith(t, "password", content), "password")
		if err != nil || got != want {
			t.Errorf("%q: read %q, %v; want %q", content, got, err, want)
		}
	}
	for what, content := range map[string]string{
		"an empty file":            "",
		"a line end alone":         "\n",
		"a Windows line end alone": "\r\n",
		"a NUL byte":               marker + "\x00" + marker,
		"too large":                marker + strings.Repeat("x", maxValueFile),
	} {
		path := fileWith(t, "password", content)
		got, err := readValueFile(path, "password")
		if err == nil {
			t.Errorf("%s: read %d bytes, want a refusal", what, len(got))
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the refusal repeats the content: %v", what, err)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: the refusal does not name the file: %v", what, err)
		}
	}
	if _, err := readValueFile(filepath.Join(t.TempDir(), "missing"), "password"); err == nil {
		t.Error("a file that is not there was read")
	}
}

// TestThePasswordFileIsTheOnePassword: the password and the user of their
// own files reach the connection as they are, and a connection string that
// gives a password of its own (in its text or through a password file) is
// refused with a password file, saying so and repeating neither. Needs no
// server.
func TestThePasswordFileIsTheOnePassword(t *testing.T) {
	const marker, other = "pw-marker-3d8a77", "pw-other-5c0e19"
	password := "it's a \\ pass word " + marker
	cfg, err := connConfig("host=db.example.test,db2.example.test port=5432 dbname=minosd user=from-string sslmode=verify-full",
		credentials{password: &password, user: "minosd_hub"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Password != password || cfg.User != "minosd_hub" {
		t.Errorf("the connection has the password %q and the user %q", cfg.Password, cfg.User)
	}
	if len(cfg.Fallbacks) == 0 {
		t.Error("two hosts gave no fallback: the test does not see what it means to")
	}
	// The string's own text is not where the password went.
	if strings.Contains(cfg.ConnString(), marker) {
		t.Error("the password was put into the connection string")
	}

	pgpass := fileWith(t, "pgpass", "*:*:*:*:"+other+"\n")
	for what, dsn := range map[string]string{
		"password= in pairs":    "host=127.0.0.1 dbname=minosd user=minosd password=" + other,
		"a password in the URL": "postgres://minosd:" + other + "@127.0.0.1/minosd",
		"passfile= in pairs":    "host=127.0.0.1 dbname=minosd user=minosd passfile=" + pgpass,
		"a passfile in the URL": "postgres://minosd@127.0.0.1/minosd?passfile=" + url.QueryEscape(pgpass),
	} {
		_, err := connConfig(dsn, credentials{password: &password})
		if err == nil {
			t.Errorf("%s: a second password was taken", what)
			continue
		}
		if !strings.Contains(err.Error(), "already gives a password") {
			t.Errorf("%s: the refusal does not say why: %v", what, err)
		}
		if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), other) {
			t.Errorf("%s: the refusal repeats a password: %v", what, err)
		}
	}
	// PGPASSFILE names a password file too.
	t.Setenv("PGPASSFILE", pgpass)
	if _, err := connConfig("host=127.0.0.1 dbname=minosd user=minosd", credentials{password: &password}); err == nil {
		t.Error("a password from PGPASSFILE was taken beside the password file")
	}
	// Without a password file, the string's own password stands.
	if cfg, err := connConfig("host=127.0.0.1 dbname=minosd user=minosd password="+other, credentials{}); err != nil || cfg.Password != other {
		t.Errorf("the string's own password: %v", err)
	}
}

// TestOpenFilesNeverRepeatsAValue: whatever fails, a password or user file's
// value is in no error. Needs no server: the string names a port where none
// listens.
func TestOpenFilesNeverRepeatsAValue(t *testing.T) {
	const marker = "pw-marker-77c1a4"
	addr := closedAddr(t)
	dsn := fileWith(t, "dsn", "host=127.0.0.1 port="+strings.Split(addr, ":")[1]+" dbname=minosd sslmode=disable connect_timeout=2\n")
	for what, f := range map[string]Files{
		"a server that does not answer": {DSN: dsn, Password: fileWith(t, "password", marker+"\n"), User: fileWith(t, "user", "u-"+marker+"\n")},
		"an empty password file":        {DSN: dsn, Password: fileWith(t, "password", "")},
		"an empty user file":            {DSN: dsn, User: fileWith(t, "user", "\n")},
		"a missing password file":       {DSN: dsn, Password: filepath.Join(t.TempDir(), "missing")},
		"a string with a password too": {DSN: fileWith(t, "dsn2", "postgres://minosd:"+marker+"@"+addr+"/minosd?sslmode=disable"),
			Password: fileWith(t, "password", marker)},
	} {
		s, err := OpenFiles(context.Background(), f)
		if err == nil {
			_ = s.Close()
			t.Errorf("%s: the store opened", what)
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the refusal repeats a value: %v", what, err)
		}
	}
}

// TestTheHubSignsInWithItsFiles: against the server of the tests, a
// connection string without a user or a password, and those two in files
// with a line end, open the store; a wrong password is refused without
// being repeated.
func TestTheHubSignsInWithItsFiles(t *testing.T) {
	u, err := url.Parse(testServer(t).database(t))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	user := u.User.Username()
	u.User = nil
	dsn := fileWith(t, "dsn", u.String()+"\n")
	s, err := OpenFiles(context.Background(), Files{DSN: dsn, Password: fileWith(t, "password", password+"\n"), User: fileWith(t, "user", user+"\r\n")})
	if err != nil {
		t.Fatalf("with the user and the password in files: %v", err)
	}
	_ = s.Close()

	const wrong = "pw-wrong-0f4c2b"
	s, err = OpenFiles(context.Background(), Files{DSN: dsn, Password: fileWith(t, "password", wrong), User: fileWith(t, "user", user)})
	if err == nil {
		_ = s.Close()
		t.Fatal("a wrong password opened the store")
	}
	if strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), password) {
		t.Errorf("the refusal repeats a password: %v", err)
	}
}

// TestAServerThatSaysNothingEndsTheOpening: a server that takes the
// connection and never answers does not hold the opening for ever: it fails
// with a reason, and the hub is started again by what runs it. Needs no
// server.
func TestAServerThatSaysNothingEndsTheOpening(t *testing.T) {
	wait := firstAnswer
	firstAnswer = 200 * time.Millisecond
	t.Cleanup(func() { firstAnswer = wait })
	silent, err := net.Listen("tcp", "127.0.0.1:0") // never accepted: the system takes the connection
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	_, port, _ := net.SplitHostPort(silent.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Open(ctx, "host=127.0.0.1 port="+port+" dbname=minosd user=minosd sslmode=disable")
	if err == nil {
		_ = s.Close()
		t.Fatal("the store opened without a server")
	}
	if ctx.Err() != nil || !strings.Contains(err.Error(), "could not connect to the database") {
		t.Errorf("the opening waited for its caller to give up: %v", err)
	}
}
