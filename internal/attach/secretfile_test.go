package attach

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The join token's Secret is written by the JSON encoder: the bytes kubectl
// is given are those it always was for an ordinary name, and a name that
// holds a quote stays a name.
func TestTheJoinTokenSecretIsWrittenByTheEncoder(t *testing.T) {
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("abc.0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := &kubectlCmd{name: "minosd-agent-join-token", namespace: "minosd-system", fromFile: f}
	got, err := k.secretFromFile()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"minosd-agent-join-token","namespace":"minosd-system"},"data":{"token":"` +
		base64.StdEncoding.EncodeToString([]byte("abc.0123456789abcdef")) + `"}}`
	if string(got) != want {
		t.Errorf("got %s\nwant %s", got, want)
	}

	k.name = `x","namespace":"kube-system`
	got, err = k.secretFromFile()
	if err != nil {
		t.Fatal(err)
	}
	var s tokenSecret
	if err := json.Unmarshal(got, &s); err != nil || s.Metadata.Name != k.name || s.Metadata.Namespace != "minosd-system" {
		t.Errorf("a quoted name changed the Secret: %s", got)
	}
}
