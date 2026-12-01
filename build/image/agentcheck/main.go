//go:build devtool

// Command agentcheck holds the agent's image, as ko wrote it into an OCI
// layout, to what the attach manifest and the documentation say of it:
//
//   - one image for linux/amd64 and one for linux/arm64, and no other;
//   - each runs /ko-app/minosd-agent and nothing else, as the user 65532;
//   - that binary is an ELF file of the image's architecture without an
//     interpreter and without a needed library: static;
//   - no layer holds a shell or a package manager.
//
// Usage: go run -tags devtool ./build/image/agentcheck [-user 65532] <layout>
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const binary = "ko-app/minosd-agent"

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  *struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
	} `json:"platform"`
}

type index struct {
	Manifests []descriptor `json:"manifests"`
}

type manifest struct {
	Config descriptor   `json:"config"`
	Layers []descriptor `json:"layers"`
}

type config struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		User       string   `json:"User"`
		Entrypoint []string `json:"Entrypoint"`
		Cmd        []string `json:"Cmd"`
	} `json:"config"`
}

func blob(layout, digest string, into any) ([]byte, error) {
	hex, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hex) != 64 || strings.ContainsAny(hex, "/.") {
		return nil, fmt.Errorf("%q is not a sha256 digest", digest)
	}
	raw, err := os.ReadFile(filepath.Join(layout, "blobs", "sha256", hex))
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

// shells are the names no layer of the image may hold.
var shells = map[string]bool{"sh": true, "bash": true, "ash": true, "dash": true, "busybox": true, "apt": true, "apk": true, "dpkg": true}

var machines = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}

// static says why the ELF file is not a static binary of the machine, or
// nil.
func static(raw []byte, want elf.Machine) error {
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("not an ELF file: %w", err)
	}
	if f.Machine != want {
		return fmt.Errorf("built for %s, the image is for %s", f.Machine, want)
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
			return errors.New("it has an interpreter or a dynamic section: not static")
		}
	}
	return nil
}

func check(layout, user string) (problems []string, images int, err error) {
	raw, err := os.ReadFile(filepath.Join(layout, "index.json"))
	if err != nil {
		return nil, 0, err
	}
	var top index
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, 0, err
	}
	if len(top.Manifests) != 1 {
		return nil, 0, fmt.Errorf("the layout holds %d images, expected the one ko built", len(top.Manifests))
	}
	var platforms index
	if _, err := blob(layout, top.Manifests[0].Digest, &platforms); err != nil {
		return nil, 0, err
	}
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	var seen []string
	for _, d := range platforms.Manifests {
		if d.Platform == nil {
			bad("an image without a platform")
			continue
		}
		name := d.Platform.OS + "/" + d.Platform.Architecture
		seen = append(seen, name)
		var m manifest
		if _, err := blob(layout, d.Digest, &m); err != nil {
			return nil, 0, err
		}
		var c config
		if _, err := blob(layout, m.Config.Digest, &c); err != nil {
			return nil, 0, err
		}
		if c.Config.User != user {
			bad("%s runs as the user %q, want %q", name, c.Config.User, user)
		}
		if len(c.Config.Entrypoint) != 1 || c.Config.Entrypoint[0] != "/"+binary || len(c.Config.Cmd) != 0 {
			bad("%s starts %q %q, want only /%s", name, c.Config.Entrypoint, c.Config.Cmd, binary)
		}
		found := 0
		for _, l := range m.Layers {
			layer, err := blob(layout, l.Digest, nil)
			if err != nil {
				return nil, 0, err
			}
			zr, err := gzip.NewReader(bytes.NewReader(layer))
			if err != nil {
				return nil, 0, fmt.Errorf("layer %s of %s is not gzip: %w", l.Digest, name, err)
			}
			tr := tar.NewReader(zr)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					return nil, 0, fmt.Errorf("layer %s of %s: %w", l.Digest, name, err)
				}
				file := strings.TrimPrefix(path.Clean("/"+h.Name), "/")
				if shells[path.Base(file)] && h.Typeflag != tar.TypeDir {
					bad("%s holds %s", name, file)
				}
				if strings.HasPrefix(file, "ko-app/") && file != binary {
					bad("%s holds %s beside the agent", name, file)
				}
				if file != binary {
					continue
				}
				found++
				body, err := io.ReadAll(tr)
				if err != nil {
					return nil, 0, err
				}
				if err := static(body, machines[d.Platform.Architecture]); err != nil {
					bad("%s: /%s: %v", name, binary, err)
				}
				if h.Mode&0o111 == 0 {
					bad("%s: /%s cannot be executed", name, binary)
				}
			}
		}
		if found != 1 {
			bad("%s holds /%s %d times", name, binary, found)
		}
	}
	sort.Strings(seen)
	if got := strings.Join(seen, " "); got != "linux/amd64 linux/arm64" {
		bad("the image is built for %q, want linux/amd64 and linux/arm64", got)
	}
	return problems, len(seen), nil
}

func main() {
	user := flag.String("user", "65532", "the user the image must run as")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentcheck [-user 65532] <layout>")
		os.Exit(2)
	}
	problems, images, err := check(flag.Arg(0), *user)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentcheck:", err)
		os.Exit(1)
	}
	if len(problems) != 0 {
		fmt.Fprintf(os.Stderr, "agentcheck: %s is not the agent's image:\n  %s\n", flag.Arg(0), strings.Join(problems, "\n  "))
		os.Exit(1)
	}
	fmt.Printf("agentcheck: %s: %d images, each a static /%s run as the user %s, and no shell\n", flag.Arg(0), images, binary, *user)
}
