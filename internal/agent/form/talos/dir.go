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
	ErrDirMissing     = errors.New("talos form: the agent's directory is missing: the volume of its document is not mounted there")
	ErrDirNotDir      = errors.New("talos form: the agent's directory is not a directory, or is a link")
	ErrDirForeign     = errors.New("talos form: the agent's directory belongs to another user than the agent's")
	ErrDirMode        = errors.New("talos form: the agent's directory must have mode 0700")
	ErrDirReadOnly    = errors.New("talos form: the agent's directory is on a read-only file system")
	ErrDirNoWrite     = errors.New("talos form: the agent's directory cannot be written by the agent")
	ErrDirUnknown     = errors.New("talos form: the agent's directory cannot be checked")
)

// geteuid is the system's, as the directory's check asks it; a test
// replaces it to show a directory of another user.
var geteuid = os.Geteuid

// checkDir holds the agent's directory to what its document makes: an
// absolute path, a directory and not a link, of the agent's own user, mode
// 0700, on a file system the agent can write. It writes nothing: whether a
// write would pass is asked of the system (access(2)), which also says a
// read-only file system. A full disk is not seen here; the store's writes
// then fail and leave no file (linkclient.FileStore).
func checkDir(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return ErrDirNotAbsolute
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
	if euid := geteuid(); euid < 0 || uid != uint64(euid) {
		return ErrDirForeign
	}
	if fi.Mode().Perm() != 0o700 {
		return ErrDirMode
	}
	return writable(dir)
}

// Open checks the agent's directory and returns what the agent keeps of
// its own: its identity for the hub in the directory, its digest key
// derived and kept nowhere. Nothing is written.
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

// Identity is the agent's identity for the hub, in its directory.
func (o *Own) Identity() form.Identity { return o.identity }

// DigestKey is the derived digest key.
func (o *Own) DigestKey() observe.KeyStore { return o.key }

// Going is false: nothing in the cluster says that this container is
// being removed for good. Detach says it to the owner.
func (o *Own) Going(context.Context) (bool, error) { return false, nil }

// identity is the FileStore, and the check of its directory before a
// first identity is asked for.
type identity struct {
	*linkclient.FileStore
	dir string
}

// Writable says whether the directory can keep an identity, by the same
// check as Open; it writes nothing.
func (i *identity) Writable(context.Context) error { return checkDir(i.dir) }
