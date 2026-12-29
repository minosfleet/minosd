package describe

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/intent"
)

// A description as a hub keeps it: the owner's files, byte for byte.
type (
	// Upload is a description sent to a hub: the description file's path
	// and every file it needs, in the order the owner gave them.
	Upload struct {
		File  string
		Files []UploadFile
	}
	// UploadFile is one file of an upload, by its path relative to the
	// description file's directory.
	UploadFile struct {
		Path string
		Text string
	}
)

// The bounds of an upload: the intent's own (100 layers, 1 MiB of text in
// all), with the description file beside the layers.
const (
	MaxUploadFiles  = 1 + 100
	MaxUploadLayers = 100
	MaxUploadBytes  = 1 << 20
	MaxUploadPath   = 1024
)

// CheckUpload judges a description sent to a hub, as a hub keeps it only
// when nothing is wrong:
//   - its paths: clean, inside the description's directory, each once, the
//     description file among them;
//   - every file, the description file too: refused where the intent
//     refuses text before it reads YAML (key material in any form, a
//     character YAML would read and the scan not); a refusal names the line
//     and the reason, never a value, and nothing else is judged then;
//   - the description read from these files alone, every variable set in
//     the file itself (a hub has no --values);
//   - every layer as Check judges it, Talos's warnings aside, and with
//     `base: generated` as settings too: the hub saves them in that form;
//   - a machine's UUID, which a hub never keeps; a file at the path the
//     description names for its secrets bundle; a file no layer names.
//
// The description it returns is whole only when the problems are empty.
func CheckUpload(ctx context.Context, u Upload) (*Description, Problems, error) {
	var out Problems
	add := func(where, what string, args ...any) {
		out = append(out, Problem{Where: where, What: fmt.Sprintf(what, args...)})
	}
	switch {
	case len(u.Files) == 0:
		return nil, Problems{{What: "no file"}}, nil
	case len(u.Files) > MaxUploadFiles:
		return nil, Problems{{What: fmt.Sprintf("%d files: at most %d, the description file and %d layer files", len(u.Files), MaxUploadFiles, MaxUploadFiles-1)}}, nil
	}
	set := make(map[string][]byte, len(u.Files))
	total := 0
	for i, f := range u.Files {
		where := fmt.Sprintf("files[%d]", i)
		total += len(f.Text)
		_, twice := set[f.Path]
		switch {
		case len(f.Path) > MaxUploadPath || !utf8.ValidString(f.Path):
			add(where, "the path is not a path of at most %d bytes of UTF-8", MaxUploadPath)
		case !localPath(f.Path) || path.Clean(f.Path) != f.Path:
			add(where, "%q is not a clean path inside the description's directory", f.Path)
		case Hidden(f.Path):
			add(where, "%q names a hidden file or directory (a dot first): a hub keeps none, so that a pull never writes into .git or over its own state", f.Path)
		case twice:
			add(where, "%q is given twice", f.Path)
		default:
			set[f.Path] = []byte(f.Text)
		}
	}
	if total > MaxUploadBytes {
		add("", "%d bytes of text: at most %d in all", total, MaxUploadBytes)
	}
	if _, ok := set[u.File]; !ok && len(out) == 0 {
		add("file", "%q is not among the files", u.File)
	}
	if len(out) > 0 {
		return nil, out, nil
	}
	for _, f := range u.Files {
		for _, p := range intent.ScanRaw(f.Text) {
			add(f.Path, "line %d: refused (%s)", p.Line, p.Reason)
		}
	}
	if len(out) > 0 {
		return nil, out, nil
	}
	// The description file is not Talos text: its decoded values are
	// scanned here, before anything of it is read into a problem that
	// could quote it.
	out = append(out, decodedProblems(u.File, set[u.File])...)
	if len(out) > 0 {
		return nil, out, nil
	}
	d, err := ParseWith(set[u.File], Files(set), nil)
	if err != nil {
		ps, ok := err.(Problems)
		if !ok {
			return nil, nil, err
		}
		for i := range ps {
			ps[i].Where = joinWhere(u.File, ps[i].Where)
		}
		return nil, ps, nil
	}
	if d.SecretsBundle != "" {
		if _, ok := set[path.Clean(d.SecretsBundle)]; ok {
			add(path.Clean(d.SecretsBundle), "is the description's secrets bundle (spec.secrets.bundle): a hub keeps its path, never the file")
		}
	}
	named := map[string]bool{u.File: true}
	for _, l := range d.Layers {
		named[path.Clean(l.File)] = true
	}
	for _, f := range u.Files {
		if !named[f.Path] && f.Path != path.Clean(d.SecretsBundle) {
			add(f.Path, "no layer names this file: a hub keeps the description's files only")
		}
	}
	if len(d.Layers) > MaxUploadLayers {
		add(joinWhere(u.File, "spec.layers"), "%d layers: a hub keeps at most %d", len(d.Layers), MaxUploadLayers)
		return nil, out, nil
	}
	for i, m := range d.Machines {
		if m.Match.Key == "uuid" {
			add(joinWhere(u.File, fmt.Sprintf("spec.machines[%d].match.uuid", i)),
				"a hub never keeps a machine's UUID: Talos derives the key of a disk encrypted with nodeID from it; name the machine by hostname, address, mac or serial")
		}
	}
	// What the hub keeps it renders into the cluster's intent: a
	// description it cannot render is not kept.
	if _, ps := d.IntentLayers(); len(ps) > 0 {
		for _, p := range ps {
			add(joinWhere(u.File, p.Where), "%s", p.What)
		}
		return nil, out, nil
	}
	problems, _, err := Check(ctx, d)
	if err != nil {
		return nil, nil, err
	}
	out = append(out, problems...)
	if len(out) == 0 {
		out = SettingsProblems(d)
	}
	if len(out) > 0 {
		return nil, out, nil
	}
	return d, nil, nil
}

// SettingsProblems are the layers of a description that a hub cannot keep: it saves them as settings over Talos's base, and
// gives an agent no intent with a text the settings' own check refuses. The
// layers passed Check. A render offline takes them, so Check does not say it.
func SettingsProblems(d *Description) (out Problems) {
	// Many layers may name one file.
	judged := map[string]string{}
	for i, l := range d.Layers {
		what, seen := judged[l.Text]
		if !seen {
			what = settingsProblem(l.Text)
			judged[l.Text] = what
		}
		if what != "" {
			out = append(out, Problem{Where: fmt.Sprintf("spec.layers[%d] (%s)", i, l.File), What: what})
		}
	}
	return out
}

// agentDocumentWords say why a document of a name kept for the minosd
// agent is refused, and what to do instead.
const agentDocumentWords = "a document whose name starts with " + agentdocs.Prefix + " is kept for the minosd agent; give the document another name"

// settingsProblem says why settings cannot hold a text; "" when they can.
func settingsProblem(text string) string {
	_, why := intent.CheckSettings(text, intent.TalosRedaction)
	if why == "" {
		return ""
	}
	if why == intent.SettingsAgentDocument {
		return "refused: " + agentDocumentWords
	}
	var sets []string
	if why == intent.SettingsIdentity {
		sets = append(sets, "the cluster's identity (its name, id, endpoint or authorities, or a machine's type)")
	}
	if image := ownedImage(text); image != "" {
		sets = append(sets, image+", an image upgrades own")
	}
	what := "is not text settings can hold"
	if len(sets) > 0 {
		what = "sets " + strings.Join(sets, ", and ")
	}
	return "refused: " + what + "; with base generated a hub keeps the layers as settings over Talos's base, which never carry it"
}

// ownedImage is the first path a text sets that only an upgrade changes,
// or "".
func ownedImage(text string) string {
	paths, _ := intent.CheckDetailed(text)
	for _, p := range paths {
		kind, _, _ := strings.Cut(p.Document, "/")
		names, ok := intent.PathNames(p.Path)
		if ok && slices.ContainsFunc(intent.ImagesOwned(kind), func(f []string) bool { return slices.Equal(f, names) }) {
			return p.Path
		}
	}
	return ""
}

// joinWhere names a place in a file.
func joinWhere(file, where string) string {
	if where == "" {
		return file
	}
	return file + ": " + where
}

// Paths are the files of an upload in the order a pull writes them: the
// description file, then each layer file in the order the layers first name
// it.
func (d *Description) Paths(file string) []string {
	out := []string{file}
	for _, l := range d.Layers {
		if p := path.Clean(l.File); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// Hidden says whether a path has an element that starts with a dot, or
// one Windows may read as a short name (`GIT~1` is `.git`): a ~ followed
// by a digit.
func Hidden(p string) bool {
	for _, e := range strings.Split(p, "/") {
		if strings.HasPrefix(e, ".") || shortName.MatchString(e) {
			return true
		}
	}
	return false
}

var shortName = regexp.MustCompile(`~[0-9]`)

// decodedProblems refuses, in the description file, a decoded value or
// key that holds key material (also through YAML's escapes), a !!binary
// scalar, and a machine's `match.uuid`: each by its line, never its value.
// A text that is not YAML is left to the parse, which says so.
func decodedProblems(file string, data []byte) Problems {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil
	}
	var out Problems
	var walk func(n *yaml.Node, inMatch bool)
	walk = func(n *yaml.Node, inMatch bool) {
		switch n.Kind {
		case yaml.ScalarNode:
			if n.Tag == "!!binary" || intent.HoldsKeyMaterial(n.Value) {
				out = append(out, Problem{Where: file, What: fmt.Sprintf("line %d: refused (keyMaterial)", n.Line)})
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				// A key is read as written: a key set by a variable or
				// a merge could make a `match.uuid` this scan does not see.
				switch {
				case k.Tag == VarTag:
					out = append(out, Problem{Where: file, What: fmt.Sprintf("line %d: !var is read on values, never on keys", k.Line)})
					continue
				case k.ShortTag() == "!!merge":
					out = append(out, Problem{Where: file, What: fmt.Sprintf("line %d: anchors, aliases and merge keys are not read in a description", k.Line)})
					continue
				}
				walk(k, false)
				if inMatch && k.Value == "uuid" {
					out = append(out, Problem{Where: file, What: fmt.Sprintf("line %d: match.uuid: a hub never keeps a machine's UUID: Talos derives the key of a disk encrypted with nodeID from it; name the machine by hostname, address, mac or serial", k.Line)})
					continue
				}
				walk(v, k.Value == "match")
			}
		case yaml.DocumentNode, yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c, false)
			}
		}
		// An alias is not followed: the parse refuses aliases.
	}
	walk(&root, false)
	return out
}

// Refuses says whether a hub refuses the text of a kept description now,
// as it would refuse a new save of it: key material anywhere, or a field
// where a cluster secret lives in a layer. A later hub may refuse more
// than the one that kept it. Of a description it can no longer read (one
// of an earlier release's base among them) each file is judged alone.
func Refuses(u Upload) bool {
	set := make(map[string][]byte, len(u.Files))
	for _, f := range u.Files {
		if len(intent.ScanRaw(f.Text)) > 0 {
			return true
		}
		set[f.Path] = []byte(f.Text)
	}
	if len(decodedProblems(u.File, set[u.File])) > 0 {
		return true
	}
	d, err := ParseWith(set[u.File], Files(set), nil)
	if err != nil {
		for _, f := range u.Files {
			if f.Path == u.File {
				continue
			}
			_, refused := intent.CheckDetailed(f.Text)
			for _, r := range refused {
				switch r.Part.Reason {
				case intent.ReasonSecretField, intent.ReasonRedactedPath, intent.ReasonKeyMaterial:
					return true
				}
			}
		}
		return false
	}
	for _, l := range d.Layers {
		if _, refused := checkSettings(l.Text); len(refused) > 0 {
			return true
		}
	}
	return false
}
