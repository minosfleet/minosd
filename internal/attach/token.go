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
// minosd-system/minosd-agent-join-token, with the owner's kubeconfig, and
// nowhere else. It is never written to a file, a log line or an error, and
// never put on a command line: the runner's Feed takes it as the body of
// the apply.

// JoinTokenEnv is the environment variable minosctl reads a join token
// from. Once read it is removed from minosctl's environment
// (UnsetJoinTokenEnv).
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
var ErrJoinTokenForm = errors.New("it does not have the form of a join token (minosd_join_ followed by 43 letters, digits, - or _); copy it whole from the hub")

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

// readTokenFile reads the join token file at path once, for an attach that
// changes the cluster: the file is opened once, the opened file is checked
// (a regular file, the one the path named, readable by its owner alone, 1
// to maxTokenFileBytes bytes), and only a value with the form of a join
// token is returned. Nothing else of the file leaves this process, and no
// error quotes it: a file chosen by mistake stops here, before the cluster
// or the hub sees a byte of it.
func readTokenFile(path string) (*JoinToken, error) {
	bad := func(why string) error { return fmt.Errorf("the join token file %s: %s", path, why) }
	before, err := os.Lstat(path)
	if err != nil {
		return nil, bad("it does not exist or cannot be examined")
	}
	// Checked before it is opened: opening a FIFO would wait for a writer.
	if !before.Mode().IsRegular() {
		return nil, bad("it must be a regular file, not a link, a pipe or a directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, bad("it cannot be opened")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(before, fi) || !fi.Mode().IsRegular() {
		return nil, bad("it must be a regular file, not a link or a directory, and must not change while it is read")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, bad(fmt.Sprintf("it has mode %04o: others than you may read or change it. Run: chmod 600 %s", fi.Mode().Perm(), shellQuote(path)))
	}
	if fi.Size() == 0 || fi.Size() > maxTokenFileBytes {
		return nil, bad(fmt.Sprintf("it must hold 1 to %d bytes", maxTokenFileBytes))
	}
	t, err := ReadJoinToken(f)
	if err != nil {
		return nil, bad(err.Error())
	}
	return t, nil
}

// CheckTokenFile reads the join token file at path as an attach that
// changes the cluster would, and keeps nothing of it: a mistaken file is
// refused before the cluster is read.
func CheckTokenFile(path string) error {
	t, err := readTokenFile(path)
	if t != nil {
		clear(t.v)
	}
	return err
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
// prints for a file that holds v, with attach's two labels in it: a Secret
// that is in the cluster is known for attach's from its first moment, also
// when attach ends right after it. It holds a live token.
func kubectlJoinTokenSecret(v []byte) []byte {
	var b bytes.Buffer
	b.WriteString("apiVersion: v1\nkind: Secret\nmetadata:\n")
	fmt.Fprintf(&b, "  name: %s\n  namespace: %s\n", JoinTokenSecret, Namespace)
	fmt.Fprintf(&b, "  labels:\n    %s: %s\n    %s: %s\n", LabelPartOf, PartOf, LabelManagedBy, ManagedBy)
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
