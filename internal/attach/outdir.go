package attach

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/ids"
)

// Where attach writes when the owner names no directory.
//
// Every run of attach gets a new directory of its own under
// OutRoot()/<cluster id>/, named by the time it started. Nothing is ever
// written into a directory that holds something. The record files of every
// "attach --apply" of a cluster are then in one place, where
// "minosctl detach --cluster-id" finds them all.

// StateHomeEnv names the base directory of the owner's state, as in the
// XDG base directory specification; when it is not set, or not an absolute
// path, ~/.local/state is used, on every system.
const StateHomeEnv = "XDG_STATE_HOME"

// OutRoot returns the directory under which attach keeps the directories
// it makes: $XDG_STATE_HOME/minosd/attach, or ~/.local/state/minosd/attach.
func OutRoot() (string, error) {
	if base := os.Getenv(StateHomeEnv); base != "" && filepath.IsAbs(base) {
		return filepath.Join(base, "minosd", "attach"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("there is no home directory, under which attach keeps its directories")
	}
	return filepath.Join(home, ".local", "state", "minosd", "attach"), nil
}

// clusterOutDir returns OutRoot()/<cluster id>, for an id of the hub's form
// only: the id becomes a path.
func clusterOutDir(clusterID string) (string, error) {
	if !ids.Cluster(clusterID) {
		return "", fmt.Errorf("%q is not a cluster id of the hub: an id is %s", clusterID, ids.ClusterForm)
	}
	root, err := OutRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, clusterID), nil
}

// NewOutDir makes a new, empty directory for one run of attach:
// OutRoot()/<cluster id>/<the time in UTC>, with -2, -3, ... after the
// time when a run in the same second made one. Every directory it makes
// is for its owner only.
func NewOutDir(clusterID string, now time.Time) (string, error) {
	parent, err := clusterOutDir(clusterID)
	if err != nil {
		return "", fmt.Errorf("%w: give --out", err)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("the directory %s cannot be created: give --out", parent)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	for n := 1; n <= 100; n++ {
		name := stamp
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		dir := filepath.Join(parent, name)
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("the directory %s cannot be created: give --out", dir)
		}
	}
	return "", fmt.Errorf("no new directory could be made in %s for this second: give --out", parent)
}

// DetachedSuffix ends the name of a run's directory once a detach that
// ended well took its record file: RecordFilesOf no longer takes it.
const DetachedSuffix = ".detached"

// mine refuses a directory or a file that someone else could have put
// there or changed: one that is not this user's, or that the group or
// others may write.
func mine(path string, fi os.FileInfo) error {
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s may be written by others than you (mode %04o)", path, fi.Mode().Perm())
	}
	if err := ownedByMe(fi); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// runDirs returns the cluster's directory and the runs in it that no
// detach has taken yet. Everything on the way is this user's and written
// by nobody else; a link in place of a run's directory is refused, not
// followed.
func runDirs(clusterID string) (dir string, runs []string, err error) {
	dir, err = clusterOutDir(clusterID)
	if err != nil {
		return "", nil, err
	}
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return dir, nil, nil
	}
	if err != nil || !fi.IsDir() {
		return dir, nil, fmt.Errorf("%s is not a directory", dir)
	}
	if err := mine(dir, fi); err != nil {
		return dir, nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir, nil, fmt.Errorf("the directory %s cannot be read", dir)
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.Type()&os.ModeSymlink != 0 {
			return dir, nil, fmt.Errorf("%s is a link, not a directory attach made", path)
		}
		if !e.IsDir() || strings.HasSuffix(e.Name(), DetachedSuffix) {
			continue
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return dir, nil, fmt.Errorf("%s cannot be examined", path)
		}
		if err := mine(path, fi); err != nil {
			return dir, nil, err
		}
		runs = append(runs, path)
	}
	return dir, runs, nil
}

// RecordFilesOf returns the directory where attach keeps its runs for a
// cluster and every record file in it, one per run of "attach --apply"
// that wrote one and that no detach has taken yet, in the order of the
// names of their directories. A directory that is not there holds none.
// Only a regular file directly in a run's directory counts, and only one
// that is this user's and written by nobody else.
func RecordFilesOf(clusterID string) (dir string, files []string, err error) {
	dir, runs, err := runDirs(clusterID)
	if err != nil {
		return dir, nil, fmt.Errorf("%w: look at it, or give the record files with --record-file", err)
	}
	for _, run := range runs {
		file := filepath.Join(run, FileRecord)
		fi, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !fi.Mode().IsRegular() {
			return dir, nil, fmt.Errorf("%s is not a regular file: look at it, or give the record files with --record-file", file)
		}
		if err := mine(file, fi); err != nil {
			return dir, nil, fmt.Errorf("%w: look at it, or give the record files with --record-file", err)
		}
		files = append(files, file)
	}
	return dir, files, nil
}

// MarkDetached renames the runs whose record files a detach that ended
// well took, and no other, to their names with DetachedSuffix: a later
// "detach --cluster-id" takes only what a later attach wrote. files are
// what RecordFilesOf returned for the cluster; a run made after that
// listing is not touched. Each is checked again: a record file directly in
// a run's directory of the cluster, not yet marked, a directory and not a
// link, this user's. It returns the directories it renamed, and stops at
// the first it cannot rename.
func MarkDetached(clusterID string, files []string) ([]string, error) {
	dir, err := clusterOutDir(clusterID)
	if err != nil {
		return nil, err
	}
	var done []string
	seen := map[string]bool{}
	for _, file := range files {
		run := filepath.Dir(file)
		if seen[run] {
			continue
		}
		seen[run] = true
		if filepath.Base(file) != FileRecord || filepath.Dir(run) != dir || strings.HasSuffix(run, DetachedSuffix) {
			return done, fmt.Errorf("%s is not a record file of a run of %s in %s", file, clusterID, dir)
		}
		fi, err := os.Lstat(run)
		if err != nil || !fi.IsDir() {
			return done, fmt.Errorf("%s is not a directory", run)
		}
		if err := mine(run, fi); err != nil {
			return done, err
		}
		to := run + DetachedSuffix
		if _, err := os.Lstat(to); err == nil {
			return done, fmt.Errorf("%s cannot be renamed: %s is there already", run, to)
		}
		if err := os.Rename(run, to); err != nil {
			return done, fmt.Errorf("%s cannot be renamed to %s", run, to)
		}
		done = append(done, to)
	}
	return done, nil
}
