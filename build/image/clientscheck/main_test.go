//go:build devtool

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var platforms = []string{"linux_amd64", "linux_arm64", "darwin_arm64"}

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

// layoutOf writes an OCI layout in ko's shape, one image per architecture,
// each with a binary layer and, when files is not nil, a kodata layer of
// those files under /var/run/ko/clients/.
func layoutOf(t *testing.T, files map[string]map[string][]byte) string {
	t.Helper()
	layout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(layout, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	layerOf := func(entries map[string][]byte) string {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		tw := tar.NewWriter(zw)
		for name, body := range entries {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o555, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if tw.Close() != nil || zw.Close() != nil {
			t.Fatal("the layer cannot be written")
		}
		return put(t, layout, b.Bytes())
	}
	var images []map[string]any
	for _, arch := range []string{"amd64", "arm64"} {
		layers := []map[string]any{}
		if f, ok := files[arch]; ok {
			entries := map[string][]byte{}
			for n, body := range f {
				entries["/var/run/ko/clients/"+n] = body
			}
			layers = append(layers, map[string]any{"digest": layerOf(entries)})
		}
		layers = append(layers, map[string]any{"digest": layerOf(map[string][]byte{"/ko-app/minosd": []byte("hub")})})
		m := put(t, layout, marshal(t, map[string]any{"layers": layers}))
		images = append(images, map[string]any{"digest": m, "platform": map[string]any{"architecture": arch, "os": "linux"}})
	}
	top := put(t, layout, marshal(t, map[string]any{"manifests": images}))
	if err := os.WriteFile(filepath.Join(layout, "index.json"), marshal(t, map[string]any{"manifests": []map[string]any{{"digest": top}}}), 0o644); err != nil {
		t.Fatal(err)
	}
	return layout
}

// clients is a release's directory of archives: one per platform and the
// list of their sums.
func clients() map[string][]byte {
	files := map[string][]byte{}
	var list strings.Builder
	for _, p := range platforms {
		name := "minosctl_0.2.0-alpha.16_" + p + ".tar.gz"
		files[name] = []byte("archive " + p)
		sum := sha256.Sum256(files[name])
		fmt.Fprintf(&list, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	files["checksums.txt"] = []byte(list.String())
	return files
}

func dirOf(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTheHubsImageCarriesTheArchives(t *testing.T) {
	files := clients()
	dir := dirOf(t, files)
	for _, c := range []struct {
		name   string
		images map[string]map[string][]byte
		dir    string
		want   string // a problem or an error; "" for none
	}{
		{"both carry them", map[string]map[string][]byte{"amd64": files, "arm64": files}, dir, ""},
		{"none carried, none wanted", nil, "", ""},
		{"one image without them", map[string]map[string][]byte{"amd64": files}, dir, "linux/arm64 does not carry /var/run/ko/clients/checksums.txt"},
		{"an archive changed", map[string]map[string][]byte{"amd64": files, "arm64": with(files, "minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz", []byte("other"))}, dir, "linux/arm64 carries /var/run/ko/clients/minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz with sha256"},
		{"a file besides", map[string]map[string][]byte{"amd64": with(files, "old.tar.gz", []byte("x")), "arm64": files}, dir, "linux/amd64 carries /var/run/ko/clients/old.tar.gz, which it should not"},
		{"carried where none is wanted", map[string]map[string][]byte{"amd64": files, "arm64": files}, "", "carries /var/run/ko/clients/checksums.txt, which it should not"},
	} {
		t.Run(c.name, func(t *testing.T) {
			problems, err := check(layoutOf(t, c.images), c.dir, "v0.2.0-alpha.16", platforms)
			got := strings.Join(problems, "\n")
			if err != nil {
				got = err.Error()
			}
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// The directory itself must be a release's: every file listed, one
// archive per platform.
func TestTheDirectoryIsARelease(t *testing.T) {
	files := clients()
	for _, c := range []struct {
		name  string
		files map[string][]byte
		want  string
	}{
		{"a file not listed", with(files, "extra", []byte("x")), "which checksums.txt does not list"},
		{"a platform missing", without(files, "minosctl_0.2.0-alpha.16_linux_arm64.tar.gz"), "lists minosctl_0.2.0-alpha.16_linux_arm64.tar.gz as"},
		{"a sum wrong", with(files, "minosctl_0.2.0-alpha.16_linux_amd64.tar.gz", []byte("y")), "lists minosctl_0.2.0-alpha.16_linux_amd64.tar.gz as"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := want(dirOf(t, c.files), "v0.2.0-alpha.16", platforms)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
	// Another version's archives are not this hub's.
	if _, err := want(dirOf(t, files), "v0.2.0-alpha.17", platforms); err == nil || !strings.Contains(err.Error(), "does not list minosctl_0.2.0-alpha.17_linux_amd64.tar.gz") {
		t.Errorf("another version: %v", err)
	}
	// The list without a platform's line, and the file gone too.
	short := without(files, "minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz")
	short["checksums.txt"] = []byte(strings.Join(strings.SplitN(string(files["checksums.txt"]), "\n", 3)[:2], "\n") + "\n")
	if _, err := want(dirOf(t, short), "v0.2.0-alpha.16", platforms); err == nil || !strings.Contains(err.Error(), "does not list minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz") {
		t.Errorf("a platform not listed: %v", err)
	}
}

func with(files map[string][]byte, name string, body []byte) map[string][]byte {
	out := map[string][]byte{}
	for n, b := range files {
		out[n] = b
	}
	out[name] = body
	return out
}

func without(files map[string][]byte, name string) map[string][]byte {
	out := with(files, name, nil)
	delete(out, name)
	return out
}
