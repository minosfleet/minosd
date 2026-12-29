//go:build devtool

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// image is one platform's image of a layout made for the test.
type image struct {
	arch       string
	user       string
	entrypoint []string
	files      map[string][]byte
	// modes gives a file, or a directory when its name has no body in
	// files, another mode and owner than ko's 0555 owned by 0:0.
	modes map[string]owned
	// later is a second layer, applied over the first.
	later []entry
}

// entry is one entry of a later layer.
type entry struct {
	name     string
	typ      byte
	mode     int64
	uid, gid int
	link     string
	pax      map[string]string
	body     []byte
}

// owned is a mode and an owner of a layer's entry.
type owned struct {
	mode     int64
	uid, gid int
}

// put writes a blob and returns its digest.
func put(t *testing.T, layout string, raw []byte) string {
	t.Helper()
	sum := sha256.Sum256(raw)
	name := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(layout, "blobs", "sha256", name), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + name
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// layoutOf writes an OCI layout in the shape ko writes: an index that names
// one index of the platforms' images.
func layoutOf(t *testing.T, images ...image) string {
	t.Helper()
	layout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(layout, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	var platforms []map[string]any
	for _, im := range images {
		var layer bytes.Buffer
		zw := gzip.NewWriter(&layer)
		tw := tar.NewWriter(zw)
		for name, o := range im.modes {
			if _, ok := im.files[name]; ok {
				continue
			}
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: o.mode, Uid: o.uid, Gid: o.gid, Typeflag: tar.TypeDir}); err != nil {
				t.Fatal(err)
			}
		}
		for name, body := range im.files {
			h := &tar.Header{Name: name, Mode: 0o555, Size: int64(len(body)), Typeflag: tar.TypeReg}
			if o, ok := im.modes[name]; ok {
				h.Mode, h.Uid, h.Gid = o.mode, o.uid, o.gid
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if tw.Close() != nil || zw.Close() != nil {
			t.Fatal("the layer cannot be written")
		}
		layers := []map[string]any{{"digest": put(t, layout, layer.Bytes())}}
		if len(im.later) != 0 {
			var second bytes.Buffer
			zw := gzip.NewWriter(&second)
			tw := tar.NewWriter(zw)
			for _, e := range im.later {
				h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Uid: e.uid, Gid: e.gid, Linkname: e.link, PAXRecords: e.pax, Size: int64(len(e.body))}
				if tw.WriteHeader(h) != nil {
					t.Fatalf("the entry %s cannot be written", e.name)
				}
				if _, err := tw.Write(e.body); err != nil {
					t.Fatal(err)
				}
			}
			if tw.Close() != nil || zw.Close() != nil {
				t.Fatal("the second layer cannot be written")
			}
			layers = append(layers, map[string]any{"digest": put(t, layout, second.Bytes())})
		}
		cfg := put(t, layout, marshal(t, map[string]any{"architecture": im.arch, "os": "linux",
			"config": map[string]any{"User": im.user, "Entrypoint": im.entrypoint}}))
		m := put(t, layout, marshal(t, map[string]any{"config": map[string]any{"digest": cfg}, "layers": layers}))
		platforms = append(platforms, map[string]any{"digest": m, "platform": map[string]any{"architecture": im.arch, "os": "linux"}})
	}
	top := put(t, layout, marshal(t, map[string]any{"manifests": platforms}))
	if err := os.WriteFile(filepath.Join(layout, "index.json"), marshal(t, map[string]any{"manifests": []map[string]any{{"digest": top}}}), 0o644); err != nil {
		t.Fatal(err)
	}
	return layout
}

// staticBinary builds a small static program for linux and the
// architecture.
func staticBinary(t *testing.T, arch string) []byte {
	t.Helper()
	return binaryOf(t, arch)
}

// binaryOf builds a small program for linux and the architecture, with
// the flags given.
func binaryOf(t *testing.T, arch string, flags ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/static\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "static")
	cmd := exec.Command("go", append(append([]string{"build"}, flags...), "-o", out, ".")...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, msg)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The check passes the image ko builds of the agent, and names everything
// that would make it another image.
func TestTheAgentsImage(t *testing.T) {
	amd, arm := staticBinary(t, "amd64"), staticBinary(t, "arm64")
	good := func() []image {
		return []image{
			{arch: "amd64", user: "50:50", entrypoint: []string{"/ko-app/minosd-agent"}, files: map[string][]byte{"ko-app/minosd-agent": amd, "etc/passwd": []byte("nonroot")}},
			{arch: "arm64", user: "50:50", entrypoint: []string{"/ko-app/minosd-agent"}, files: map[string][]byte{"ko-app/minosd-agent": arm}},
		}
	}
	if problems, n, err := check(layoutOf(t, good()...), ""); err != nil || len(problems) != 0 || n != 2 {
		t.Fatalf("the agent's image: %q, %d, %v", problems, n, err)
	}
	cases := map[string]struct {
		change func(ims []image) []image
		want   string
	}{
		"root":    {func(ims []image) []image { ims[0].user = "0"; return ims }, `linux/amd64 runs as the user "0"`},
		"no user": {func(ims []image) []image { ims[1].user = ""; return ims }, `linux/arm64 runs as the user ""`},
		// The base's user, as the image was before Talos 1.15's container.
		"the base's user": {func(ims []image) []image { ims[0].user = "65532"; return ims }, `linux/amd64 runs as the user "65532"`},
		// Talos 1.15 does not read /etc/passwd and refuses a user by name.
		"a user by name":  {func(ims []image) []image { ims[1].user = "nonroot"; return ims }, `linux/arm64 runs as the user "nonroot"`},
		"a group by name": {func(ims []image) []image { ims[0].user = "50:nonroot"; return ims }, `linux/amd64 runs as the user "50:nonroot"`},
		// Without a gid Talos leaves the group at the runtime's default, 0.
		"no group":          {func(ims []image) []image { ims[1].user = "50"; return ims }, `linux/arm64 runs as the user "50"`},
		"another command":   {func(ims []image) []image { ims[0].entrypoint = []string{"/bin/sh", "-c"}; return ims }, "linux/amd64 starts"},
		"a shell":           {func(ims []image) []image { ims[0].files["bin/sh"] = []byte("x"); return ims }, "linux/amd64 holds bin/sh"},
		"busybox":           {func(ims []image) []image { ims[1].files["usr/bin/busybox"] = []byte("x"); return ims }, "linux/arm64 holds usr/bin/busybox"},
		"the hub beside":    {func(ims []image) []image { ims[0].files["ko-app/minosd"] = amd; return ims }, "linux/amd64 holds ko-app/minosd beside the agent"},
		"no binary":         {func(ims []image) []image { delete(ims[0].files, "ko-app/minosd-agent"); return ims }, "linux/amd64 holds /ko-app/minosd-agent 0 times"},
		"not a program":     {func(ims []image) []image { ims[0].files["ko-app/minosd-agent"] = []byte("#!/bin/sh\n"); return ims }, "not an ELF file"},
		"the wrong machine": {func(ims []image) []image { ims[0].files["ko-app/minosd-agent"] = arm; return ims }, "built for EM_AARCH64"},
		// A position-independent executable has a dynamic section, and is
		// loaded by an interpreter where it names one: not what "static"
		// means for an image without a loader.
		"not static": {func(ims []image) []image {
			ims[0].files["ko-app/minosd-agent"] = binaryOf(t, "amd64", "-buildmode=pie")
			return ims
		}, "not static"},
		"one platform": {func(ims []image) []image { return ims[:1] }, `the image is built for "linux/amd64"`},
	}
	for name, c := range cases {
		problems, _, err := check(layoutOf(t, c.change(good())...), "")
		if err != nil || len(problems) != 1 || !strings.Contains(problems[0], c.want) {
			t.Errorf("%s: the check said %q, %v; want %q", name, problems, err, c.want)
		}
	}
}

// The binary's mode and owner, and its directory's, are read from the
// layer: uid 50 (the container Talos 1.15 runs) and uid 65532 (the pod of
// 1.13 and 1.14, from its manifest) must each be able to execute it and
// not to write it. The expected problems are counted by hand from the
// permission bits: owner's bits for the owning uid, group's for the
// owning gid, the others' for the rest.
func TestTheBinarysMode(t *testing.T) {
	amd, arm := staticBinary(t, "amd64"), staticBinary(t, "arm64")
	const bin = "ko-app/minosd-agent"
	imageWith := func(modes map[string]owned) []image {
		return []image{
			{arch: "amd64", user: "50:50", entrypoint: []string{"/" + bin}, files: map[string][]byte{bin: amd}, modes: modes},
			{arch: "arm64", user: "50:50", entrypoint: []string{"/" + bin}, files: map[string][]byte{bin: arm}},
		}
	}
	x50 := "linux/amd64: /ko-app/minosd-agent: uid 50 (the container Talos runs) cannot execute it"
	x65532 := "linux/amd64: /ko-app/minosd-agent: uid 65532 (the pod) cannot execute it"
	for _, c := range []struct {
		name  string
		modes map[string]owned
		want  []string // nil when the image passes
	}{
		{"ko's 0555 owned by root", map[string]owned{bin: {0o555, 0, 0}, "ko-app": {0o555, 0, 0}}, nil},
		{"0755 owned by root", map[string]owned{bin: {0o755, 0, 0}}, nil},
		// What the trial met: a 0700 file of root, copied with the
		// builder's umask 077.
		{"0700 owned by root", map[string]owned{bin: {0o700, 0, 0}}, []string{x50 + " (mode 0700, owner 0:0)", x65532 + " (mode 0700, owner 0:0)"}},
		{"0644 owned by root", map[string]owned{bin: {0o644, 0, 0}}, []string{x50 + " (mode 0644, owner 0:0)", x65532 + " (mode 0644, owner 0:0)"}},
		// The group's bits let gid 50 in; uid 65532 falls to the others'.
		{"0750 owned by 0:50", map[string]owned{bin: {0o750, 0, 50}}, []string{x65532 + " (mode 0750, owner 0:50)"}},
		// uid 50 owns it: the owner's bits, which write; and an owner may
		// change the mode.
		{"0755 owned by 50:50", map[string]owned{bin: {0o755, 50, 50}}, []string{
			"linux/amd64: /ko-app/minosd-agent: uid 50 (the container Talos runs) can write it (mode 0755, owner 50:50)",
			"linux/amd64: /ko-app/minosd-agent is owned by uid 50 (the container Talos runs), which may change its mode"}},
		{"0555 owned by 65532", map[string]owned{bin: {0o555, 65532, 65532}}, []string{
			"linux/amd64: /ko-app/minosd-agent is owned by uid 65532 (the pod), which may change its mode"}},
		{"setuid", map[string]owned{bin: {0o4555, 0, 0}}, []string{"linux/amd64: /ko-app/minosd-agent has a setuid or setgid bit (mode 4555)"}},
		{"setgid", map[string]owned{bin: {0o2555, 0, 0}}, []string{"linux/amd64: /ko-app/minosd-agent has a setuid or setgid bit (mode 2555)"}},
		{"the root 0700 owned by root", map[string]owned{"./": {0o700, 0, 0}}, []string{
			"linux/amd64: /: uid 50 (the container Talos runs) cannot execute it (mode 0700, owner 0:0)",
			"linux/amd64: /: uid 65532 (the pod) cannot execute it (mode 0700, owner 0:0)"}},
		{"0557 owned by root", map[string]owned{bin: {0o557, 0, 0}}, []string{
			"linux/amd64: /ko-app/minosd-agent: uid 50 (the container Talos runs) can write it (mode 0557, owner 0:0)",
			"linux/amd64: /ko-app/minosd-agent: uid 65532 (the pod) can write it (mode 0557, owner 0:0)"}},
		{"its directory 0700 owned by root", map[string]owned{"ko-app": {0o700, 0, 0}}, []string{
			"linux/amd64: /ko-app: uid 50 (the container Talos runs) cannot execute it (mode 0700, owner 0:0)",
			"linux/amd64: /ko-app: uid 65532 (the pod) cannot execute it (mode 0700, owner 0:0)"}},
	} {
		problems, _, err := check(layoutOf(t, imageWith(c.modes)...), "")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		sort.Strings(problems)
		want := append([]string(nil), c.want...)
		sort.Strings(want)
		if strings.Join(problems, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the check said\n  %s\nwant\n  %s", c.name, strings.Join(problems, "\n  "), strings.Join(want, "\n  "))
		}
	}
}

// The image is judged as the runtime unpacks it: a later layer that
// removes, replaces or hides the binary, or makes its directory something
// else, is refused, and so are file capabilities. The expected lines are
// written by hand from the OCI layer rules (".wh.NAME" removes NAME,
// ".wh..wh..opq" empties its directory, a non-directory replaces what was
// under its path).
func TestTheUnpackedImage(t *testing.T) {
	amd, arm := staticBinary(t, "amd64"), staticBinary(t, "arm64")
	const bin = "ko-app/minosd-agent"
	gone := "linux/amd64: /ko-app/minosd-agent is not in the unpacked image"
	notDir := "linux/amd64: /ko-app is not a directory"
	for _, c := range []struct {
		name  string
		files map[string][]byte // the first layer of linux/amd64, beside the binary
		later []entry
		want  []string
	}{
		{"a later layer that changes nothing there", nil, []entry{{name: "etc/x", typ: tar.TypeReg, mode: 0o644}}, nil},
		{"the directory whited out", nil, []entry{{name: ".wh.ko-app", typ: tar.TypeReg}}, []string{gone}},
		{"the binary whited out", nil, []entry{{name: "ko-app/.wh.minosd-agent", typ: tar.TypeReg}},
			[]string{"linux/amd64 holds ko-app/.wh.minosd-agent beside the agent", gone}},
		{"the directory made opaque", nil, []entry{{name: "ko-app/.wh..wh..opq", typ: tar.TypeReg}},
			[]string{"linux/amd64 holds ko-app/.wh..wh..opq beside the agent", gone}},
		{"the directory made a file", nil, []entry{{name: "ko-app", typ: tar.TypeReg, mode: 0o555}}, []string{notDir, gone}},
		{"the directory made a symlink", nil, []entry{{name: "ko-app", typ: tar.TypeSymlink, mode: 0o777, link: "/nowhere"}}, []string{notDir, gone}},
		{"the binary made a symlink", map[string][]byte{"agent": amd}, []entry{{name: bin, typ: tar.TypeSymlink, mode: 0o777, link: "/agent"}},
			[]string{"linux/amd64 holds /ko-app/minosd-agent 2 times", "linux/amd64: /ko-app/minosd-agent is not a regular file"}},
		{"the binary replaced", nil, []entry{{name: bin, typ: tar.TypeReg, mode: 0o555, body: amd}},
			[]string{"linux/amd64 holds /ko-app/minosd-agent 2 times"}},
		{"the root made 0700 later", nil, []entry{{name: "./", typ: tar.TypeDir, mode: 0o700}}, []string{
			"linux/amd64: /: uid 50 (the container Talos runs) cannot execute it (mode 0700, owner 0:0)",
			"linux/amd64: /: uid 65532 (the pod) cannot execute it (mode 0700, owner 0:0)"}},
		{"file capabilities", nil, []entry{{name: bin, typ: tar.TypeReg, mode: 0o555, body: amd,
			pax: map[string]string{"SCHILY.xattr.security.capability": "\x01\x00\x00\x02"}}},
			[]string{"linux/amd64 holds /ko-app/minosd-agent 2 times", "linux/amd64: /ko-app/minosd-agent has file capabilities"}},
	} {
		files := map[string][]byte{bin: amd}
		for k, v := range c.files {
			files[k] = v
		}
		ims := []image{
			{arch: "amd64", user: "50:50", entrypoint: []string{"/" + bin}, files: files, later: c.later},
			{arch: "arm64", user: "50:50", entrypoint: []string{"/" + bin}, files: map[string][]byte{bin: arm}},
		}
		problems, _, err := check(layoutOf(t, ims...), "")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		sort.Strings(problems)
		want := append([]string(nil), c.want...)
		sort.Strings(want)
		if strings.Join(problems, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the check said\n  %s\nwant\n  %s", c.name, strings.Join(problems, "\n  "), strings.Join(want, "\n  "))
		}
	}
}

// The kind is read from the tags the binary was built with.
func TestKindProblem(t *testing.T) {
	for _, c := range []struct {
		tags, kind string
		bad        bool
	}{
		{"", "observe", false}, {"webui", "observe", false}, {"manage", "observe", true},
		{"a,manage", "observe", true}, {"manager", "observe", false},
		{"manage", "manage", false}, {"x,manage", "manage", false}, {"", "manage", true}, {"manager", "manage", true},
	} {
		if got := kindProblem(c.tags, c.kind) != ""; got != c.bad {
			t.Errorf("kindProblem(%q, %q) refuses: %v, want %v", c.tags, c.kind, got, c.bad)
		}
	}
}

// The build information is read from a real Go binary: this test's own.
func TestBuildTagsReadsAGoBinary(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := buildTags(body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tags, "devtool") {
		t.Errorf("the test binary's tags are %q, want devtool among them", tags)
	}
	if _, err := buildTags([]byte("not a binary")); err == nil {
		t.Error("buildTags read build information from no binary")
	}
}

// -kind reads the tags from real Go binaries in the layout: an observe
// image refuses a binary built with the tag manage, a manage image one
// built without it, and each takes its own.
func TestTheKindIsReadFromTheImage(t *testing.T) {
	plain := map[string][]byte{"amd64": binaryOf(t, "amd64"), "arm64": binaryOf(t, "arm64")}
	manage := map[string][]byte{"amd64": binaryOf(t, "amd64", "-tags=manage"), "arm64": binaryOf(t, "arm64", "-tags=manage")}
	imageOf := func(bins map[string][]byte) []image {
		return []image{
			{arch: "amd64", user: "50:50", entrypoint: []string{"/ko-app/minosd-agent"}, files: map[string][]byte{"ko-app/minosd-agent": bins["amd64"]}},
			{arch: "arm64", user: "50:50", entrypoint: []string{"/ko-app/minosd-agent"}, files: map[string][]byte{"ko-app/minosd-agent": bins["arm64"]}},
		}
	}
	for _, c := range []struct {
		name string
		bins map[string][]byte
		kind string
		want string // "" when the image passes
	}{
		{"observe built plain", plain, "observe", ""},
		{"observe built with manage", manage, "observe", "must not carry the apply engine"},
		{"manage built with manage", manage, "manage", ""},
		{"manage built plain", plain, "manage", "needs the tag manage"},
	} {
		problems, _, err := check(layoutOf(t, imageOf(c.bins)...), c.kind)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		switch {
		case c.want == "" && len(problems) != 0:
			t.Errorf("%s: refused: %q", c.name, problems)
		case c.want != "" && (len(problems) != 2 || !strings.Contains(problems[0], c.want) || !strings.Contains(problems[1], c.want)):
			t.Errorf("%s: the check said %q, want %q for both platforms", c.name, problems, c.want)
		}
	}
}
