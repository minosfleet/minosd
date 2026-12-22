package hub

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The settings table of docs/hub.md is the program's: every setting has a
// row, every row is a setting, and a default the row gives in code quotes is
// the one minosd starts with. Not seen: the meaning column, and defaults
// told in words ("the hub's own") or filled in later (agent-registry).
func TestDocsSettingsTable(t *testing.T) {
	_, table, _ := strings.Cut(string(mustRead(t, "../../docs/hub.md")), "| Flag | Default | Meaning |\n|---|---|---|\n")
	defaults := map[string]string{"config": ""}
	for _, s := range settings {
		defaults[s.name] = s.def
	}
	quoted, rows := regexp.MustCompile("`([^`]+)`"), map[string]bool{}
	for _, row := range strings.Split(table, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) < 4 {
			break // the table's end
		}
		names, values := quoted.FindAllStringSubmatch(cells[1], -1), quoted.FindAllStringSubmatch(cells[2], -1)
		for i, n := range names {
			name := strings.TrimPrefix(n[1], "--")
			def, known := defaults[name]
			rows[name] = true
			switch {
			case !known:
				t.Errorf("a row for %s, which minosd does not take", n[1])
			case strings.TrimSpace(cells[2]) == "none" && def != "":
				t.Errorf("%s: the page gives no default, minosd's is %q", n[1], def)
			case len(values) == len(names) && def != "" && values[i][1] != def:
				t.Errorf("%s: the page gives the default %q, minosd's is %q", n[1], values[i][1], def)
			}
		}
	}
	for name := range defaults {
		if !rows[name] {
			t.Errorf("no row for --%s", name)
		}
	}
}

// The settings file the quickstart writes and the one beside the systemd
// unit are taken by minosd: no name it does not know, no value it refuses.
// Not seen: the files the settings name, and the quickstart's other form of
// $trust, of a machine without a public name.
func TestDocsSettingsFiles(t *testing.T) {
	written := regexp.MustCompile(`(?s)minosd\.json <<EOF\n(.*?)\nEOF`).FindSubmatch(mustRead(t, "../../docs/quickstart.md"))
	if written == nil {
		t.Fatal("docs/quickstart.md writes no minosd.json: is it still read?")
	}
	values := map[string]string{"name": "minosd.example.com", "ip": "192.0.2.10", "trust": `"public-tls-trusted": "true",`}
	for page, text := range map[string]string{
		"docs/quickstart.md": os.Expand(string(written[1]), func(name string) string {
			if values[name] == "" {
				t.Errorf("the quickstart's settings use $%s: give this test a value for it", name)
			}
			return values[name]
		}),
		"deploy/systemd/minosd.json": string(mustRead(t, "../../deploy/systemd/minosd.json")),
	} {
		file := filepath.Join(t.TempDir(), "minosd.json")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig([]string{"--config", file}, noEnv, io.Discard); err != nil {
			t.Errorf("the settings of %s: %v\n%s", page, err, text)
		}
	}
}

// Where a page or a command sends the owner to the hub's log for the link
// CA's fingerprint, it names the line of a first start and the line of a
// later one: a new hub writes only the first. TestRunServesTheAgentLink
// holds what each start writes. Not seen: whether the words around them
// are true.
func TestDocsNameBothLogLinesOfTheLinkCA(t *testing.T) {
	for _, page := range []string{"../../docs/quickstart.md", "../../docs/attach.md", "../../cmd/minosctl/linkca.go"} {
		text := strings.Join(strings.Fields(string(mustRead(t, page))), " ")
		if created, loaded := strings.Count(text, linkCACreated), strings.Count(text, linkCALoaded); created == 0 || created != loaded {
			t.Errorf("%s names %q %d times and %q %d times, want both wherever one is named", page, linkCACreated, created, linkCALoaded, loaded)
		}
	}
}
