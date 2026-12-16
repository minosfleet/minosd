package hub

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/attachscript"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/obs"
)

// ClientsPath is where the hub serves the minosctl of its own release:
// ClientsPath + "checksums.txt" and ClientsPath + the archive's name.
const ClientsPath = "/clients/"

// ClientsNone is the clients-dir setting that switches the files off, also
// in the hub's image, which carries them.
const ClientsNone = "none"

// clientsChecksums is the name of the list of sums in a clients directory,
// as a release names it.
const clientsChecksums = "checksums.txt"

// clientPlatforms are the platforms minosctl is built for, as a release
// names them (build/release/goreleaser.yaml).
var clientPlatforms = attachscript.Platforms

// ScriptPath is where the hub serves the attach line's script, written for
// the archives it carries.
const ScriptPath = "/attach.sh"

// clientsOperation names a fetch of a client file in the logs, the metrics
// and the traces.
const clientsOperation = "fetchClient"

// The limits of fetches of client files per source address: a burst of
// clientsBurst, then one every fetchEvery. A run of the attach line fetches
// one archive, and the list of sums at most once.
const clientsBurst = 10

// clientFiles are the archives of minosctl a hub serves: those of its own
// version that its directory holds and its list of sums names, each read
// and found equal to its sum when the hub started.
type clientFiles struct {
	dir string
	// sums are the archives' names and their sums, in the order of
	// clientPlatforms.
	sums []clientSum
	// list is the list of sums served: the lines of the archives above,
	// in the form of the release's checksums.txt.
	list []byte
	// script is the attach line's script for these archives, the hub's
	// copy: it says that it compares with the hub's list only.
	script []byte
}

type clientSum struct {
	platform, name, sum string
	// file is the archive as it was read and found equal to sum at the
	// start, open since: another file put in its place later (a rename, a
	// link moved) is not served. A write into this same file is: that
	// needs write access to the archive, and the attach line's script
	// checks what it fetched against sums of its own.
	file *os.File
	size int64
}

// clientArchive is the name of the archive of minosctl of a version (with
// its leading v) for a platform, as a release names it.
func clientArchive(version, platform string) string {
	return attachscript.Archive(version, platform)
}

// clientsDirOf is the directory the hub serves client files from, from the
// setting and from where the hub's image puts its own (koData, the image's
// KO_DATA_PATH): "" for none. Only a directory the setting names must
// exist; the image's is used when it is there.
func clientsDirOf(setting, koData string) (dir string, given bool) {
	switch {
	case setting == ClientsNone:
		return "", false
	case setting != "":
		return setting, true
	case koData != "":
		return filepath.Join(koData, "clients"), false
	}
	return "", false
}

// errClientsOtherVersion is a clients directory whose list names no archive
// of the hub's version: left from before an upgrade, most likely. The hub
// starts without files and says so; a directory it cannot trust stops it.
var errClientsOtherVersion = errors.New("names no minosctl archive of this hub's version")

// openClients reads a clients directory for a hub of version. Every archive
// of that version its list names must be in it and equal to its sum: the
// hub serves each from the file it read and checked at the start, held
// open (not another put in its place), and does not start with a
// directory that holds another. A list
// that names no archive of the version is errClientsOtherVersion. A
// directory that does not exist is nil and no error unless it was given.
func openClients(dir string, given bool, version string) (*clientFiles, error) {
	if dir == "" {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, clientsChecksums))
	if errors.Is(err, fs.ErrNotExist) && !given {
		if _, statErr := os.Stat(dir); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("clients-dir %s: %w", dir, err)
	}
	listed := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		sum, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			continue
		}
		listed[name] = sum
	}
	c := &clientFiles{dir: dir}
	var list bytes.Buffer
	for _, p := range clientPlatforms {
		name := clientArchive(version, p)
		want, ok := listed[name]
		if !ok {
			continue
		}
		if len(want) != sha256.Size*2 || strings.ToLower(want) != want {
			c.close()
			return nil, fmt.Errorf("clients-dir %s: %s gives %s a sum that is not 64 lower-case hex digits", dir, clientsChecksums, name)
		}
		f, got, size, err := openSum(filepath.Join(dir, name))
		if err != nil {
			c.close()
			return nil, fmt.Errorf("clients-dir %s: %s names %s: %w", dir, clientsChecksums, name, err)
		}
		c.sums = append(c.sums, clientSum{platform: p, name: name, sum: want, file: f, size: size})
		if got != want {
			c.close()
			return nil, fmt.Errorf("clients-dir %s: %s is not the file %s names (sha256 %s, listed %s)", dir, name, clientsChecksums, got, want)
		}
		fmt.Fprintf(&list, "%s  %s\n", want, name)
	}
	if len(c.sums) == 0 {
		return nil, fmt.Errorf("clients-dir %s: %s %w %s (%s and the like)", dir, clientsChecksums, errClientsOtherVersion, version, clientArchive(version, clientPlatforms[0]))
	}
	c.list = list.Bytes()
	sums := make([]attachscript.Sum, len(c.sums))
	for i, s := range c.sums {
		sums[i] = attachscript.Sum{Platform: s.platform, Sum: s.sum}
	}
	if c.script, err = attachscript.Render(attachscript.Params{Version: version, Sums: sums, FromHub: true}); err != nil {
		c.close()
		return nil, fmt.Errorf("clients-dir %s: %w", dir, err)
	}
	return c, nil
}

// openSum opens a file and reads its sha256 and size through the same
// descriptor, which it returns open.
func openSum(path string) (*os.File, string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		f.Close()
		return nil, "", 0, err
	}
	return f, hex.EncodeToString(h.Sum(nil)), n, nil
}

// close closes the archives held open.
func (c *clientFiles) close() {
	for _, s := range c.sums {
		if s.file != nil {
			s.file.Close()
		}
	}
}

// startClients opens the clients directory a hub starts with: nil and a
// word to log when it serves none, an error when it must not start.
func startClients(setting, koData, version string) (*clientFiles, string, error) {
	dir, given := clientsDirOf(setting, koData)
	c, err := openClients(dir, given, version)
	switch {
	case errors.Is(err, errClientsOtherVersion):
		return nil, err.Error() + ": the hub serves no minosctl until the directory holds the archives of its own release", nil
	case err != nil:
		return nil, "", err
	case c == nil:
		return nil, "the hub carries no minosctl: the attach line cannot fetch it from here", nil
	}
	return c, "", nil
}

// names are the archives served, for the log at the start.
func (c *clientFiles) names() []string {
	n := make([]string, len(c.sums))
	for i, s := range c.sums {
		n[i] = s.name
	}
	return n
}

// isClientsPath reports whether a request is for a client file: its path,
// made clean, starts with /clients/. As for attach links, a path that only
// becomes one once cleaned is answered here, never redirected.
func isClientsPath(r *http.Request) bool {
	p := r.URL.Path
	if p == "" {
		return false
	}
	clean := path.Clean(p)
	return strings.HasPrefix(clean, ClientsPath) || clean+"/" == ClientsPath && p != clean || clean == ScriptPath
}

// withClients serves the client files in front of next.
func withClients(next, files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isClientsPath(r) {
			files.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// clientsFetch serves GET and HEAD of /clients/checksums.txt, of the
// archives in files, by their exact names, and of /attach.sh, the script
// written for them; nothing is listed. Outside the
// API and its credentials: the files are those of a public release.
type clientsFetch struct {
	files   *clientFiles // nil: the hub carries none
	version string
	limits  *sourceLimits
}

func (c *clientsFetch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	obs.SetOperation(r.Context(), clientsOperation)
	h := w.Header()
	source, _ := auth.RequestClient(r.Context())
	if !c.limits.allow(source) {
		h.Set("Retry-After", "60")
		httpapi.WriteProblem(w, http.StatusTooManyRequests, "too many fetches of minosctl from this address; wait a minute")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		httpapi.WriteProblem(w, http.StatusMethodNotAllowed, "client files are only read")
		return
	}
	if c.files == nil {
		httpapi.WriteProblem(w, http.StatusNotFound, "this hub carries no minosctl; install it from the release")
		return
	}
	if r.URL.EscapedPath() == ScriptPath {
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(c.files.script))
		return
	}
	// The name as the client sent it: no escapes, no path that had to be
	// cleaned to be one.
	name, ok := strings.CutPrefix(r.URL.EscapedPath(), ClientsPath)
	if !ok || r.URL.EscapedPath() != r.URL.Path || strings.Contains(name, "/") {
		c.refuse(w)
		return
	}
	if name == clientsChecksums {
		h.Set("Cache-Control", "no-cache")
		h.Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(c.files.list))
		return
	}
	i := slices.IndexFunc(c.files.sums, func(s clientSum) bool { return s.name == name })
	if i < 0 {
		c.refuse(w)
		return
	}
	s := c.files.sums[i]
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("ETag", `"`+s.sum+`"`)
	http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(s.file, 0, s.size))
}

// refuse is the answer to a name the hub does not serve: what it does serve,
// which is what its list of sums says anyway.
func (c *clientsFetch) refuse(w http.ResponseWriter) {
	httpapi.WriteProblem(w, http.StatusNotFound, "this hub serves minosctl "+c.version+" only: "+strings.Join(c.files.names(), ", ")+" and "+clientsChecksums)
}
