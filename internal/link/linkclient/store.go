package linkclient

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// MemoryStore keeps the identity in memory: for tests, and for an agent
// that is told to keep nothing.
type MemoryStore struct {
	mu sync.Mutex
	id *Identity
}

// Load implements IdentityStore.
func (m *MemoryStore) Load(context.Context) (*Identity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id == nil {
		return nil, nil
	}
	cp := *m.id
	return &cp, nil
}

// Save implements IdentityStore.
func (m *MemoryStore) Save(_ context.Context, id *Identity) error {
	if id == nil || id.Key == nil || len(id.Certificate) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *id
	m.id = &cp
	return nil
}

// FileStore keeps the key and the certificate in one file in a directory
// that only the agent's user can enter. No error of it quotes the file.
type FileStore struct{ dir string }

const (
	identityFile     = "link-identity.pem"
	maxIdentityBytes = 32 << 10
)

var (
	errStoreRead  = errors.New("linkclient: the stored identity cannot be read")
	errStoreForm  = errors.New("linkclient: the stored identity is not in the expected form")
	errStoreMode  = errors.New("linkclient: the stored identity must be a regular file of the agent's own user with mode 0600 or stricter")
	errStoreWrite = errors.New("linkclient: the state directory cannot be written")
	// errStoreSync: the new file is in place and the directory could not be
	// synced. It is not "not saved": the file loads at the next start,
	// unless a power loss undoes the rename first.
	errStoreSync = errors.New("linkclient: the identity was written to the state directory, whose sync failed: it is in place and loads at the next start, unless a power loss undoes it")
)

// NewFileStore returns a store in dir, which is created with mode 0700 if
// it does not exist. A directory that others can enter is refused.
func NewFileStore(dir string) (*FileStore, error) {
	if dir == "" {
		return nil, errors.New("linkclient: a state directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.New("linkclient: the state directory cannot be made")
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("linkclient: the state directory must be a directory with mode 0700 or stricter")
	}
	return &FileStore{dir: dir}, nil
}

// Load implements IdentityStore.
func (s *FileStore) Load(context.Context) (*Identity, error) {
	path := filepath.Join(s.dir, identityFile)
	li, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errStoreRead
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errStoreRead
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !li.Mode().IsRegular() || !os.SameFile(li, fi) || fi.Mode().Perm()&0o077 != 0 || !ownedByAgent(fi) {
		return nil, errStoreMode
	}
	data, err := io.ReadAll(io.LimitReader(f, maxIdentityBytes+1))
	if err != nil || len(data) > maxIdentityBytes {
		return nil, errStoreRead
	}
	// No error below wraps a parser's: it may quote what it read.
	keyBlock, rest := pem.Decode(data)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		return nil, errStoreForm
	}
	certBlock, rest := pem.Decode(rest)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errStoreForm
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, errStoreForm
	}
	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errStoreForm
	}
	return &Identity{Key: key, Certificate: certBlock.Bytes}, nil
}

// Save implements IdentityStore: it writes a new file and renames it over
// the old one, so that the key and the certificate change together or not
// at all.
func (s *FileStore) Save(_ context.Context, id *Identity) error {
	if id == nil || id.Key == nil || len(id.Certificate) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(id.Key)
	if err != nil {
		return errors.New("linkclient: the key cannot be encoded")
	}
	var buf bytes.Buffer
	if pem.Encode(&buf, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}) != nil ||
		pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: id.Certificate}) != nil {
		return errors.New("linkclient: the identity cannot be encoded")
	}
	tmp, err := os.CreateTemp(s.dir, ".link-identity-*")
	if err != nil {
		return errStoreWrite
	}
	defer os.Remove(tmp.Name())
	if tmp.Chmod(0o600) != nil {
		tmp.Close()
		return errStoreWrite
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return errStoreWrite
	}
	if tmp.Sync() != nil || tmp.Close() != nil {
		return errStoreWrite
	}
	if os.Rename(tmp.Name(), filepath.Join(s.dir, identityFile)) != nil {
		return errStoreWrite
	}
	// The rename is in the directory: without a sync of it, a power loss
	// can bring the old file back after the hub has already replaced the
	// certificate, or lose a new identity whose join token is spent. When
	// the sync fails the new file is in place all the same, and the error
	// says that, not "not saved".
	if syncDir(s.dir) != nil {
		return errStoreSync
	}
	return nil
}

// syncDir is replaced by a test, to see that Save calls it and reports its
// failure.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return errStoreSync
	}
	defer d.Close()
	if d.Sync() != nil {
		return errStoreSync
	}
	return nil
}
