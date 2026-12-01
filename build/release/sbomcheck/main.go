//go:build devtool

// Command sbomcheck checks the SBOMs of a release build in dist/ against the
// binaries they describe. build/release/goreleaser.sh runs it after every
// snapshot build:
//
//	go run -tags devtool ./build/release/sbomcheck -dist dist \
//	  -commit <full commit> -created <commit time, RFC 3339 UTC> -dirty=<true|false>
//
// For every archive that checksums.txt lists it reads the binary inside and
// its Go build information, and fails unless the archive's SBOM:
//   - is an SPDX 2.3 document written by syft;
//   - has the namespace and the creation time that sbom.sh writes: the
//     archive's name and sha256, and the commit's time;
//   - lists as Go packages exactly what the binary records: the standard
//     library at the binary's Go version, the main module at its version,
//     and every linked module at its version, nothing more and nothing less.
//
// It also fails unless the binary was built from the given commit, and
// carries uncommitted changes exactly when the tree has them.
package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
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

const namespacePrefix = "https://github.com/minosfleet/minosd/spdx/"

// The files an archive holds besides its binary (see goreleaser.yaml).
var notBinary = map[string]bool{"LICENSE": true, "README.md": true}

type document struct {
	SPDXVersion       string `json:"spdxVersion"`
	DocumentNamespace string `json:"documentNamespace"`
	CreationInfo      struct {
		Creators []string `json:"creators"`
		Created  string   `json:"created"`
	} `json:"creationInfo"`
	Packages []struct {
		Name         string `json:"name"`
		VersionInfo  string `json:"versionInfo"`
		ExternalRefs []struct {
			ReferenceType    string `json:"referenceType"`
			ReferenceLocator string `json:"referenceLocator"`
		} `json:"externalRefs"`
	} `json:"packages"`
}

func main() {
	dist := flag.String("dist", "dist", "directory of the build")
	commit := flag.String("commit", "", "the full commit the build must come from")
	created := flag.String("created", "", "the commit's time, as sbom.sh writes it")
	dirty := flag.Bool("dirty", false, "the tree has uncommitted changes")
	flag.Parse()
	if *commit == "" || *created == "" {
		fmt.Fprintln(os.Stderr, "sbomcheck: -commit and -created are required")
		os.Exit(2)
	}

	sums, err := readChecksums(filepath.Join(*dist, "checksums.txt"))
	if err != nil {
		fail(err)
	}
	var names []string
	for name := range sums {
		if strings.HasSuffix(name, ".tar.gz") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		fail(errors.New("checksums.txt lists no archive"))
	}

	var problems []string
	for _, name := range names {
		n, err := checkArchive(*dist, name, sums[name], *commit, *created, *dirty)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		fmt.Printf("sbomcheck: %s.sbom.json lists the %d Go packages its binary records\n", name, n)
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "sbomcheck: "+p)
		}
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "sbomcheck:", err)
	os.Exit(1)
}

// readChecksums reads "<sha256>  <name>" lines.
func readChecksums(file string) (map[string]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sums := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s: line %q is not \"<sha256>  <name>\"", file, sc.Text())
		}
		sums[fields[1]] = fields[0]
	}
	return sums, sc.Err()
}

// checkArchive returns the number of Go packages the SBOM lists.
func checkArchive(dist, name, sum, commit, created string, dirty bool) (int, error) {
	archive := filepath.Join(dist, name)
	data, err := os.ReadFile(archive)
	if err != nil {
		return 0, err
	}
	digest := sha256.Sum256(data)
	if got := hex.EncodeToString(digest[:]); got != sum {
		return 0, fmt.Errorf("sha256 is %s, checksums.txt says %s", got, sum)
	}

	info, err := binaryInfo(archive)
	if err != nil {
		return 0, err
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if got := settings["vcs.revision"]; got != commit {
		return 0, fmt.Errorf("the binary was built from commit %q, not %s", got, commit)
	}
	if got, want := settings["vcs.modified"], fmt.Sprint(dirty); got != want {
		return 0, fmt.Errorf("the binary records vcs.modified=%q, but the tree has uncommitted changes: %s", got, want)
	}

	want := map[string]bool{
		"stdlib@" + info.GoVersion:               true,
		info.Main.Path + "@" + info.Main.Version: true,
	}
	for _, dep := range info.Deps {
		if dep.Replace != nil {
			return 0, fmt.Errorf("%s is replaced by %s; this check does not know how syft names a replaced module", dep.Path, dep.Replace.Path)
		}
		want[dep.Path+"@"+dep.Version] = true
	}

	raw, err := os.ReadFile(archive + ".sbom.json")
	if err != nil {
		return 0, err
	}
	var doc document
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, fmt.Errorf("the SBOM is not JSON: %v", err)
	}
	if doc.SPDXVersion != "SPDX-2.3" {
		return 0, fmt.Errorf("the SBOM is %q, not SPDX-2.3", doc.SPDXVersion)
	}
	if !hasPrefix(doc.CreationInfo.Creators, "Tool: syft-") {
		return 0, fmt.Errorf("the SBOM names no syft among its creators %q", doc.CreationInfo.Creators)
	}
	if ns := namespacePrefix + name + "-" + sum; doc.DocumentNamespace != ns {
		return 0, fmt.Errorf("the SBOM's namespace is %q, not %q", doc.DocumentNamespace, ns)
	}
	if doc.CreationInfo.Created != created {
		return 0, fmt.Errorf("the SBOM was created %q, not at the commit's time %q", doc.CreationInfo.Created, created)
	}

	got := map[string]bool{}
	for _, p := range doc.Packages {
		for _, r := range p.ExternalRefs {
			if r.ReferenceType == "purl" && strings.HasPrefix(r.ReferenceLocator, "pkg:golang/") {
				got[p.Name+"@"+p.VersionInfo] = true
			}
		}
	}
	var missing, extra []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		return 0, fmt.Errorf("the SBOM's Go packages differ from what the binary records: missing %q, not in the binary %q", missing, extra)
	}
	return len(got), nil
}

// binaryInfo reads the Go build information of the one binary in a tar.gz.
func binaryInfo(archive string) (*buildinfo.BuildInfo, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	var bin string
	var info *buildinfo.BuildInfo
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || notBinary[path.Clean(h.Name)] {
			continue
		}
		if bin != "" {
			return nil, fmt.Errorf("holds two binaries, %s and %s", bin, h.Name)
		}
		bin = h.Name
		if info, err = readInfo(tr); err != nil {
			return nil, fmt.Errorf("%s: %v", h.Name, err)
		}
	}
	if info == nil {
		return nil, errors.New("holds no binary")
	}
	return info, nil
}

// readInfo copies a binary to a temporary file, which buildinfo needs.
func readInfo(r io.Reader) (*buildinfo.BuildInfo, error) {
	tmp, err := os.CreateTemp("", "sbomcheck-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	return buildinfo.ReadFile(tmp.Name())
}

func hasPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
