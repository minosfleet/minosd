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

// dirNames are the names the agent's directory may hold, as the ADRs list
// them: the identity, a pinned key's renewal while one waits, and the
// temporary files of a write in progress (a dot, the name, a dash and
// digits). A name added later is one more line here.
var dirNames = []func(string) bool{
	func(n string) bool { return n == "link-identity.pem" },
	func(n string) bool { return n == "link-renewal.pem" },
	tempOf(".link-identity-"),
	tempOf(".link-renewal-"),
}

// tempOf matches a temporary file of the prefix: the prefix and digits.
func tempOf(prefix string) func(string) bool {
	return func(n string) bool {
		rest, ok := strings.CutPrefix(n, prefix)
		return ok && rest != "" && strings.Trim(rest, "0123456789") == ""
	}
}

// onlyListed fails for any name of the listing that dirNames do not hold.
func onlyListed(t *testing.T, at string, got []string) {
	t.Helper()
	for _, e := range got {
		name, _, _ := strings.Cut(e, " ")
		if !slices.ContainsFunc(dirNames, func(ok func(string) bool) bool { return ok(name) }) {
			t.Errorf("%s: the directory holds %s, which is not one of its listed names", at, e)
		}
	}
}

// aRenewal is a next key and its request, as the link client keeps one.
func aRenewal(t *testing.T) *linkclient.Pending {
	t.Helper()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	return &linkclient.Pending{Key: key, Request: csr}
}

// The agent's directory holds what the ADRs list and nothing else, read
// at each step of what the form and the link client do there: Open, which
// removes the temporary files a write that ended midway left and nothing
// else; the key derived, the names read, nothing kept; the identity kept
// twice; a renewal of the pinned key kept, refused a second time, read
// back and cleared. The derived key is in no file at any step.
func TestTheDirectoryHoldsOnlyTheIdentity(t *testing.T) {
	dir := stateDir(t)
	for _, name := range []string{".link-identity-123", ".link-renewal-4567", "kept-by-another"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("left"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f, err := New(newMachine(t, controlPlane(t, bundle(t), config.TalosVersion1_15), "cp-1"), "cl-1", dir)
	if err != nil {
		t.Fatal(err)
	}
	own, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := listing(t, dir), []string{"kept-by-another -rw-------"}; !slices.Equal(got, want) {
		t.Fatalf("after Open the directory holds %v, want %v: the temporary files gone, the other file kept", got, want)
	}
	if err := os.Remove(filepath.Join(dir, "kept-by-another")); err != nil {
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
	step := func(at string, want ...string) {
		t.Helper()
		got := listing(t, dir)
		onlyListed(t, at, got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the directory holds %v, want %v", at, got, want)
		}
	}
	step("with an identity", "link-identity.pem -rw-------")
	back, err := own.Identity().Load(ctx)
	if err != nil || !bytes.Equal(back.Certificate, second.Certificate) {
		t.Errorf("the identity read back: %v", err)
	}
	pending, ok := own.Identity().(linkclient.PendingStore)
	if !ok {
		t.Fatal("the identity keeps no renewal")
	}
	renewal := aRenewal(t)
	if err := pending.SavePending(ctx, renewal); err != nil {
		t.Fatal(err)
	}
	step("while a renewal waits", "link-identity.pem -rw-------", "link-renewal.pem -rw-------")
	if err := pending.SavePending(ctx, aRenewal(t)); !errors.Is(err, linkclient.ErrPendingExists) {
		t.Errorf("a second renewal: %v, want ErrPendingExists", err)
	}
	step("after a second renewal was refused", "link-identity.pem -rw-------", "link-renewal.pem -rw-------")
	kept, err := pending.LoadPending(ctx)
	if err != nil || kept == nil || !bytes.Equal(kept.Request, renewal.Request) {
		t.Errorf("the renewal read back: %v", err)
	}
	if err := pending.ClearPending(ctx); err != nil {
		t.Fatal(err)
	}
	step("after the renewal was answered", "link-identity.pem -rw-------")
	if g, _ := own.Going(ctx); g {
		t.Error("the form says it is going")
	}
}

// A refused directory is not swept: a temporary file of the store left in
// a directory the form refuses is still there after the refusal. Three
// refusals: a directory others may enter, which the store would refuse
// too; and two the store alone would take and sweep, a directory of mode
// 0500 and one of another user than the agent's.
func TestARefusedDirectoryIsNotSwept(t *testing.T) {
	defer func() { geteuid = os.Geteuid }()
	for name, c := range map[string]struct {
		mode    os.FileMode
		foreign bool
		want    error
	}{
		"open to its group": {0o750, false, ErrDirMode},
		"read only by mode": {0o500, false, ErrDirMode},
		"of another user":   {0o700, true, ErrDirForeign},
	} {
		dir := stateDir(t)
		left := filepath.Join(dir, ".link-identity-123")
		if err := os.WriteFile(left, []byte("left"), 0o600); err != nil || os.Chmod(dir, c.mode) != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		geteuid = os.Geteuid
		if c.foreign {
			geteuid = func() int { return os.Geteuid() + 1 }
		}
		f, _ := New(failingMachine{}, "cl-1", dir)
		if _, err := f.Open(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if _, err := os.Lstat(left); err != nil {
			t.Errorf("%s: the refusal swept the directory: %v", name, err)
		}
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

// A full disk leaves no half-written file: the identity and then a renewal
// are written in a child process whose files may not grow past 64 bytes
// (RLIMIT_FSIZE); both writes fail, the identity kept before stays as it
// was, and the directory holds nothing else: no renewal, no temporary
// file. A failed sync of the directory is the link client's own test
// (renewal_test.go): it cannot be brought about from here.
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
		if err := own.Identity().(linkclient.PendingStore).SavePending(context.Background(), aRenewal(t)); err == nil {
			t.Fatal("a renewal was kept past the file size limit")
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
