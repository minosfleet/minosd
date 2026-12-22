package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// notUTF8 is a text saved in two other encodings: ISO 8859-1, where the
// accented letter is one byte that is not UTF-8, and UTF-16 with its byte
// order mark, which a YAML reader takes and JSON cannot carry.
func notUTF8(text string) map[string]string {
	wide := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(text)) {
		wide = binary.LittleEndian.AppendUint16(wide, u)
	}
	return map[string]string{"ISO 8859-1": strings.ReplaceAll(text, "\u00e9", "\xe9"), "UTF-16": string(wide)}
}

// TestATextThatIsNotUTF8IsNotSent: a file in another encoding is refused by
// every command that sends its text to a hub, naming the file and nothing of
// its content. The encoder of the request would otherwise put U+FFFD in the
// place of what it cannot carry, and the hub would answer for another text
// than the file's.
func TestATextThatIsNotUTF8IsNotSent(t *testing.T) {
	url, ca, clusterID, _ := intentHub(t)
	hub := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	refused := func(t *testing.T, file string, args ...string) {
		t.Helper()
		code, out, errOut := minosctl(append(args, hub...)...)
		if code != 1 || !strings.Contains(errOut, file) || !strings.Contains(errOut, "UTF-8") || strings.Contains(out+errOut, "hush") {
			t.Errorf("exit %d, printed %q, said %q; want a refusal that names %s and not its text", code, out, errOut, file)
		}
	}
	for encoding, text := range notUTF8("machine:\n  sysctls:\n    a: \"hush caf\u00e9\"\n") {
		for _, verb := range []string{"format", "rewrite"} {
			t.Run("intent "+verb+", "+encoding, func(t *testing.T) {
				file := patchesFile(t, text)
				refused(t, file, "intent", verb, "-f", file)
			})
		}
		t.Run("intent format from standard input, "+encoding, func(t *testing.T) {
			was := stdin
			t.Cleanup(func() { stdin = was })
			stdin = strings.NewReader(text)
			refused(t, "standard input", "intent", "format", "-f", "-")
		})
	}
	for _, name := range []string{"cluster.yaml", "patches/all.yaml"} {
		dir := describedCopy(t, false)
		description, changed := filepath.Join(dir, "cluster.yaml"), filepath.Join(dir, filepath.FromSlash(name))
		text, err := os.ReadFile(changed)
		if err != nil {
			t.Fatal(err)
		}
		for encoding, text := range notUTF8("# hush caf\u00e9\n" + string(text)) {
			for _, verb := range []string{"push", "plan"} {
				t.Run("describe "+verb+", "+name+" in "+encoding, func(t *testing.T) {
					if err := os.WriteFile(changed, []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
					refused(t, name, "describe", verb, "-f", description)
				})
			}
		}
	}
}
