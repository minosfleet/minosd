package describe

import (
	"context"
	"fmt"
	"path"
	"slices"
	"unicode/utf8"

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
	MaxUploadFiles = 1 + 100
	MaxUploadBytes = 1 << 20
	MaxUploadPath  = 1024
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
//   - every layer as Check judges it, Talos's warnings aside;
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
	for i, m := range d.Machines {
		if m.Match.Key == "uuid" {
			add(joinWhere(u.File, fmt.Sprintf("spec.machines[%d].match.uuid", i)),
				"a hub never keeps a machine's UUID: Talos derives the key of a disk encrypted with nodeID from it; name the machine by hostname, address, mac or serial")
		}
	}
	problems, _, err := Check(ctx, d)
	if err != nil {
		return nil, nil, err
	}
	out = append(out, problems...)
	if len(out) > 0 {
		return nil, out, nil
	}
	return d, nil, nil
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

// Refuses says whether a hub refuses the text of a kept description now,
// as it would refuse a new save of it: key material anywhere, or a field
// where a cluster secret lives in a layer. A later hub may refuse more
// than the one that kept it; a description it can no longer read is
// judged by the scan of its files alone.
func Refuses(u Upload) bool {
	set := make(map[string][]byte, len(u.Files))
	for _, f := range u.Files {
		if len(intent.ScanRaw(f.Text)) > 0 {
			return true
		}
		set[f.Path] = []byte(f.Text)
	}
	d, err := ParseWith(set[u.File], Files(set), nil)
	if err != nil {
		return false
	}
	for _, l := range d.Layers {
		if _, refused := intent.CheckDetailed(l.Text); len(refused) > 0 {
			return true
		}
	}
	return false
}
