//go:build devtool

// Command clientscheck holds the hub's image, as ko wrote it into an OCI
// layout, to the minosctl archives it should carry for the attach line:
//
//   - with -dir, every platform's image carries in /var/run/ko/clients
//     exactly the files of that directory: checksums.txt and the archives
//     it lists, byte for byte; and the list names one archive of minosctl
//     of the hub's version (-version) for each platform minosctl is built
//     for (-platforms);
//   - without -dir, no image carries /var/run/ko/clients: an image built
//     without the archives holds no old ones either.
//
// Usage: go run -tags devtool ./build/image/clientscheck [-dir DIR -version vX.Y.Z] <layout>
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// root is where the hub's image keeps the archives: ko's kodata of
// cmd/minosd, at its KO_DATA_PATH.
const root = "var/run/ko/clients/"

type descriptor struct {
	Digest   string `json:"digest"`
	Platform *struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
	} `json:"platform"`
}

type index struct {
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	Layers []descriptor `json:"layers"`
}

func blob(layout, digest string, into any) ([]byte, error) {
	h, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(h) != 64 || strings.ContainsAny(h, "/.") {
		return nil, fmt.Errorf("%q is not a sha256 digest", digest)
	}
	raw, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", h))
	if err != nil {
		return nil, err
	}
	if into != nil {
		if err := json.Unmarshal(raw, into); err != nil {
			return nil, fmt.Errorf("blob %s: %w", digest, err)
		}
	}
	return raw, nil
}

// want reads the directory: each file's name and sha256, and checks that
// checksums.txt lists every other file in it, and one archive of minosctl
// of the version for each platform.
func want(dir, version string, platforms []string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("%s: %s is not a regular file", dir, e.Name())
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		files[e.Name()] = hex.EncodeToString(sum[:])
	}
	list, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		return nil, err
	}
	listed := map[string]bool{"checksums.txt": true}
	sc := bufio.NewScanner(bytes.NewReader(list))
	for sc.Scan() {
		sum, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			return nil, fmt.Errorf("%s/checksums.txt: a line that is not \"<sum>  <name>\": %q", dir, sc.Text())
		}
		if files[name] != sum {
			return nil, fmt.Errorf("%s/checksums.txt lists %s as %s; the file is %q", dir, name, sum, files[name])
		}
		listed[name] = true
	}
	for name := range files {
		if !listed[name] {
			return nil, fmt.Errorf("%s holds %s, which checksums.txt does not list", dir, name)
		}
	}
	for _, p := range platforms {
		name := "minosctl_" + strings.TrimPrefix(version, "v") + "_" + p + ".tar.gz"
		if !listed[name] {
			return nil, fmt.Errorf("%s/checksums.txt does not list %s, the archive of minosctl %s for %s", dir, name, version, p)
		}
	}
	return files, nil
}

// carried returns the files under root in an image's layers, by name, and
// their sums; a file a later layer writes again counts once, as the later.
func carried(layout string, m manifest) (map[string]string, error) {
	files := map[string]string{}
	for _, l := range m.Layers {
		raw, err := blob(layout, l.Digest, nil)
		if err != nil {
			return nil, err
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("layer %s: %w", l.Digest, err)
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("layer %s: %w", l.Digest, err)
			}
			name := strings.TrimPrefix(strings.TrimPrefix(h.Name, "./"), "/")
			rest, ok := strings.CutPrefix(name, root)
			if !ok || rest == "" {
				continue
			}
			if h.Typeflag != tar.TypeReg || strings.Contains(rest, "/") {
				return nil, fmt.Errorf("layer %s: /%s is not a regular file at the top of the directory", l.Digest, name)
			}
			s := sha256.New()
			if _, err := io.Copy(s, tr); err != nil {
				return nil, err
			}
			files[rest] = hex.EncodeToString(s.Sum(nil))
		}
	}
	return files, nil
}

func check(layout, dir, version string, platforms []string) (problems []string, err error) {
	var expected map[string]string
	if dir != "" {
		if expected, err = want(dir, version, platforms); err != nil {
			return nil, err
		}
	}
	var top index
	if _, err := blob(layout, mustIndex(layout), &top); err != nil {
		return nil, err
	}
	if len(top.Manifests) == 0 {
		return nil, errors.New("the image index lists no image")
	}
	for _, d := range top.Manifests {
		name := "an image without a platform"
		if d.Platform != nil {
			name = d.Platform.OS + "/" + d.Platform.Architecture
		}
		var m manifest
		if _, err := blob(layout, d.Digest, &m); err != nil {
			return nil, err
		}
		got, err := carried(layout, m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		names := map[string]bool{}
		for n := range got {
			names[n] = true
		}
		for n := range expected {
			names[n] = true
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for _, n := range sorted {
			switch g, w := got[n], expected[n]; {
			case w == "":
				problems = append(problems, fmt.Sprintf("%s carries /%s%s, which it should not", name, root, n))
			case g == "":
				problems = append(problems, fmt.Sprintf("%s does not carry /%s%s", name, root, n))
			case g != w:
				problems = append(problems, fmt.Sprintf("%s carries /%s%s with sha256 %s, want %s", name, root, n, g, w))
			}
		}
	}
	return problems, nil
}

// mustIndex is the digest of the one image index of a layout ko wrote, or
// "" (which blob refuses).
func mustIndex(layout string) string {
	raw, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil {
		return ""
	}
	var top index
	if json.Unmarshal(raw, &top) != nil || len(top.Manifests) != 1 {
		return ""
	}
	return top.Manifests[0].Digest
}

func main() {
	dir := flag.String("dir", "", "the directory of archives the image should carry; empty: it carries none")
	version := flag.String("version", "", "the hub's version, with -dir: the archives' names carry it")
	platforms := flag.String("platforms", "linux_amd64,linux_arm64,darwin_arm64", "the platforms minosctl is built for, with -dir")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: clientscheck [-dir DIR] <layout>")
		os.Exit(2)
	}
	if *dir != "" && *version == "" {
		fmt.Fprintln(os.Stderr, "clientscheck: -dir needs -version")
		os.Exit(2)
	}
	ps := slices.DeleteFunc(strings.Split(*platforms, ","), func(s string) bool { return s == "" })
	problems, err := check(flag.Arg(0), *dir, *version, ps)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clientscheck:", err)
		os.Exit(1)
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "clientscheck:", p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
	if *dir == "" {
		fmt.Println("clientscheck: no image carries /" + root)
	} else {
		fmt.Printf("clientscheck: every image carries the %d files of %s in /%s\n", len(must(want(*dir, *version, ps))), *dir, root)
	}
}

func must[T any](v T, _ error) T { return v }
