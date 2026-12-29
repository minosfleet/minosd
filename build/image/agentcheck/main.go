//go:build devtool

// Command agentcheck holds the agent's image, as ko wrote it into an OCI
// layout, to what the attach manifest and the documentation say of it:
//
//   - one image for linux/amd64 and one for linux/arm64, and no other;
//   - each runs /ko-app/minosd-agent and nothing else, as the user 50:50
//     given by number: on Talos 1.15 Talos runs the agent as a container of
//     its own, which takes its user from the image, does not read the
//     image's /etc/passwd and refuses a user given by name;
//   - in the image as the runtime unpacks it (the layers in order, with
//     their whiteouts), the root and /ko-app are directories and the binary
//     is a regular file that each user that runs it can reach and execute
//     and none can write or own, without setuid, setgid or file
//     capabilities; the users are 50:50 in the container Talos runs, and
//     65532:65532, which the pod of Talos 1.13 and 1.14 sets in its
//     manifest whatever the image says. A file that uid 50 cannot execute
//     fails only when the container is created, in a restart loop;
//   - that binary is an ELF file of the image's architecture without an
//     interpreter and without a needed library: static;
//   - no layer holds a shell or a package manager;
//   - with -kind, the binary's Go build information says which agent it is:
//     the observe agent is built without the tag manage, which adds the
//     apply engine, and the manage agent with it.
//
// Usage: go run -tags devtool ./build/image/agentcheck [-kind observe|manage] <layout>
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/buildinfo"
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

// imageUser is the image's USER: uid and gid 50, by number, as the agent's
// container on Talos 1.15 runs.
const imageUser = "50:50"

// runner is a uid and a gid that start the binary.
type runner struct {
	uid, gid int
	who      string
}

// runners are those that start the agent's binary: Talos 1.15's container
// as the image's user, and the pod of Talos 1.13 and 1.14 as the user its
// manifest sets (runAsUser and runAsGroup 65532).
var runners = []runner{{50, 50, "uid 50 (the container Talos runs)"}, {65532, 65532, "uid 65532 (the pod)"}}

// access says whether the runner may execute and write a file of the
// header's mode and owner, by the permission bits as the kernel reads
// them: the owner's when the uid owns it, else the group's when the gid
// is its group, else the others'.
func access(h *tar.Header, r runner) (exec, write bool) {
	shift := 0
	switch {
	case h.Uid == r.uid:
		shift = 6
	case h.Gid == r.gid:
		shift = 3
	}
	bits := (h.Mode >> shift) & 0o7
	return bits&0o1 != 0, bits&0o2 != 0
}

// apply puts one entry of a layer into the view, as an OCI runtime unpacks
// it: ".wh..wh..opq" empties its directory of what lower layers put there,
// ".wh.NAME" removes NAME and what is under it, and an entry that is not a
// directory replaces what was under its path.
func apply(view map[string]*tar.Header, added map[string]bool, file string, h *tar.Header) {
	dir, base := path.Split(file)
	under := func(p string) {
		for k := range view {
			if (p == "" || k == p || strings.HasPrefix(k, p+"/")) && !added[k] {
				delete(view, k)
			}
		}
	}
	switch {
	case base == ".wh..wh..opq":
		d := strings.TrimSuffix(dir, "/")
		for k := range view {
			if k != d && (d == "" || strings.HasPrefix(k, d+"/")) && !added[k] {
				delete(view, k)
			}
		}
		return
	case strings.HasPrefix(base, ".wh."):
		under(path.Join(dir, strings.TrimPrefix(base, ".wh.")))
		return
	}
	if h.Typeflag != tar.TypeDir {
		under(file)
	}
	view[file] = h
	added[file] = true
}

// viewProblems says what of the unpacked image keeps a runner from starting
// the binary or lets it change the binary: the root and /ko-app must be
// directories each runner can enter, the binary a regular file each can
// execute and none can write, owned by neither runner (an owner may chmod
// it), with no setuid or setgid bit and no file capabilities. An entry no
// layer holds is made by the runtime 0755 owned by root.
func viewProblems(view map[string]*tar.Header) []string {
	var out []string
	for _, dir := range []string{"", path.Dir(binary)} {
		h, ok := view[dir]
		if !ok {
			continue
		}
		if h.Typeflag != tar.TypeDir {
			out = append(out, fmt.Sprintf("/%s is not a directory", dir))
			continue
		}
		for _, p := range modeProblems(h) {
			if !strings.Contains(p, "can write it") {
				out = append(out, fmt.Sprintf("/%s: %s", dir, p))
			}
		}
	}
	h, ok := view[binary]
	switch {
	case !ok:
		return append(out, fmt.Sprintf("/%s is not in the unpacked image", binary))
	case h.Typeflag != tar.TypeReg:
		return append(out, fmt.Sprintf("/%s is not a regular file", binary))
	}
	for _, p := range modeProblems(h) {
		out = append(out, fmt.Sprintf("/%s: %s", binary, p))
	}
	for _, r := range runners {
		if h.Uid == r.uid {
			out = append(out, fmt.Sprintf("/%s is owned by %s, which may change its mode", binary, r.who))
		}
	}
	if h.Mode&0o6000 != 0 {
		out = append(out, fmt.Sprintf("/%s has a setuid or setgid bit (mode %04o)", binary, h.Mode&0o7777))
	}
	if _, caps := h.PAXRecords["SCHILY.xattr.security.capability"]; caps {
		out = append(out, fmt.Sprintf("/%s has file capabilities", binary))
	}
	return out
}

// modeProblems says what of a file's mode and owner keeps a runner from
// starting it, or would let the runner change it.
func modeProblems(h *tar.Header) []string {
	var out []string
	for _, r := range runners {
		x, w := access(h, r)
		if !x {
			out = append(out, fmt.Sprintf("%s cannot execute it (mode %04o, owner %d:%d)", r.who, h.Mode&0o7777, h.Uid, h.Gid))
		}
		if w {
			out = append(out, fmt.Sprintf("%s can write it (mode %04o, owner %d:%d)", r.who, h.Mode&0o7777, h.Uid, h.Gid))
		}
	}
	return out
}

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

// kindProblem says what is wrong with a binary built with the tags in
// tags (Go's -tags setting, comma-separated) for an agent of the kind; ""
// when nothing is.
func kindProblem(tags, kind string) string {
	manage := false
	for _, t := range strings.Split(tags, ",") {
		if strings.TrimSpace(t) == "manage" {
			manage = true
		}
	}
	switch {
	case kind == "observe" && manage:
		return fmt.Sprintf("built with the tags %q: the observe agent must not carry the apply engine (tag manage)", tags)
	case kind == "manage" && !manage:
		return fmt.Sprintf("built with the tags %q: the manage agent needs the tag manage", tags)
	}
	return ""
}

// buildTags reads Go's -tags setting from a binary's build information.
func buildTags(body []byte) (string, error) {
	bi, err := buildinfo.Read(bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("no Go build information: %w", err)
	}
	for _, s := range bi.Settings {
		if s.Key == "-tags" {
			return s.Value, nil
		}
	}
	return "", nil
}

func check(layout, kind string) (problems []string, images int, err error) {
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
		if c.Config.User != imageUser {
			bad("%s runs as the user %q, want %q by number", name, c.Config.User, imageUser)
		}
		if len(c.Config.Entrypoint) != 1 || c.Config.Entrypoint[0] != "/"+binary || len(c.Config.Cmd) != 0 {
			bad("%s starts %q %q, want only /%s", name, c.Config.Entrypoint, c.Config.Cmd, binary)
		}
		found := 0
		// view is the image's file system as the runtime unpacks it: the
		// layers applied in order, whiteouts included.
		view := map[string]*tar.Header{}
		for _, l := range m.Layers {
			added := map[string]bool{}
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
				apply(view, added, file, h)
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
				if h.Typeflag != tar.TypeReg {
					continue // viewProblems names it
				}
				body, err := io.ReadAll(tr)
				if err != nil {
					return nil, 0, err
				}
				if err := static(body, machines[d.Platform.Architecture]); err != nil {
					bad("%s: /%s: %v", name, binary, err)
				}
				if kind != "" {
					tags, err := buildTags(body)
					if err != nil {
						bad("%s: /%s: %v", name, binary, err)
					} else if p := kindProblem(tags, kind); p != "" {
						bad("%s: /%s: %s", name, binary, p)
					}
				}
			}
		}
		if found != 1 {
			bad("%s holds /%s %d times", name, binary, found)
		}
		if found != 0 { // else the count above says it
			for _, p := range viewProblems(view) {
				bad("%s: %s", name, p)
			}
		}
	}
	sort.Strings(seen)
	if got := strings.Join(seen, " "); got != "linux/amd64 linux/arm64" {
		bad("the image is built for %q, want linux/amd64 and linux/arm64", got)
	}
	return problems, len(seen), nil
}

func main() {
	kind := flag.String("kind", "", "observe or manage: which agent the binary's build information must show")
	flag.Parse()
	if *kind != "" && *kind != "observe" && *kind != "manage" {
		fmt.Fprintln(os.Stderr, "agentcheck: -kind is observe or manage")
		os.Exit(2)
	}
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: agentcheck [-kind observe|manage] <layout>")
		os.Exit(2)
	}
	problems, images, err := check(flag.Arg(0), *kind)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentcheck:", err)
		os.Exit(1)
	}
	if len(problems) != 0 {
		fmt.Fprintf(os.Stderr, "agentcheck: %s is not the agent's image:\n  %s\n", flag.Arg(0), strings.Join(problems, "\n  "))
		os.Exit(1)
	}
	fmt.Printf("agentcheck: %s: %d images, each a static /%s run as the user %s, executable and not writable by uid 50 and uid 65532, and no shell\n", flag.Arg(0), images, binary, imageUser)
}
