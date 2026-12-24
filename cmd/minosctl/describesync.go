package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
)

// pulledFile is where pull and push keep what the hub last said of the
// description in a directory: the version a push is made over. It holds no
// secret: a cluster id, a version and its tag, and the SHA-256 of each
// file written, by which the next pull tells a file edited here. For an
// export (the hub kept no description), it holds the intent's version the
// export was made from instead of a version and tag: the first push
// replaces that version and no other.
const pulledFile = ".minosd-description.json"

type pulled struct {
	Hub       string `json:"hub"`
	ClusterID string `json:"clusterId"`
	Version   int64  `json:"version,omitempty"`
	Etag      string `json:"etag,omitempty"`
	// Export marks the record of an export; IntentVersion is then the
	// intent's version it was made from, absent when there was none.
	Export        bool   `json:"export,omitempty"`
	IntentVersion *int64 `json:"intentVersion,omitempty"`
	// Files maps each path written to the SHA-256 of its text, in hex.
	// A record of an older minosctl has none.
	Files map[string]string `json:"files,omitempty"`
}

func digestOf(text []byte) string {
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

func readPulled(dir string) (*pulled, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if st, err := root.Lstat(pulledFile); err == nil && !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a plain file: remove it", pulledFile)
	}
	b, err := root.ReadFile(pulledFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p pulled
	if err := json.Unmarshal(b, &p); err != nil || p.ClusterID == "" || (p.Etag == "") != p.Export {
		return nil, fmt.Errorf("%s is not what minosctl writes: remove it, then pull", pulledFile)
	}
	// A path no pull writes is never removed on the record's word.
	for f := range p.Files {
		if pullable(f) != "" {
			return nil, fmt.Errorf("%s is not what minosctl writes: remove it, then pull", pulledFile)
		}
	}
	return &p, nil
}

// writePulled records the description's version and the digest of each
// of its files: what is in the directory after the pull or push.
func writePulled(dir, hub string, d *client.ClusterDescription) error {
	return writeRecord(dir, pulled{Hub: hub, ClusterID: d.ClusterId, Version: d.Version, Etag: d.Etag}, d.Files)
}

// writeExported records in dir that its files are the export of the
// intent's version v (nil: the cluster had no intent), with the digest
// of each, as a pull of a description does.
func writeExported(dir, hub, clusterID string, v *int64, files []client.DescriptionFile) error {
	return writeRecord(dir, pulled{Hub: hub, ClusterID: clusterID, Export: true, IntentVersion: v}, files)
}

// writeRecord writes rec with the digest of each file of files that has
// its text.
func writeRecord(dir string, rec pulled, files []client.DescriptionFile) error {
	rec.Files = map[string]string{}
	for _, f := range files {
		if f.Text != nil {
			rec.Files[f.Path] = digestOf([]byte(*f.Text))
		}
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeFresh(root, pulledFile, append(b, '\n'))
}

// intentSince says how the cluster's intent (now; nil when it has none)
// differs from the one an export was made from (was); "" when a push
// replaces no version the export was not made from. An intent deleted
// since is no loss: the push replaces nothing.
func intentSince(was, now *int64) string {
	switch {
	case now == nil:
		return ""
	case was == nil:
		return fmt.Sprintf("the cluster had no configuration when this directory was pulled (%s), and has version %d now", pulledFile, *now)
	case *was != *now:
		return fmt.Sprintf("the cluster's configuration is version %d now, and this directory holds the export of version %d (%s): a push would replace version %d, which you have not seen", *now, *was, pulledFile, *now)
	}
	return ""
}

// writeFresh writes a file inside root as a new plain file of mode 0644:
// a file there is replaced, never written through (its mode, an
// executable bit included, does not carry over), and anything that is not
// a plain file is refused.
func writeFresh(root *os.Root, name string, b []byte) error {
	if st, err := root.Lstat(name); err == nil {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("%s is not a plain file: not written", name)
		}
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// errNoText: the caller's role reads the description's paths only.
var errNoText = errors.New("you see the paths of the configuration files only: operators and admins of the cluster read them")

// pullable says why the hub's path cannot be written by a pull; "" when
// it can: a clean path inside the directory, with no hidden element.
func pullable(p string) string {
	switch {
	case !filepath.IsLocal(filepath.FromSlash(p)) || path.Clean(p) != p || strings.Contains(p, "\\"):
		return "is not a clean path inside the directory"
	case describe.Hidden(p):
		return "names a hidden file or directory"
	}
	return ""
}

// placeable says why a pull cannot put the hub's path p in root as it
// stands; "" when it can. Every directory on the way exists as a real
// directory or not at all, never as a link, and no other path of the
// same pull is one of those directories.
func placeable(root *os.Root, p string, all []client.DescriptionFile) string {
	elems := strings.Split(p, "/")
	for i := 1; i < len(elems); i++ {
		dir := strings.Join(elems[:i], "/")
		for _, o := range all {
			if o.Path == dir {
				return fmt.Sprintf("%s is also one of the configuration files", dir)
			}
		}
		st, err := root.Lstat(filepath.FromSlash(dir))
		switch {
		case errors.Is(err, os.ErrNotExist):
			return ""
		case err != nil:
			return err.Error()
		case !st.IsDir():
			return fmt.Sprintf("%s is there and is not a directory", dir)
		}
	}
	st, err := root.Lstat(filepath.FromSlash(p))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ""
	case err != nil:
		return err.Error()
	case !st.Mode().IsRegular():
		return "is there and is not a plain file"
	}
	return ""
}

// oneByCase names two paths of files that differ in letter case only, or
// of which one is then a directory of the other; "" when there are none.
func oneByCase(files []client.DescriptionFile) (a, b string) {
	within := func(p, dir string) bool {
		return len(p) > len(dir) && p[len(dir)] == '/' && strings.EqualFold(p[:len(dir)], dir)
	}
	for i, f := range files {
		for _, o := range files[:i] {
			if strings.EqualFold(f.Path, o.Path) || within(f.Path, o.Path) || within(o.Path, f.Path) {
				return o.Path, f.Path
			}
		}
	}
	return "", ""
}

// foldsCase reports whether the file system of root takes names that
// differ in letter case only for one, as those of macOS and Windows do. It
// is asked with a file that is removed again.
func foldsCase(root *os.Root) (bool, error) {
	const probe = ".minosd-case"
	if err := writeFresh(root, probe, nil); err != nil {
		return false, err
	}
	_, err := root.Lstat(strings.ToUpper(probe))
	return err == nil, root.Remove(probe)
}

// oneFile reports whether two names in root are one file.
func oneFile(root *os.Root, a, b string) bool {
	x, err := root.Lstat(filepath.FromSlash(a))
	if err != nil {
		return false
	}
	y, err := root.Lstat(filepath.FromSlash(b))
	return err == nil && os.SameFile(x, y)
}

// pathsJudged refuses files of which one has a path a pull does not write.
func pathsJudged(files []client.DescriptionFile) error {
	for _, f := range files {
		if why := pullable(f.Path); why != "" {
			return fmt.Errorf("the hub names a file %q that %s: nothing written", printable(f.Path), why)
		}
	}
	return nil
}

// placesJudged refuses files root cannot take as it stands.
func placesJudged(root *os.Root, files []client.DescriptionFile) error {
	for _, f := range files {
		if why := placeable(root, f.Path, files); why != "" {
			return fmt.Errorf("%s: %s: nothing written", printable(f.Path), why)
		}
	}
	a, b := oneByCase(files)
	if a == "" {
		return nil
	}
	folds, err := foldsCase(root)
	if err == nil && folds {
		err = fmt.Errorf("the configuration has the files %s and %s, which this file system takes for one name: nothing written. Pull on one that keeps letter case apart, or rename one of the two there", printable(a), printable(b))
	}
	return err
}

// writeAll writes every file, its directories made.
func writeAll(root *os.Root, files []client.DescriptionFile) error {
	for _, f := range files {
		if dir := path.Dir(f.Path); dir != "." {
			if err := root.MkdirAll(filepath.FromSlash(dir), 0o755); err != nil {
				return err
			}
		}
		if err := writeFresh(root, filepath.FromSlash(f.Path), []byte(*f.Text)); err != nil {
			return err
		}
	}
	return nil
}

// placeFresh writes files in dir, made when it is not there: every path
// judged first, as a pull judges them.
func placeFresh(dir string, files []client.DescriptionFile) error {
	for _, f := range files {
		if f.Text == nil {
			return errNoText
		}
	}
	if err := pathsJudged(files); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := placesJudged(root, files); err != nil {
		return err
	}
	return writeAll(root, files)
}

// pullPlan is what a pull does to the files already in its directory,
// besides writing the hub's: the files the last pull wrote, unedited,
// that the hub no longer names go; those edited stay; and every file
// whose text would be lost is a refusal, unless the pull is forced.
type pullPlan struct {
	remove   []string
	kept     []string
	refusals []string
}

// planPull compares the directory with the record of the last pull and
// with the files the hub names. Without a record, anything in the
// directory but hidden entries (.git, .gitignore: a pull writes no hidden
// path) is a refusal: nothing tells what a pull wrote there.
func planPull(root *os.Root, last *pulled, files []client.DescriptionFile) (pullPlan, error) {
	var plan pullPlan
	if last == nil {
		f, err := root.Open(".")
		if err != nil {
			return plan, err
		}
		names, err := f.Readdirnames(-1)
		f.Close()
		if err != nil {
			return plan, err
		}
		slices.Sort(names)
		for _, n := range names {
			if !describe.Hidden(n) {
				plan.refusals = append(plan.refusals, n+": here, and the directory holds no record of a pull ("+pulledFile+")")
			}
		}
		return plan, nil
	}
	named := map[string]bool{}
	for _, f := range files {
		named[f.Path] = true
	}
	// A file renamed by letter case only is still the one the last pull
	// wrote, where the file system takes both names for one: it is
	// replaced under the new name, and not removed under the old one.
	was := map[string]string{}
	recased := map[string]bool{}
	for p := range last.Files {
		for _, f := range files {
			if !named[p] && strings.EqualFold(p, f.Path) && oneFile(root, p, f.Path) {
				was[f.Path], recased[p] = p, true
			}
		}
	}
	for _, f := range files {
		b, err := root.ReadFile(filepath.FromSlash(f.Path))
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return plan, err
		case string(b) == *f.Text:
			continue
		}
		wrote := f.Path
		if p, ok := was[wrote]; ok {
			wrote = p
		}
		switch d, ok := last.Files[wrote]; {
		case !ok:
			plan.refusals = append(plan.refusals, f.Path+": not written by the last pull")
		case d != digestOf(b):
			plan.refusals = append(plan.refusals, f.Path+": edited since the last pull")
		}
	}
	var gone []string
	for p := range last.Files {
		if !named[p] && !recased[p] {
			gone = append(gone, p)
		}
	}
	slices.Sort(gone)
	for _, p := range gone {
		st, err := root.Lstat(filepath.FromSlash(p))
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return plan, err
		}
		// Removed only as a plain file reached through real directories,
		// with the text the last pull wrote.
		edited := !st.Mode().IsRegular() || placeable(root, p, nil) != ""
		if !edited {
			b, err := root.ReadFile(filepath.FromSlash(p))
			if err != nil {
				return plan, err
			}
			edited = digestOf(b) != last.Files[p]
		}
		if edited {
			plan.kept = append(plan.kept, p)
			plan.refusals = append(plan.refusals, p+": edited since the last pull, and cluster.yaml no longer names it")
		} else {
			plan.remove = append(plan.remove, p)
		}
	}
	return plan, nil
}

// localUpload reads the files a push sends: the description file by its
// own name, then each layer file in the order the layers first name it,
// as written (variables not set: the hub sets them from the file).
func localUpload(file string, d *describe.Description) (describe.Upload, error) {
	u := describe.Upload{File: filepath.Base(file)}
	b, err := describe.ReadOnce(file)
	if err != nil {
		return u, err
	}
	text, err := sentText(u.File, b)
	if err != nil {
		return u, err
	}
	u.Files = append(u.Files, describe.UploadFile{Path: u.File, Text: text})
	for _, p := range d.Paths(u.File)[1:] {
		b, err := describe.ReadInside(d.Dir, p)
		if err != nil {
			return u, fmt.Errorf("%s: %v", p, err)
		}
		text, err := sentText(p, b)
		if err != nil {
			return u, err
		}
		u.Files = append(u.Files, describe.UploadFile{Path: p, Text: text})
	}
	return u, nil
}

func writeOf(u describe.Upload) client.ClusterDescriptionWrite {
	w := client.ClusterDescriptionWrite{File: u.File, Files: make([]client.DescriptionFile, len(u.Files))}
	for i, f := range u.Files {
		text := f.Text
		w.Files[i] = client.DescriptionFile{Path: f.Path, Text: &text}
	}
	return w
}

// fileChanges says how the hub's description differs from the files a push
// would send: one line per file that differs, none when they are the same.
func fileChanges(local describe.Upload, hub *client.ClusterDescription) []string {
	if hub == nil {
		return []string{"minosd has no configuration files for the cluster: a push saves these " + fmt.Sprint(len(local.Files)) + " files"}
	}
	kept := map[string]string{}
	for _, f := range hub.Files {
		if f.Text != nil {
			kept[f.Path] = *f.Text
		}
	}
	var out []string
	if hub.File != local.File {
		out = append(out, fmt.Sprintf("the main file: %s in minosd, %s here", hub.File, local.File))
	}
	sent := map[string]bool{}
	for _, f := range local.Files {
		sent[f.Path] = true
		switch was, ok := kept[f.Path]; {
		case !ok:
			out = append(out, f.Path+": added")
		case was != f.Text:
			out = append(out, f.Path+": changed")
		}
	}
	for _, f := range hub.Files {
		if !sent[f.Path] {
			out = append(out, f.Path+": removed")
		}
	}
	return out
}

// hubDescription reads a cluster's description; nil when it has none.
func hubDescription(ctx context.Context, c *client.ClientWithResponses, clusterID string) (*client.ClusterDescription, error) {
	r, err := c.GetClusterDescriptionWithResponse(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return nil, e
	}
	switch {
	case r.StatusCode() == http.StatusNotFound:
		// No description, or no such cluster: the cluster's read says which.
		cl, err := c.GetClusterWithResponse(ctx, clusterID)
		switch {
		case err != nil:
			return nil, err
		case cl.StatusCode() == http.StatusNotFound:
			return nil, fmt.Errorf("the hub has no cluster %s", printable(clusterID))
		case cl.StatusCode() != http.StatusOK:
			return nil, fmt.Errorf("the hub answered %d", cl.StatusCode())
		}
		return nil, nil
	case r.StatusCode() == http.StatusForbidden:
		return nil, errors.New("you may not read this cluster's configuration (403)")
	case r.StatusCode() != http.StatusOK || r.JSON200 == nil:
		return nil, fmt.Errorf("the hub answered %d", r.StatusCode())
	}
	for _, f := range r.JSON200.Files {
		if f.Text == nil {
			return nil, errNoText
		}
	}
	return r.JSON200, nil
}

func runDescribePull(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config pull", "minosctl config pull writes the cluster's configuration files, as saved in minosd, to a directory.", stderr)
	var hub hubFlags
	var clusterID, out string
	var force bool
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.StringVar(&out, "out", "", "the `directory` to write the files to")
	fs.BoolVar(&force, "force", false, "replace files in the directory that the last pull did not write as they are")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("config pull", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "" || out == "":
		return fail(2, errors.New("--cluster-id and --out are required"))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, intentTimeout)
	defer cancel()
	d, err := hubDescription(ctx, c, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("%s: %w", base, err))
	}
	// With no description on the hub, the export of the cluster's intent
	// is written instead: files to review, of no version of the hub's.
	var ex *client.DescriptionExport
	var files []client.DescriptionFile
	if d == nil {
		if ex, err = hubExport(ctx, c, clusterID); err != nil {
			return fail(1, fmt.Errorf("%s: %w", base, err))
		}
		files = ex.Files
	} else {
		files = d.Files
	}
	// Every path is judged before anything is written.
	if err := pathsJudged(files); err != nil {
		return fail(1, err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fail(1, err)
	}
	last, err := readPulled(out)
	switch {
	case err != nil:
		return fail(1, err)
	case last != nil && last.ClusterID != clusterID:
		return fail(1, fmt.Errorf("%s holds the configuration files of cluster %s: pull into another directory", out, printable(last.ClusterID)))
	case last != nil && !last.Export && ex != nil:
		return fail(1, fmt.Errorf("minosd has no configuration files for the cluster now, and %s holds some pulled before: pull an export into another directory", out))
	}
	// Through the directory itself: a path the hub names never leads out
	// of it, also by a symbolic link already there.
	root, err := os.OpenRoot(out)
	if err != nil {
		return fail(1, err)
	}
	defer root.Close()
	// What is already there is judged before anything is written too: a
	// directory on the way that is a link (`layers -> .git`) or a file,
	// a file where a plain file goes that is not one.
	if err := placesJudged(root, files); err != nil {
		return fail(1, err)
	}
	// Nothing edited here is lost unless asked: a file the hub names is
	// replaced, and one it no longer names removed, only as the last pull
	// wrote it.
	plan, err := planPull(root, last, files)
	if err != nil {
		return fail(1, err)
	}
	if len(plan.refusals) > 0 && !force {
		fmt.Fprintf(stderr, "minosctl config pull: %s holds what this pull would lose; nothing written:\n", out)
		for _, r := range plan.refusals {
			fmt.Fprintf(stderr, "  %s\n", printable(r))
		}
		fmt.Fprintln(stderr, "Keep your changes elsewhere, or pull into an empty directory; --force replaces them (an edited file that cluster.yaml no longer names stays)")
		return 1
	}
	if err := writeAll(root, files); err != nil {
		return fail(1, err)
	}
	for _, p := range plan.remove {
		if err := root.Remove(filepath.FromSlash(p)); err != nil {
			return fail(1, err)
		}
		fmt.Fprintf(stdout, "removed %s: cluster.yaml no longer names it\n", printable(p))
	}
	for _, p := range plan.kept {
		fmt.Fprintf(stdout, "kept %s: edited here, and cluster.yaml no longer names it\n", printable(p))
	}
	if ex != nil {
		from := "its machines and versions only: the cluster has no configuration in minosd"
		if ex.IntentVersion != nil {
			from = fmt.Sprintf("configuration version %d", *ex.IntentVersion)
		}
		if err := writeExported(out, base, clusterID, ex.IntentVersion, files); err != nil {
			return fail(1, err)
		}
		only := "only while the cluster still has none"
		if ex.IntentVersion != nil {
			only = fmt.Sprintf("only while it is still version %d", *ex.IntentVersion)
		}
		fmt.Fprintf(stdout, "minosd has no configuration files for the cluster: wrote an export (%s), %d files, in %s. Review it; its first push replaces the cluster's configuration, %s (push --replace-config)\n", from, len(files), out, only)
		if ex.Partial {
			fmt.Fprintln(stdout, "partial: not exported:")
			for _, o := range ex.Omitted {
				fmt.Fprintf(stdout, "  - %s\n", printable(o.Detail))
			}
		}
		return 0
	}
	if err := writePulled(out, base, d); err != nil {
		return fail(1, err)
	}
	fmt.Fprintf(stdout, "%s: version %d, %d files, in %s\n", d.Name, d.Version, len(d.Files), out)
	return 0
}

// hubExport reads the export of the cluster's intent, every file with its
// text.
func hubExport(ctx context.Context, c *client.ClientWithResponses, clusterID string) (*client.DescriptionExport, error) {
	r, err := c.GetClusterDescriptionExportWithResponse(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return nil, e
	}
	switch {
	case r.StatusCode() == http.StatusForbidden:
		return nil, errors.New("you may not read this cluster's configuration (403)")
	case r.StatusCode() == http.StatusConflict && r.ApplicationproblemJSON409 != nil && r.ApplicationproblemJSON409.Detail != nil:
		return nil, fmt.Errorf("the cluster has no configuration files, and minosd cannot export its configuration: %s", printable(*r.ApplicationproblemJSON409.Detail))
	case r.StatusCode() != http.StatusOK || r.JSON200 == nil:
		return nil, fmt.Errorf("the cluster has no configuration files, and minosd answered %d to the export", r.StatusCode())
	}
	for _, f := range r.JSON200.Files {
		if f.Text == nil {
			return nil, errNoText
		}
	}
	return r.JSON200, nil
}

func runDescribePush(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config push", "minosctl config push saves cluster.yaml and the files of patches it names in minosd, as written.", stderr)
	var hub hubFlags
	var clusterID, file string
	var force, replaceIntent, allowErrors bool
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.StringVar(&file, "f", "", "the cluster.yaml `file`")
	fs.BoolVar(&allowErrors, "allow-errors", false, "save it although the check found a machine that cannot take its settings")
	fs.BoolVar(&force, "force", false, "replace the files in minosd whatever version they are; on the first push of an export, the configuration whatever version it is")
	const replaces = "on the first push, replace the cluster's configuration that was not made from files"
	fs.BoolVar(&replaceIntent, "replace-config", false, replaces)
	fs.BoolVar(&replaceIntent, "replace-intent", false, "the former name of --replace-config")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("config push", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "" || file == "":
		return fail(2, errors.New("--cluster-id and -f are required"))
	}
	// Checked here first, with the hub's own check of what it keeps:
	// nothing is sent when it is refused.
	d, err := describe.Load(file, nil)
	if err != nil {
		fmt.Fprintf(stderr, "minosctl config push: %s is refused:\n%s\n", file, indent(err))
		return 1
	}
	u, err := localUpload(file, d)
	if err != nil {
		return fail(1, err)
	}
	if _, problems, err := describe.CheckUpload(ctx, u); err != nil {
		return fail(1, err)
	} else if len(problems) > 0 {
		fmt.Fprintf(stderr, "minosctl config push: these files are refused; nothing was sent:\n%s\n", indent(problems))
		return 1
	}
	last, err := readPulled(d.Dir)
	if err != nil {
		return fail(1, err)
	}
	if last != nil && last.ClusterID != clusterID {
		return fail(1, fmt.Errorf("%s says this directory was pulled from cluster %s: push it there, or remove the file", pulledFile, printable(last.ClusterID)))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	if last != nil && last.Hub != "" && last.Hub != base {
		return fail(1, fmt.Errorf("%s says this directory was pulled from the hub at %s: push it there, or remove the file", pulledFile, printable(last.Hub)))
	}
	ctx, cancel := context.WithTimeout(ctx, intentTimeout)
	defer cancel()
	etag := ""
	switch {
	case last != nil && !force:
		etag = last.Etag
	default:
		now, err := hubDescription(ctx, c, clusterID)
		if err != nil {
			return fail(1, fmt.Errorf("%s: %w", base, err))
		}
		switch {
		case now != nil && !force:
			return fail(1, fmt.Errorf("minosd has configuration files of the cluster (version %d) that were not pulled here: pull them first, or push --force to replace them", now.Version))
		case now != nil:
			etag = now.Etag
		}
	}
	switch ch, err := hubCheck(ctx, c, clusterID, u); {
	case errors.Is(err, errNoCheck):
	case err != nil && !allowErrors:
		return fail(1, fmt.Errorf("nothing was saved, the files were not checked: %w", err))
	case err != nil:
		fmt.Fprintf(stderr, "warning: the files were not checked: %v\n", err)
	default:
		if errs := sayCheck(stderr, ch, d); errs > 0 && !allowErrors {
			return fail(1, fmt.Errorf("nothing was saved: %s, so this version can't be applied. Push with --allow-errors to save it all the same", counted(errs, "error")))
		}
	}
	var saved *client.ClusterDescription
	var status int
	var refused *client.DescriptionProblem
	var body []byte
	if etag == "" {
		// The first push makes the cluster's intent the description's
		// rendering: an intent written apart is replaced only when asked.
		// Only a clear "no intent" goes on without the flag: an answer that
		// says neither is no ground to replace one.
		in, err := c.GetClusterIntentWithResponse(ctx, clusterID)
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		// An export replaces the intent's version it was made from and no
		// later one: a version a colleague saved since is not replaced
		// unread. Read, then created: the hub's create takes no version of
		// the intent to match, so a save between the two is not caught.
		if last != nil && last.Export && !force {
			var now *int64
			switch {
			case in.JSON200 != nil:
				now = &in.JSON200.Version
			case in.StatusCode() == http.StatusNotFound:
			default:
				if e := refusedCredential(in.StatusCode()); e != nil {
					return fail(1, e)
				}
				return fail(1, fmt.Errorf("could not read the cluster's configuration from minosd at %s (%d): push again later", base, in.StatusCode()))
			}
			if why := intentSince(last.IntentVersion, now); why != "" {
				return fail(1, fmt.Errorf("%s. Pull the export again into another directory and carry your changes over, or push with --replace-config --force to replace it", why))
			}
		}
		switch {
		case replaceIntent || in.StatusCode() == http.StatusNotFound:
		case in.JSON200 != nil:
			return fail(1, fmt.Errorf("the cluster has a configuration (version %d) not made from files: a push replaces it with these files. Push with --replace-config to replace it; its versions stay in the history", in.JSON200.Version))
		default:
			if e := refusedCredential(in.StatusCode()); e != nil {
				return fail(1, e)
			}
			return fail(1, fmt.Errorf("could not read the cluster's configuration from minosd at %s (%d): push again later, or with --replace-config", base, in.StatusCode()))
		}
		key := rand.Text()
		r, err := c.CreateClusterDescriptionWithResponse(ctx, clusterID, &client.CreateClusterDescriptionParams{IdempotencyKey: &key}, writeOf(u))
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		saved, status, refused, body = r.JSON201, r.StatusCode(), r.ApplicationproblemJSON422, r.Body
		if status == http.StatusConflict {
			// A conflict the hub gives a type says its own reason. One without a type
			// is a description saved since the push began.
			if p := r.ApplicationproblemJSON409; p != nil && p.Type != nil && *p.Type != "" && *p.Type != "about:blank" {
				if p.Detail != nil {
					return fail(1, fmt.Errorf("the hub refused it: %s", printable(*p.Detail)))
				}
				return fail(1, fmt.Errorf("the hub refused it (409, %s)", printable(*p.Type)))
			}
			return fail(1, errors.New("minosd has configuration files of the cluster now, saved since this push began: pull them first"))
		}
	} else {
		r, err := c.ReplaceClusterDescriptionWithResponse(ctx, clusterID, &client.ReplaceClusterDescriptionParams{IfMatch: `"` + etag + `"`}, writeOf(u))
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		saved, status, refused, body = r.JSON200, r.StatusCode(), r.ApplicationproblemJSON422, r.Body
		switch status {
		case http.StatusPreconditionFailed:
			return fail(1, fmt.Errorf("the files in minosd changed since your pull (version %d here): pull again and merge, or push --force to replace it", lastVersion(last)))
		case http.StatusNotFound:
			return fail(1, errors.New("minosd has no configuration files for the cluster now (deleted since your pull), or no such cluster: remove "+pulledFile+" and push again"))
		case http.StatusConflict:
			detail := "the cluster's configuration cannot be made from these files"
			if p := r.ApplicationproblemJSON409; p != nil && p.Detail != nil {
				detail = *p.Detail
			}
			return fail(1, fmt.Errorf("the hub refused it: %s", printable(detail)))
		}
	}
	if e := refusedCredential(status); e != nil {
		return fail(1, e)
	}
	switch {
	case status == http.StatusUnprocessableEntity && refused != nil && refused.Problems != nil:
		fmt.Fprintf(stderr, "minosctl config push: minosd refused the files:\n")
		fmt.Fprintln(stderr, problemLines(*refused.Problems))
		return 1
	case status == http.StatusForbidden:
		return fail(1, errors.New("you may not change this cluster's configuration: operators and admins of the cluster may (403)"))
	case saved == nil:
		return fail(1, fmt.Errorf("the hub answered %d: %s", status, printable(string(body))))
	}
	if err := writePulled(d.Dir, base, saved); err != nil {
		return fail(1, fmt.Errorf("the files were saved as version %d, but the record of it here, %s, could not be written: %v. Pull into another directory before the next push", saved.Version, pulledFile, err))
	}
	if last != nil && last.Version == saved.Version {
		fmt.Fprintf(stdout, "%s: unchanged, version %d\n", saved.Name, saved.Version)
	} else {
		fmt.Fprintf(stdout, "%s: saved as version %d, %d files; it is the cluster's configuration now\n", saved.Name, saved.Version, len(saved.Files))
	}
	sayUpgradesWaiting(ctx, c, clusterID, d, stdout)
	return 0
}

// sayUpgradesWaiting says each version of the description newer than the
// cluster runs: a push starts no upgrade. Nothing when the cluster cannot
// be read: the push is done either way.
func sayUpgradesWaiting(ctx context.Context, c *client.ClientWithResponses, clusterID string, d *describe.Description, stdout io.Writer) {
	resp, err := c.GetClusterWithResponse(ctx, clusterID)
	if err != nil || resp.JSON200 == nil {
		return
	}
	talos, kube := seenOf(resp.JSON200.Observed)
	for _, p := range describe.PlanVersions(d, talos, kube) {
		if p.Verdict == describe.Upgrade {
			fmt.Fprintf(stdout, "%s: %s -> %s, %s\n", kindName(p.Kind), p.Runs, p.Declared, upgradeWaits)
		}
	}
}

// upgradeWaits ends a line of plan or push that names an upgrade.
const upgradeWaits = "a person starts it in the console"

func lastVersion(p *pulled) int64 {
	if p == nil {
		return 0
	}
	return p.Version
}

// runDescribeDelete deletes the cluster's description on the hub, the
// version the person names and no other: the version is read, compared
// with --version, and the delete carries that read's etag, so a version
// saved in between gets 412 and stays. Nothing changes in the cluster, and
// the intent stays as last rendered; it can then be edited again.
func runDescribeDelete(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config delete", "minosctl config delete deletes the cluster's configuration files in minosd, so that its configuration can be edited again, in the console or through the API.", stderr)
	var hub hubFlags
	var clusterID string
	var version int64
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.Int64Var(&version, "version", 0, "the `version` of the files to delete, as config pull or the console shows it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("config delete", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "" || version < 1:
		return fail(2, errors.New("--cluster-id and --version are required: the version is the one config pull or the console shows"))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, intentTimeout)
	defer cancel()
	d, err := hubDescription(ctx, c, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("%s: %w", base, err))
	}
	switch {
	case d == nil:
		return fail(1, errors.New("the cluster has no configuration files in minosd: nothing to delete"))
	case d.Version != version:
		return fail(1, fmt.Errorf("the files in minosd are version %d, not %d: read them again (config pull) and name the version you mean", d.Version, version))
	}
	tag := `"` + d.Etag + `"`
	r, err := c.DeleteClusterDescriptionWithResponse(ctx, clusterID, &client.DeleteClusterDescriptionParams{IfMatch: &tag})
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch r.StatusCode() {
	case http.StatusNoContent:
	case http.StatusPreconditionFailed:
		return fail(1, fmt.Errorf("the files changed since they were read (a version after %d was saved): nothing deleted", version))
	case http.StatusNotFound:
		return fail(1, errors.New("the files were deleted in between: nothing to delete"))
	case http.StatusForbidden:
		return fail(1, errors.New("you may not delete this cluster's configuration files (403): an operator of the cluster may"))
	case http.StatusConflict:
		if p := r.ApplicationproblemJSON409; p != nil && p.Detail != nil {
			return fail(1, fmt.Errorf("the hub refused it: %s", printable(*p.Detail)))
		}
		return fail(1, errors.New("the hub refused it (409)"))
	default:
		return fail(1, fmt.Errorf("the hub answered %d", r.StatusCode()))
	}
	fmt.Fprintf(stdout, "%s: configuration files, version %d, deleted; the configuration stays as it was and can be edited again\n", printable(clusterID), version)
	return 0
}
