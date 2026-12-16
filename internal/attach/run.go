package attach

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// A run of the attach line claims its link with a key it makes for itself
// and holds in memory only; every later request of the run on that link is
// signed with it, so that the link serves that run and no other: not a
// copy of the line from a shell's history, not another terminal.
//
// The signature covers the method, the path as sent, the time and the
// SHA-256 of the body:
//
//	minosd-attach-run/1\n<METHOD>\n<escaped path>\n<unix seconds>\n<hex sha256 of body>
//
// sent as RunTimeHeader and RunSignatureHeader (base64). A request whose
// time is further than RunSkew from the hub's is refused.
const (
	RunTimeHeader      = "Minosd-Run-Time"
	RunSignatureHeader = "Minosd-Run-Signature"
	RunSkew            = 5 * time.Minute
	runDomain          = "minosd-attach-run/1\n"
)

// Run is the key of one run of the attach line.
type Run struct {
	key ed25519.PrivateKey
}

// NewRun makes the key of a run.
func NewRun() (*Run, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Run{key: key}, nil
}

// PublicKey is the run's public key as a claim sends it: the standard
// base64 of its 32 bytes.
func (r *Run) PublicKey() string {
	return base64.StdEncoding.EncodeToString(r.key.Public().(ed25519.PublicKey))
}

// Sign signs a request of the run whose body is body.
func (r *Run) Sign(req *http.Request, body []byte, now time.Time) {
	t := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set(RunTimeHeader, t)
	req.Header.Set(RunSignatureHeader, base64.StdEncoding.EncodeToString(ed25519.Sign(r.key, runMessage(req.Method, req.URL.EscapedPath(), t, body))))
}

func runMessage(method, path, t string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(runDomain + method + "\n" + path + "\n" + t + "\n" + hex.EncodeToString(sum[:]))
}

// ParseRunKey reads a public key as a claim sends it.
func ParseRunKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("not the base64 of an ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// ErrRunSignature is a request that is not signed by the run's key, or
// whose time is too far from the hub's.
var ErrRunSignature = errors.New("not signed by the run that claimed the link")

// VerifyRun checks that a request was signed by the run whose public key is
// key: method, path as sent and body as read.
func VerifyRun(key ed25519.PublicKey, method, escapedPath string, h http.Header, body []byte, now time.Time) error {
	t := h.Get(RunTimeHeader)
	sig, err := base64.StdEncoding.Strict().DecodeString(h.Get(RunSignatureHeader))
	if err != nil || len(sig) != ed25519.SignatureSize || len(t) == 0 || len(t) > 12 {
		return ErrRunSignature
	}
	secs, err := strconv.ParseInt(t, 10, 64)
	if err != nil || strconv.FormatInt(secs, 10) != t {
		return ErrRunSignature
	}
	if d := now.Sub(time.Unix(secs, 0)); d > RunSkew || d < -RunSkew {
		return ErrRunSignature
	}
	if !ed25519.Verify(key, runMessage(method, escapedPath, t, body), sig) {
		return ErrRunSignature
	}
	return nil
}
