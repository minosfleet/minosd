package attach

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// The join token by value.
//
// The owner may give the join token to minosctl itself (on its command
// line, on standard input or in the environment) instead of naming a file.
// It then goes to the cluster the same way as from a file: into the Secret
// minosd-system/minosd-agent-join-token through the owner's kubectl, and
// nowhere else. It is never written to a file, a log line or an error, and
// it is never on a command line this program starts: kubectl reads the
// Secret from its standard input.

// JoinTokenEnv is the environment variable minosctl reads a join token
// from. It is removed from the environment of every tool it runs.
const JoinTokenEnv = "MINOSD_JOIN_TOKEN"

// joinTokenPrefix and joinTokenRest are the form of a join token the hub
// issues: the prefix and 32 random bytes in unpadded base64url. A test
// holds them to the hub's own rule (internal/auth).
const (
	joinTokenPrefix = "minosd_join_"
	joinTokenRest   = 43
)

// notShown is all that is ever printed of a join token.
const notShown = "(join token, not shown)"

// JoinToken holds a join token given by value. Every way of printing it
// (fmt, slog, JSON, text) prints notShown.
type JoinToken struct{ v []byte }

// ErrJoinTokenForm is returned for a value that is not a join token. It
// says nothing of the value.
var ErrJoinTokenForm = errors.New("it does not have the form of a join token (minosd_join_ followed by 43 letters, digits, - or _); copy it whole from the hub, or give a file with --join-token-file")

// NewJoinToken takes a join token from what the owner gave: white space
// around it is dropped, as the agent drops it from the file. A value that
// does not have the form of a join token is refused without being quoted.
func NewJoinToken(raw []byte) (*JoinToken, error) {
	v := bytes.TrimSpace(raw)
	rest, ok := bytes.CutPrefix(v, []byte(joinTokenPrefix))
	if !ok || len(rest) != joinTokenRest {
		return nil, ErrJoinTokenForm
	}
	if _, err := base64.RawURLEncoding.DecodeString(string(rest)); err != nil {
		return nil, ErrJoinTokenForm
	}
	return &JoinToken{v: bytes.Clone(v)}, nil
}

// ReadJoinToken reads a join token from r, at most maxTokenFileBytes, as
// the agent would read it from its file.
func ReadJoinToken(r io.Reader) (*JoinToken, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxTokenFileBytes+1))
	defer clear(b)
	if err != nil {
		return nil, errors.New("it could not be read")
	}
	if len(b) > maxTokenFileBytes {
		return nil, fmt.Errorf("it is longer than %d bytes", maxTokenFileBytes)
	}
	return NewJoinToken(b)
}

// LooksLikeJoinToken reports whether s carries the prefix of a join token,
// so that a message about s can leave it out.
func LooksLikeJoinToken(s string) bool { return strings.Contains(s, joinTokenPrefix) }

func (JoinToken) String() string               { return notShown }
func (JoinToken) GoString() string             { return notShown }
func (JoinToken) Format(f fmt.State, _ rune)   { io.WriteString(f, notShown) }
func (JoinToken) LogValue() slog.Value         { return slog.StringValue(notShown) }
func (JoinToken) MarshalText() ([]byte, error) { return []byte(notShown), nil }
func (JoinToken) MarshalJSON() ([]byte, error) { return []byte(`"` + notShown + `"`), nil }
func (t *JoinToken) secretManifest() []byte    { return kubectlJoinTokenSecret(t.v) }

// kubectlJoinTokenSecret is the Secret that "kubectl create secret generic
// minosd-agent-join-token --from-file=token=FILE --dry-run=client -o yaml"
// prints for a file that holds v: the same object, so that both ways leave
// the same Secret in the cluster.
func kubectlJoinTokenSecret(v []byte) []byte {
	var b bytes.Buffer
	b.WriteString("apiVersion: v1\nkind: Secret\nmetadata:\n")
	fmt.Fprintf(&b, "  name: %s\n  namespace: %s\n", JoinTokenSecret, Namespace)
	b.WriteString("data:\n  token: ")
	enc := base64.NewEncoder(base64.StdEncoding, &b)
	enc.Write(v)
	enc.Close()
	b.WriteString("\n")
	return b.Bytes()
}

// UnsetJoinTokenEnv removes the join token from this process's
// environment once it was read, so that no tool started later inherits it.
func UnsetJoinTokenEnv() { os.Unsetenv(JoinTokenEnv) }
