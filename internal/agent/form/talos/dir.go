package talos

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The directory's failures, in words. None names the path or a file in it.
var (
	ErrDirNotAbsolute = errors.New("talos form: --state-dir must be an absolute path")
	ErrDirNotClean    = errors.New("talos form: --state-dir must be written plainly: no trailing slash, no doubled slash, no . or .. part")
	ErrDirUsers       = errors.New("talos form: the agent runs with a real user other than its effective one, so whether it may write its directory cannot be told")
	ErrDirMissing     = errors.New("talos form: the agent's directory is missing: the volume of its document is not mounted there")
	ErrDirNotDir      = errors.New("talos form: the agent's directory is not a directory, or is a link")
	ErrDirForeign     = errors.New("talos form: the agent's directory belongs to another user than the agent's")
	ErrDirMode        = errors.New("talos form: the agent's directory must have mode 0700")
	ErrDirReadOnly    = errors.New("talos form: the agent's directory is on a read-only file system")
	ErrDirNoWrite     = errors.New("talos form: the agent's directory cannot be written by the agent")
	ErrDirUnknown     = errors.New("talos form: the agent's directory cannot be checked")
)

// geteuid and getuid are the system's, as the directory's check asks
// them; a test replaces them to show a directory of another user, and a
// process whose real and effective users differ.
var (
	geteuid = os.Geteuid
	getuid  = os.Getuid
)

// checkDir holds the agent's directory to what its document makes: an
// absolute path, a directory and not a link, of the agent's own user, mode
// 0700, on a file system the agent can write. It writes nothing: whether a
// write would pass is asked of the system (access(2)), which also says a
// read-only file system. A full disk is not seen here; the store's writes
// then fail and leave no file (linkclient.FileStore).
func checkDir(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return ErrDirNotAbsolute
	}
	if filepath.Clean(dir) != dir {
		return ErrDirNotClean
	}
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrDirMissing
	case err != nil:
		return ErrDirUnknown
	case !fi.IsDir():
		return ErrDirNotDir
	}
	uid, ok := ownerOf(fi)
	if !ok {
		return ErrDirUnknown
	}
	euid := geteuid()
	if euid < 0 || uid != uint64(euid) {
		return ErrDirForeign
	}
	// access(2) asks by the real user, the owner was compared with the
	// effective one: the two are held to be one. (faccessat with
	// AT_EACCESS would ask by the effective user, but where the kernel or
	// a seccomp profile refuses faccessat2, x/sys answers it from the mode
	// bits alone and no longer sees a read-only file system.)
	if getuid() != euid {
		return ErrDirUsers
	}
	if fi.Mode().Perm() != 0o700 {
		return ErrDirMode
	}
	return writable(dir)
}

// The directory holds, exactly, what the link client's FileStore keeps
// there, and nothing of the form itself:
//
//   - link-identity.pem: the agent's key and certificate for the hub;
//   - link-renewal.pem: the next key and its request, from before a
//     renewal of the pinned key is first sent until its answer is kept;
//   - .link-identity-NNN and .link-renewal-NNN: the temporary file of a
//     write in progress, renamed or removed when it ends; one that a
//     process ending midway left is removed at the next Open.
//
// The digest key is in none of them: it is derived at each use.

// Open checks the agent's directory and returns what the agent keeps of
// its own: its identity for the hub in the directory, its digest key
// derived and kept nowhere. Only once the directory passes the check, the
// temporary files of a write that ended midway are removed (the store's
// sweep); nothing is written, and nothing else is touched.
func (f *Form) Open() (form.Own, error) {
	if err := checkDir(f.dir); err != nil {
		return nil, err
	}
	// The directory is there: NewFileStore makes none.
	store, err := linkclient.NewFileStore(f.dir)
	if err != nil {
		return nil, err
	}
	return &Own{identity: &identity{FileStore: store, dir: f.dir}, key: keyStore{f: f}}, nil
}

// Own is the agent's directory and its derived key.
type Own struct {
	identity *identity
	key      keyStore
}

var _ form.Own = (*Own)(nil)

// The identity also keeps a pinned key's renewal: the link client of an
// agent whose key the hub pins asks for it (linkclient.Config.KeyPinned).
var _ linkclient.PendingStore = (*identity)(nil)

// Identity is the agent's identity for the hub, in its directory.
func (o *Own) Identity() form.Identity { return o.identity }

// DigestKey is the derived digest key.
func (o *Own) DigestKey() observe.KeyStore { return o.key }

// Going is false: nothing in the cluster says that this container is
// being removed for good. Detach says it to the owner.
func (o *Own) Going(context.Context) (bool, error) { return false, nil }

// identity is the FileStore, and the check of its directory before a
// first identity is asked for. It keeps the renewals of the pinned key as
// well (linkclient.PendingStore).
type identity struct {
	*linkclient.FileStore
	dir string
}

// Writable says whether the directory can keep an identity, by the same
// check as Open; it writes nothing.
func (i *identity) Writable(context.Context) error { return checkDir(i.dir) }
