//go:build unix

package talos

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"golang.org/x/sys/unix"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// stateDir is a directory as the agent's document makes it: mode 0700, of
// the agent's user.
func stateDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// listing is what a directory holds: each name with its mode.
func listing(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e.Name()+" "+fi.Mode().String())
	}
	return out
}

// anIdentity is a key and a certificate of a hub's CA made by the test.
func anIdentity(t *testing.T) *linkclient.Identity {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()})
	if err != nil {
		t.Fatal(err)
	}
	return &linkclient.Identity{Key: key, Certificate: der}
}

// The agent's directory holds what the ADRs list and nothing else: after
// everything the form does (the key derived, the names read, the identity
// kept twice) it holds the identity's one file, mode 0600, and the derived
// key is in no file. Before the identity is kept, the directory stays
// empty.
func TestTheDirectoryHoldsOnlyTheIdentity(t *testing.T) {
	dir := stateDir(t)
	f, err := New(newMachine(t, controlPlane(t, bundle(t), config.TalosVersion1_15), "cp-1"), "cl-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := own.DigestKey().Key(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Self(); err != nil || f.ClusterCA() == nil {
		t.Fatal(err)
	}
	if err := own.Identity().Writable(ctx); err != nil {
		t.Fatal(err)
	}
	if got := listing(t, dir); len(got) != 0 {
		t.Fatalf("before an identity is kept the directory holds %v", got)
	}
	first, second := anIdentity(t), anIdentity(t)
	for _, id := range []*linkclient.Identity{first, second} {
		if err := own.Identity().Save(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := own.DigestKey().Key(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := listing(t, dir), []string{"link-identity.pem -rw-------"}; !slices.Equal(got, want) {
		t.Errorf("the directory holds %v, want %v", got, want)
	}
	back, err := own.Identity().Load(ctx)
	if err != nil || !bytes.Equal(back.Certificate, second.Certificate) {
		t.Errorf("the identity read back: %v", err)
	}
	if g, _ := own.Going(ctx); g {
		t.Error("the form says it is going")
	}
}

// A directory that is not as the document makes it is refused in words,
// with neither its path nor a file named, and nothing in it is changed.
func TestADirectoryNotAsMadeIsRefusedInWords(t *testing.T) {
	m := newMachine(t, controlPlane(t, bundle(t), config.TalosVersion1_15), "cp-1")
	cases := map[string]struct {
		make func(t *testing.T) string
		want error
	}{
		"missing":          {func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }, ErrDirMissing},
		"relative":         {func(*testing.T) string { return "state" }, ErrDirNotAbsolute},
		"a trailing slash": {func(t *testing.T) string { return stateDir(t) + "/" }, ErrDirNotClean},
		"a doubled slash":  {func(t *testing.T) string { d := stateDir(t); return filepath.Dir(d) + "//" + filepath.Base(d) }, ErrDirNotClean},
		"a dot part":       {func(t *testing.T) string { d := stateDir(t); return filepath.Dir(d) + "/./" + filepath.Base(d) }, ErrDirNotClean},
		"a file": {func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}, ErrDirNotDir},
		"a link": {func(t *testing.T) string {
			p := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(stateDir(t), p); err != nil {
				t.Fatal(err)
			}
			return p
		}, ErrDirNotDir},
		"open to others": {func(t *testing.T) string {
			d := stateDir(t)
			if err := os.Chmod(d, 0o750); err != nil {
				t.Fatal(err)
			}
			return d
		}, ErrDirMode},
		"read only by its mode": {func(t *testing.T) string {
			d := stateDir(t)
			if err := os.Chmod(d, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
			return d
		}, ErrDirMode},
	}
	for name, c := range cases {
		dir := c.make(t)
		var before []string
		if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
			before = listing(t, dir)
		}
		f, _ := New(m, "cl-1", dir)
		_, err := f.Open()
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if (filepath.IsAbs(dir) && strings.Contains(err.Error(), dir)) || strings.Contains(err.Error(), "link-identity") {
			t.Errorf("%s: the error names a path: %v", name, err)
		}
		if fi, err := os.Lstat(dir); err == nil && fi.IsDir() {
			if after := listing(t, dir); !slices.Equal(before, after) {
				t.Errorf("%s: the refusal changed the directory: %v", name, after)
			}
		} else if name == "missing" && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the refusal made the directory", name)
		}
	}
}

// What the test cannot bring about without privileges: a directory of
// another user, a process of two users, and a read-only file system. The system's answers are
// replaced; their own adapters are the system's calls, tried for real
// above (an absent directory) and below as root.
func TestADirectoryOfAnotherUserOrReadOnlyIsRefused(t *testing.T) {
	dir := stateDir(t)
	f, _ := New(failingMachine{}, "cl-1", dir)
	geteuid = func() int { return os.Geteuid() + 1 }
	_, err := f.Open()
	geteuid = os.Geteuid
	if !errors.Is(err, ErrDirForeign) {
		t.Errorf("another user's directory: %v", err)
	}
	// A process whose real user is not its effective one: access(2) would
	// answer for the real one, so the directory is not judged.
	getuid = func() int { return os.Getuid() + 1 }
	_, err = f.Open()
	getuid = os.Getuid
	if !errors.Is(err, ErrDirUsers) {
		t.Errorf("real and effective users differ: %v", err)
	}
	for errno, want := range map[unix.Errno]error{unix.EROFS: ErrDirReadOnly, unix.EACCES: ErrDirNoWrite, unix.EIO: ErrDirUnknown} {
		access = func(string, uint32) error { return errno }
		_, err := f.Open()
		access = unix.Access
		if !errors.Is(err, want) {
			t.Errorf("access answers %v: %v, want %v", errno, err, want)
		}
	}
	// The same refusals through Writable, asked before a first identity.
	own, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	access = func(string, uint32) error { return unix.EROFS }
	err = own.Identity().Writable(context.Background())
	access = unix.Access
	if !errors.Is(err, ErrDirReadOnly) {
		t.Errorf("Writable on a read-only file system: %v", err)
	}
	if got := listing(t, dir); len(got) != 0 {
		t.Errorf("the refusals left %v", got)
	}
	// As root a directory of another user is made for real.
	if os.Geteuid() != 0 {
		t.Log("not root: the real chown of the directory is tried on Linux as root only")
		return
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Open(); !errors.Is(err, ErrDirForeign) {
		t.Errorf("a directory of uid 65534, as root: %v", err)
	}
}

// A full disk leaves no half-written file: the identity is written in a
// child process whose files may not grow past 64 bytes (RLIMIT_FSIZE); the
// write fails, the identity kept before stays as it was, and the
// directory holds nothing else.
func TestAFullDirectoryLeavesNoHalfWrittenFile(t *testing.T) {
	if dir := os.Getenv("MINOSD_FORM_FULL_DIR"); dir != "" {
		lim := unix.Rlimit{Cur: 64, Max: 64}
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &lim); err != nil {
			t.Fatal(err)
		}
		f, _ := New(failingMachine{}, "cl-1", dir)
		own, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if err := own.Identity().Save(context.Background(), anIdentity(t)); err == nil {
			t.Fatal("an identity was kept past the file size limit")
		}
		return
	}
	dir := stateDir(t)
	f, _ := New(failingMachine{}, "cl-1", dir)
	own, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	kept := anIdentity(t)
	if err := own.Identity().Save(context.Background(), kept); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "link-identity.pem"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAFullDirectoryLeavesNoHalfWrittenFile$")
	cmd.Env = append(os.Environ(), "MINOSD_FORM_FULL_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the child: %v\n%s", err, out)
	}
	after, err := os.ReadFile(filepath.Join(dir, "link-identity.pem"))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("the identity kept before changed: %v", err)
	}
	if got, want := listing(t, dir), []string{"link-identity.pem -rw-------"}; !slices.Equal(got, want) {
		t.Errorf("after a full disk the directory holds %v, want %v", got, want)
	}
}
