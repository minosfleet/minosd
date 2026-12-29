package talosaccess

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// Withheld is what every holder of a key of this package prints and
// marshals to, in every way Go offers: fmt with any verb, slog, JSON, text,
// YAML, gob and binary encoders.
const Withheld = "[withheld]"

// held is a key and its certificate. It never leaves the package; TLS
// reaches it through get, so a tls.Config printed by anyone shows a
// function, not the key. get and drop take its lock: a handshake that
// net/http finishes after its request ended may ask for it while it is
// dropped.
type held struct {
	mu   sync.Mutex
	cert *tls.Certificate
}

func newHeld(cert tls.Certificate) *held { return &held{cert: &cert} }

var errDropped = errors.New("the key is dropped")

func (h *held) get(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cert == nil {
		return nil, errDropped
	}
	return h.cert, nil
}

// drop forgets the key: later handshakes get none. The parsed key's own
// memory cannot be cleared from Go (see the package's comment); dropping
// the reference lets it go.
func (h *held) drop() {
	h.mu.Lock()
	h.cert = nil
	h.mu.Unlock()
}

func (*held) String() string                   { return Withheld }
func (*held) GoString() string                 { return Withheld }
func (*held) Format(f fmt.State, _ rune)       { _, _ = f.Write([]byte(Withheld)) }
func (*held) LogValue() slog.Value             { return slog.StringValue(Withheld) }
func (*held) MarshalJSON() ([]byte, error)     { return []byte(`"` + Withheld + `"`), nil }
func (*held) MarshalText() ([]byte, error)     { return []byte(Withheld), nil }
func (*held) MarshalYAML() (any, error)        { return Withheld, nil }
func (*held) MarshalBinary() ([]byte, error)   { return []byte(Withheld), nil }
func (*held) GobEncode() ([]byte, error)       { return []byte(Withheld), nil }
func (*Access) String() string                 { return Withheld }
func (*Access) GoString() string               { return Withheld }
func (*Access) Format(f fmt.State, _ rune)     { _, _ = f.Write([]byte(Withheld)) }
func (*Access) LogValue() slog.Value           { return slog.StringValue(Withheld) }
func (*Access) MarshalJSON() ([]byte, error)   { return []byte(`"` + Withheld + `"`), nil }
func (*Access) MarshalText() ([]byte, error)   { return []byte(Withheld), nil }
func (*Access) MarshalYAML() (any, error)      { return Withheld, nil }
func (*Access) MarshalBinary() ([]byte, error) { return []byte(Withheld), nil }
func (*Access) GobEncode() ([]byte, error)     { return []byte(Withheld), nil }
func (*entry) Format(f fmt.State, _ rune)      { _, _ = f.Write([]byte(Withheld)) }
