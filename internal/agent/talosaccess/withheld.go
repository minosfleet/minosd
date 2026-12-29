package talosaccess

import (
	"crypto/tls"
	"fmt"
	"log/slog"
)

// Withheld is what every holder of a key of this package prints and
// marshals to, in every way Go offers: fmt with any verb, slog, JSON, text,
// YAML, gob and binary encoders.
const Withheld = "[withheld]"

// held is a key and its certificate. It never leaves the package; TLS
// reaches it through get, so a tls.Config printed by anyone shows a
// function, not the key.
type held struct {
	cert tls.Certificate
}

func (h *held) get(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return &h.cert, nil
}

// drop forgets the key. The parsed key's own memory cannot be cleared from
// Go (see the package's comment); dropping the reference lets it go.
func (h *held) drop() {
	for _, b := range h.cert.Certificate {
		clear(b)
	}
	h.cert = tls.Certificate{}
}

func (held) String() string                    { return Withheld }
func (held) GoString() string                  { return Withheld }
func (held) Format(f fmt.State, _ rune)        { _, _ = f.Write([]byte(Withheld)) }
func (held) LogValue() slog.Value              { return slog.StringValue(Withheld) }
func (held) MarshalJSON() ([]byte, error)      { return []byte(`"` + Withheld + `"`), nil }
func (held) MarshalText() ([]byte, error)      { return []byte(Withheld), nil }
func (held) MarshalYAML() (any, error)         { return Withheld, nil }
func (held) MarshalBinary() ([]byte, error)    { return []byte(Withheld), nil }
func (held) GobEncode() ([]byte, error)        { return []byte(Withheld), nil }
func (*Access) String() string                 { return Withheld }
func (*Access) GoString() string               { return Withheld }
func (*Access) Format(f fmt.State, _ rune)     { _, _ = f.Write([]byte(Withheld)) }
func (*Access) LogValue() slog.Value           { return slog.StringValue(Withheld) }
func (*Access) MarshalJSON() ([]byte, error)   { return []byte(`"` + Withheld + `"`), nil }
func (*Access) MarshalText() ([]byte, error)   { return []byte(Withheld), nil }
func (*Access) MarshalYAML() (any, error)      { return Withheld, nil }
func (*Access) MarshalBinary() ([]byte, error) { return []byte(Withheld), nil }
func (*Access) GobEncode() ([]byte, error)     { return []byte(Withheld), nil }
func (talosConn) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(Withheld)) }
func (kubeConn) Format(f fmt.State, _ rune)    { _, _ = f.Write([]byte(Withheld)) }
