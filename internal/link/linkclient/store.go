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
	"strings"
	"sync"
)

// MemoryStore keeps the identity in memory: for tests, and for an agent
// that is told to keep nothing.
type MemoryStore struct {
	mu      sync.Mutex
	id      *Identity
	pending *Pending
	request []byte
}

// SaveRequest implements RequestStore.
func (m *MemoryStore) SaveRequest(_ context.Context, der []byte) error {
	if len(der) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.request = bytes.Clone(der)
	return nil
}

// RemoveRequest implements RequestStore.
func (m *MemoryStore) RemoveRequest(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.request = nil
	return nil
}

// Request returns the request kept for the owner to read, or nil.
func (m *MemoryStore) Request() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return bytes.Clone(m.request)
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

// LoadPending implements PendingStore.
func (m *MemoryStore) LoadPending(context.Context) (*Pending, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return nil, nil
	}
	cp := *m.pending
	return &cp, nil
}

// SavePending implements PendingStore.
func (m *MemoryStore) SavePending(_ context.Context, p *Pending) error {
	if p == nil || p.Key == nil || len(p.Request) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil {
		return ErrPendingExists
	}
	cp := *p
	m.pending = &cp
	return nil
}

// ClearPending implements PendingStore.
func (m *MemoryStore) ClearPending(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pending = nil
	return nil
}

// FileStore keeps the key and the certificate in one file in a directory
// that only the agent's user can enter. No error of it quotes the file.
type FileStore struct{ dir string }

const (
	// identityTemp and renewalTemp are the patterns of the temporary files
	// of Save and SavePending (os.CreateTemp puts digits for the "*").
	identityTemp = ".link-identity-*"
	renewalTemp  = ".link-renewal-*"

	identityFile     = "link-identity.pem"
	maxIdentityBytes = 32 << 10
	// renewalFile holds a renewal's next key and its request, from before
	// the request is first sent until its answer is kept.
	renewalFile = "link-renewal.pem"
	requestTemp = ".link-request-*"
)

// RequestFile is the file of the agent's directory that holds, until the
// agent has collected its first certificate, the certificate request the
// owner's minosctl reads and sends to the hub (EnrolMachines): one PEM
// block "CERTIFICATE REQUEST" and nothing else. It is public; the key is
// in another file, which nothing outside the agent reads.
const RequestFile = "link-request.pem"

var (
	errStoreRead  = errors.New("linkclient: the stored identity cannot be read")
	errStoreForm  = errors.New("linkclient: the stored identity is not in the expected form")
	errStoreMode  = errors.New("linkclient: the stored identity must be a regular file of the agent's own user with mode 0600 or stricter")
	errStoreWrite = errors.New("linkclient: the state directory cannot be written")
	// errPendingSync: the renewal could not be made durable. It is not
	// sent: a power loss could take it back after the hub signed it.
	errPendingSync = errors.New("linkclient: the next key was written to the state directory, whose sync failed; it is not used until it is kept")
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
	sweepTemps(dir)
	return &FileStore{dir: dir}, nil
}

// sweepTemps removes what a process that ended in the middle of a Save or a
// SavePending left: files of the store's own temporary patterns only, an
// exact prefix and digits, and nothing else of the directory.
func sweepTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !ownTemp(e.Name()) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// ownTemp reports whether name is one of the store's temporary files.
func ownTemp(name string) bool {
	for _, pattern := range []string{identityTemp, renewalTemp, requestTemp} {
		rest, ok := strings.CutPrefix(name, strings.TrimSuffix(pattern, "*"))
		if ok && rest != "" && strings.Trim(rest, "0123456789") == "" {
			return true
		}
	}
	return false
}

// Load implements IdentityStore.
func (s *FileStore) Load(context.Context) (*Identity, error) {
	key, der, found, err := s.read(identityFile, "CERTIFICATE")
	if err != nil || !found {
		return nil, err
	}
	return &Identity{Key: key, Certificate: der}, nil
}

// LoadPending implements PendingStore. A renewal it returns is durable: the
// directory is synced first, so that a renewal whose own save could not be
// synced is not sent before it is.
func (s *FileStore) LoadPending(context.Context) (*Pending, error) {
	key, der, found, err := s.read(renewalFile, "CERTIFICATE REQUEST")
	if err != nil || !found {
		return nil, err
	}
	if syncDir(s.dir) != nil {
		return nil, errPendingSync
	}
	return &Pending{Key: key, Request: der}, nil
}

// read reads a file of the directory that holds a private key and one
// block of the given type after it. found is false when there is no file.
func (s *FileStore) read(name, second string) (key crypto.Signer, der []byte, found bool, err error) {
	path := filepath.Join(s.dir, name)
	li, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, errStoreRead
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false, errStoreRead
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !li.Mode().IsRegular() || !os.SameFile(li, fi) || fi.Mode().Perm()&0o077 != 0 || !ownedByAgent(fi) {
		return nil, nil, false, errStoreMode
	}
	data, err := io.ReadAll(io.LimitReader(f, maxIdentityBytes+1))
	if err != nil || len(data) > maxIdentityBytes {
		return nil, nil, false, errStoreRead
	}
	defer clear(data)
	// No error below wraps a parser's: it may quote what it read.
	keyBlock, rest := pem.Decode(data)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" {
		return nil, nil, false, errStoreForm
	}
	block, rest := pem.Decode(rest)
	if block == nil || block.Type != second || len(bytes.TrimSpace(rest)) != 0 {
		return nil, nil, false, errStoreForm
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, false, errStoreForm
	}
	signer, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, nil, false, errStoreForm
	}
	return signer, block.Bytes, true, nil
}

// Save implements IdentityStore: it writes a new file and renames it over
// the old one, so that the key and the certificate change together or not
// at all.
func (s *FileStore) Save(_ context.Context, id *Identity) error {
	if id == nil || id.Key == nil || len(id.Certificate) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	return s.write(identityFile, identityTemp, id.Key, "CERTIFICATE", id.Certificate, false, errStoreSync)
}

// SavePending implements PendingStore, as Save does, except that the file is
// put in place only where there is none (a hard link, which fails on a name
// that exists): a renewal kept is never replaced. When the directory cannot
// be synced the renewal is reported not kept, and is not sent.
func (s *FileStore) SavePending(_ context.Context, p *Pending) error {
	if p == nil || p.Key == nil || len(p.Request) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	err := s.write(renewalFile, renewalTemp, p.Key, "CERTIFICATE REQUEST", p.Request, true, errPendingSync)
	if errors.Is(err, errPendingSync) {
		// In place but not durable: it is taken away, so that the next try
		// makes another, which nothing has sent either. If even that
		// fails, LoadPending syncs before it gives the file to be sent.
		_ = os.Remove(filepath.Join(s.dir, renewalFile))
	}
	return err
}

// ClearPending implements PendingStore. A renewal whose removal a power
// loss undoes is found answered at the next renewal (its key is the one in
// use) and removed then.
func (s *FileStore) ClearPending(context.Context) error {
	if err := os.Remove(filepath.Join(s.dir, renewalFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errStoreWrite
	}
	if syncDir(s.dir) != nil {
		return errors.New("linkclient: the renewal kept was removed and the state directory's sync failed; it is found answered at the next renewal")
	}
	return nil
}

// SaveRequest implements RequestStore: the request alone, in a new file
// renamed over RequestFile, the directory synced.
func (s *FileStore) SaveRequest(_ context.Context, der []byte) error {
	if len(der) == 0 {
		return errors.New("linkclient: nothing to store")
	}
	var buf bytes.Buffer
	if pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}) != nil {
		return errors.New("linkclient: the request cannot be encoded")
	}
	tmp, err := createTemp(s.dir, requestTemp)
	if err != nil {
		return errStoreWrite
	}
	defer os.Remove(tmp.Name())
	if tmp.Chmod(0o600) != nil {
		tmp.Close()
		return errStoreWrite
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil || syncFile(tmp) != nil {
		tmp.Close()
		return errStoreWrite
	}
	if tmp.Close() != nil || os.Rename(tmp.Name(), filepath.Join(s.dir, RequestFile)) != nil {
		return errStoreWrite
	}
	if syncDir(s.dir) != nil {
		return errStoreSync
	}
	return nil
}

// RemoveRequest implements RequestStore.
func (s *FileStore) RemoveRequest(context.Context) error {
	switch err := os.Remove(filepath.Join(s.dir, RequestFile)); {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return errStoreWrite
	}
	if syncDir(s.dir) != nil {
		return errStoreSync
	}
	return nil
}

// write writes the key and one block after it to a new file and renames it
// over name. syncFailed is the error when all of that was done and the
// directory could not be synced.
func (s *FileStore) write(name, pattern string, key crypto.Signer, second string, der []byte, exclusive bool, syncFailed error) error {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return errors.New("linkclient: the key cannot be encoded")
	}
	defer clear(keyDER)
	var buf bytes.Buffer
	if pem.Encode(&buf, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}) != nil ||
		pem.Encode(&buf, &pem.Block{Type: second, Bytes: der}) != nil {
		return errors.New("linkclient: the identity cannot be encoded")
	}
	defer clear(buf.Bytes())
	tmp, err := createTemp(s.dir, pattern)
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
	if syncFile(tmp) != nil {
		tmp.Close()
		return errStoreWrite
	}
	if tmp.Close() != nil {
		return errStoreWrite
	}
	final := filepath.Join(s.dir, name)
	if exclusive {
		if err := os.Link(tmp.Name(), final); errors.Is(err, os.ErrExist) {
			return ErrPendingExists
		} else if err != nil {
			return errStoreWrite
		}
	} else if os.Rename(tmp.Name(), final) != nil {
		return errStoreWrite
	}
	// The rename is in the directory: without a sync of it, a power loss
	// can bring the old file back after the hub has already replaced the
	// certificate, or lose a new identity whose join token is spent. When
	// the sync fails the new file is in place all the same, and the error
	// says that, not "not saved".
	if syncDir(s.dir) != nil {
		return syncFailed
	}
	return nil
}

// createTemp is os.CreateTemp: where a read-only file system shows. A test
// replaces it to stand for one, which a test run as root cannot make by
// the modes of a directory.
var createTemp = os.CreateTemp

// syncFile syncs a file before it is put in place: where a full disk shows
// as late as it can (ENOSPC at the sync). A test replaces it to stand for
// one, and to see that the file is synced before anything is sent.
var syncFile = func(f *os.File) error { return f.Sync() }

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
