package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
)

// pulledFile is where pull and push keep what the hub last said of the
// description in a directory: the version a push is made over. It holds no
// secret: a cluster id, a version and its tag.
const pulledFile = ".minosd-description.json"

type pulled struct {
	ClusterID string `json:"clusterId"`
	Version   int64  `json:"version"`
	Etag      string `json:"etag"`
}

func readPulled(dir string) (*pulled, error) {
	b, err := os.ReadFile(filepath.Join(dir, pulledFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p pulled
	if err := json.Unmarshal(b, &p); err != nil || p.Etag == "" {
		return nil, fmt.Errorf("%s is not what minosctl writes: remove it, then pull", pulledFile)
	}
	return &p, nil
}

func writePulled(dir string, d *client.ClusterDescription) error {
	b, err := json.MarshalIndent(pulled{ClusterID: d.ClusterId, Version: d.Version, Etag: d.Etag}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, pulledFile), append(b, '\n'), 0o644)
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
	u.Files = append(u.Files, describe.UploadFile{Path: u.File, Text: string(b)})
	for _, p := range d.Paths(u.File)[1:] {
		b, err := describe.ReadInside(d.Dir, p)
		if err != nil {
			return u, fmt.Errorf("%s: %v", p, err)
		}
		u.Files = append(u.Files, describe.UploadFile{Path: p, Text: string(b)})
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
		return []string{"the hub has no description of the cluster: a push saves these " + fmt.Sprint(len(local.Files)) + " files"}
	}
	kept := map[string]string{}
	for _, f := range hub.Files {
		if f.Text != nil {
			kept[f.Path] = *f.Text
		}
	}
	var out []string
	if hub.File != local.File {
		out = append(out, fmt.Sprintf("the description file: %s on the hub, %s here", hub.File, local.File))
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
		return nil, errors.New("you may not read this cluster's description (403)")
	case r.StatusCode() != http.StatusOK || r.JSON200 == nil:
		return nil, fmt.Errorf("the hub answered %d", r.StatusCode())
	}
	for _, f := range r.JSON200.Files {
		if f.Text == nil {
			return nil, errors.New("the hub gives you the description's paths only: operators and admins of the cluster read its files")
		}
	}
	return r.JSON200, nil
}

func runDescribePull(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe pull", "minosctl describe pull writes the cluster's description, as the hub keeps it, to a directory.", stderr)
	var hub hubFlags
	var clusterID, out string
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.StringVar(&out, "out", "", "the `directory` to write the files to")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := commandFail("describe pull", stderr)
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
	if d == nil {
		return fail(1, errors.New("the cluster has no description on the hub: push one"))
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fail(1, err)
	}
	// Through the directory itself: a path the hub names never leads out
	// of it, also by a symbolic link already there.
	root, err := os.OpenRoot(out)
	if err != nil {
		return fail(1, err)
	}
	defer root.Close()
	for _, f := range d.Files {
		if !filepath.IsLocal(filepath.FromSlash(f.Path)) || path.Clean(f.Path) != f.Path {
			return fail(1, fmt.Errorf("the hub names a file %q outside the directory", printable(f.Path)))
		}
		if dir := path.Dir(f.Path); dir != "." {
			if err := root.MkdirAll(filepath.FromSlash(dir), 0o755); err != nil {
				return fail(1, err)
			}
		}
		if err := root.WriteFile(filepath.FromSlash(f.Path), []byte(*f.Text), 0o644); err != nil {
			return fail(1, err)
		}
	}
	if err := writePulled(out, d); err != nil {
		return fail(1, err)
	}
	fmt.Fprintf(stdout, "%s: version %d, %d files, in %s\n", d.Name, d.Version, len(d.Files), out)
	return 0
}

func runDescribePush(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe push", "minosctl describe push saves a description and its layer files on the hub, as written.", stderr)
	var hub hubFlags
	var clusterID, file string
	var force bool
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.StringVar(&file, "f", "", "the description `file`")
	fs.BoolVar(&force, "force", false, "replace the hub's description whatever version it is")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := commandFail("describe push", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "" || file == "":
		return fail(2, errors.New("--cluster-id and -f are required"))
	}
	// Checked here first, as the hub checks it: nothing is sent when it is
	// refused.
	d := describeLoad(ctx, file, "", stderr)
	if d == nil {
		return 1
	}
	u, err := localUpload(file, d)
	if err != nil {
		return fail(1, err)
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
			return fail(1, fmt.Errorf("the hub has a description of the cluster (version %d) that was not pulled here: pull it first, or push --force to replace it", now.Version))
		case now != nil:
			etag = now.Etag
		}
	}
	var saved *client.ClusterDescription
	var status int
	var refused *client.DescriptionProblem
	var body []byte
	if etag == "" {
		key := rand.Text()
		r, err := c.CreateClusterDescriptionWithResponse(ctx, clusterID, &client.CreateClusterDescriptionParams{IdempotencyKey: &key}, writeOf(u))
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		saved, status, refused, body = r.JSON201, r.StatusCode(), r.ApplicationproblemJSON422, r.Body
		if status == http.StatusConflict {
			return fail(1, errors.New("the hub has a description of the cluster now, saved since this push began: pull it first"))
		}
	} else {
		r, err := c.ReplaceClusterDescriptionWithResponse(ctx, clusterID, &client.ReplaceClusterDescriptionParams{IfMatch: `"` + etag + `"`}, writeOf(u))
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		saved, status, refused, body = r.JSON200, r.StatusCode(), r.ApplicationproblemJSON422, r.Body
		switch status {
		case http.StatusPreconditionFailed:
			return fail(1, fmt.Errorf("the description on the hub changed since your pull (version %d here): pull again and merge, or push --force to replace it", lastVersion(last)))
		case http.StatusNotFound:
			return fail(1, errors.New("the hub has no description of the cluster now (deleted since your pull), or no such cluster: remove "+pulledFile+" and push again"))
		}
	}
	if e := refusedCredential(status); e != nil {
		return fail(1, e)
	}
	switch {
	case status == http.StatusUnprocessableEntity && refused != nil && refused.Problems != nil:
		fmt.Fprintf(stderr, "minosctl describe push: the hub refused the description:\n")
		for _, p := range *refused.Problems {
			w := ""
			if p.Where != nil {
				w = printable(*p.Where) + ": "
			}
			fmt.Fprintf(stderr, "  %s%s\n", w, printable(p.What))
		}
		return 1
	case status == http.StatusForbidden:
		return fail(1, errors.New("you may not change this cluster's description: operators and admins of the cluster may (403)"))
	case saved == nil:
		return fail(1, fmt.Errorf("the hub answered %d: %s", status, printable(string(body))))
	}
	if err := writePulled(d.Dir, saved); err != nil {
		return fail(1, err)
	}
	if last != nil && last.Version == saved.Version {
		fmt.Fprintf(stdout, "%s: unchanged, version %d\n", saved.Name, saved.Version)
	} else {
		fmt.Fprintf(stdout, "%s: saved as version %d, %d files\n", saved.Name, saved.Version, len(saved.Files))
	}
	return 0
}

func lastVersion(p *pulled) int64 {
	if p == nil {
		return 0
	}
	return p.Version
}
