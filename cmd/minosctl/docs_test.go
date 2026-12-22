package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// "manage -h" lists the rights of the manage mode's ClusterRole; the one
// that passes by disruption budgets is in the list. The text shown before
// the yes is held to the role itself in internal/attach.
func TestManageHelpNamesTheDeleteOfPods(t *testing.T) {
	code, stdout, stderr := minosctl("manage", "on", "-h")
	if help := strings.Join(strings.Fields(stdout+stderr), " "); code != 0 || !strings.Contains(help, "list, evict and delete Pods (a delete passes by disruption budgets") {
		t.Errorf("exit %d; the help does not say that the agent may delete Pods past their budgets:\n%s", code, help)
	}
}

// "describe delete -h" sends nobody to minosctl intent to edit the intent it
// leaves: that command saves nothing.
func TestDescribeDeleteHelpNamesWhereAnIntentIsSaved(t *testing.T) {
	code, stdout, stderr := minosctl("describe", "delete", "-h")
	if help := stdout + stderr; code != 0 || !strings.Contains(help, "through the API") || strings.Contains(help, "minosctl intent") {
		t.Errorf("exit %d:\n%s", code, help)
	}
}

// Every minosctl command the pages show, and those of the files minosctl
// and the chart write for the owner, is one minosctl takes: the command
// exists and so does each flag. Each is run with -h behind it, so only its
// flags are parsed.
//
// Not seen: flags that are missing or exclude each other, the form of most
// values, words after the flags, what a command prints, its exit code, and
// the commands of kubectl, talosctl and helm.
func TestDocsCommandsParse(t *testing.T) {
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		t.Setenv(v, t.TempDir()) // no login and no record of this machine
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	pages, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	pages = append(pages, "../../README.md", "../../deploy/helm/minosd/README.md", "../../deploy/helm/minosd/templates/NOTES.txt",
		"../../internal/attach/templates/STEPS.md.tmpl", "../../internal/attach/templates/manage.yaml.tmpl")
	seen := map[string]bool{}
	for _, page := range pages {
		text, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range pageCommands(string(text)) {
			for _, args := range commandArgs(command) {
				seen[args[0]] = true
				// -h twice: a sentence may name a last flag without its value.
				var stderr bytes.Buffer
				if code := run(ctx, append(args, "-h", "-h"), &bytes.Buffer{}, &stderr); code != 0 {
					first, _, _ := strings.Cut(stderr.String(), "\n")
					t.Errorf("%s: %q: exit %d: %s", filepath.Base(page), command, code, first)
				}
			}
		}
	}
	for _, c := range []string{"attach", "detach", "manage", "login", "whoami", "token", "lead", "describe", "link-ca", "intent"} {
		if !seen[c] {
			t.Errorf("no page shows minosctl %s: are the pages still read?", c)
		}
	}
}

var (
	fenced = regexp.MustCompile("(?ms)^[ \t]*```(\\w*)[^\n]*\n(.*?)^[ \t]*```")
	quoted = regexp.MustCompile("`(minosctl[^`]*)`")
	// A command ends at a pipe, a comment or the next command. A choice in
	// brackets, or inside a word ("on|off"), is still of the command.
	command = regexp.MustCompile(`(?:^|[\s'(])(minosctl [a-z-](?:\[[^\]]*\]|\w\|\w|[^#|;&)\[])*)`)
)

// pageCommands are the minosctl commands of a page: in its shell blocks, a
// line that ends in a backslash joined with the next, and in code quotes.
func pageCommands(text string) (out []string) {
	take := func(s string) {
		for _, m := range command.FindAllStringSubmatch(s, -1) {
			out = append(out, strings.Join(strings.Fields(strings.Trim(m[1], `'"`)), " "))
		}
	}
	for _, block := range fenced.FindAllStringSubmatch(text, -1) {
		if block[1] == "sh" {
			for _, line := range strings.Split(strings.ReplaceAll(block[2], "\\\n", " "), "\n") {
				take(line)
			}
		}
	}
	for _, q := range quoted.FindAllStringSubmatch(fenced.ReplaceAllString(text, ""), -1) {
		take(strings.Join(strings.Fields(q[1]), " "))
	}
	return out
}

// commandArgs are the arguments of a command as a page writes it, one list
// for each choice inside a word. Brackets and the bar between two flags go;
// of the words after the first flag only flags and their values stay; N is a
// number.
func commandArgs(command string) [][]string {
	words := strings.Fields(strings.NewReplacer("[", " ", "]", " ", " | ", " ", "...", "", `"`, "").Replace(command))[1:]
	lists := [][]string{nil}
	flags := false
	for i, w := range words {
		flags = flags || strings.HasPrefix(w, "-")
		if flags && !strings.HasPrefix(w, "-") && !strings.HasPrefix(words[i-1], "-") {
			continue
		}
		if w == "N" {
			w = "1"
		}
		var next [][]string
		for _, choice := range strings.Split(w, "|") {
			for _, l := range lists {
				next = append(next, append(slices.Clone(l), choice))
			}
		}
		lists = next
	}
	return lists
}

// The reader of the pages reads each form they use, and a flag no command
// has is an error.
func TestDocsCommandsAreRead(t *testing.T) {
	got := pageCommands("a `minosctl\nwhoami` b\n```sh\nminosctl attach --link - \\\n  --cluster-id ID [--yes | --dry-run]  # c\nsops exec-file s 'minosctl describe render -f c --secrets {}'\n```\n")
	want := []string{"minosctl attach --link - --cluster-id ID [--yes | --dry-run]", "minosctl describe render -f c --secrets {}", "minosctl whoami"}
	if !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	args := commandArgs("minosctl manage on|off --cluster-id ID [--yes | --dry-run]")
	if len(args) != 2 || strings.Join(args[1], " ") != "manage off --cluster-id ID --yes --dry-run" {
		t.Errorf("arguments %q", args)
	}
	if code, _, _ := minosctl("attach", "--no-such-flag", "-h"); code != 2 {
		t.Errorf("a flag no command has: exit %d, want 2", code)
	}
}

// The example of docs/description.md validates and renders as it stands,
// and the layer of w-1 replaces the shared nameservers, as the page says.
// The layer files are written here: the page shows none. Not seen: the
// page's other forms (a base imported, values, the pushes).
func TestDocsDescriptionExample(t *testing.T) {
	page, err := os.ReadFile("../../docs/description.md")
	if err != nil {
		t.Fatal(err)
	}
	_, example, _ := strings.Cut(string(page), "```yaml\n")
	example, _, _ = strings.Cut(example, "```")
	bundle, err := os.ReadFile(bundleFile(t))
	if err != nil {
		t.Fatal(err)
	}
	const resolver = "apiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: "
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "patches"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"cluster.yaml":         example,
		"secrets.yaml":         string(bundle),
		"patches/all.yaml":     resolver + "192.0.2.1\n",
		"patches/workers.yaml": "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n",
		"patches/gpu.yaml":     "machine:\n  sysctls:\n    vm.nr_hugepages: \"8\"\n",
		"patches/w-1.yaml":     resolver + "192.0.2.2\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file, out := filepath.Join(dir, "cluster.yaml"), filepath.Join(dir, "rendered")
	if code, _, stderr := minosctl("describe", "validate", "-f", file); code != 0 {
		t.Errorf("validate: exit %d: %s", code, stderr)
	}
	if code, _, stderr := minosctl("describe", "render", "-f", file, "--out", out); code != 0 {
		t.Fatalf("render: exit %d: %s", code, stderr)
	}
	w1, err := os.ReadFile(filepath.Join(out, "w-1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(w1); !strings.Contains(s, "192.0.2.2") || strings.Contains(s, "192.0.2.1") {
		t.Error("the layer of w-1 does not replace the shared nameservers")
	}
}
