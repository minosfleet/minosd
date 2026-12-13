//go:build devtool

// Command unpackzip unpacks a zip archive for the Makefile, so that the
// build needs no unzip on the machine: the Go toolchain is there anyway.
//
//	go run -tags devtool ./tools/unpackzip ARCHIVE DIRECTORY PREFIX...
//
// It writes the files of ARCHIVE whose names start with one of the
// prefixes into DIRECTORY, which must exist, and keeps whether a file is
// executable. The Makefile checks the archive against a pinned sha256
// before it calls this. Even so, nothing is written outside DIRECTORY:
// every path is opened beneath it (os.Root), a name that is absolute or
// holds ".." is refused, and so is anything that is not a regular file or
// a directory.
package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// maxFileBytes bounds one unpacked file: protoc itself has a few megabytes.
const maxFileBytes = 256 << 20

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: unpackzip ARCHIVE DIRECTORY PREFIX...")
		os.Exit(2)
	}
	if err := unpack(os.Args[1], os.Args[2], os.Args[3:]); err != nil {
		fmt.Fprintln(os.Stderr, "unpackzip:", err)
		os.Exit(1)
	}
}

func unpack(archive, dir string, prefixes []string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	written := 0
	for _, f := range r.File {
		name := f.Name
		wanted := false
		for _, p := range prefixes {
			wanted = wanted || strings.HasPrefix(name, p)
		}
		if !wanted {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != strings.TrimSuffix(name, "/") || strings.Contains(name, `\`) {
			return fmt.Errorf("%s holds the name %q, which does not stay inside a directory", archive, name)
		}
		mode := f.Mode()
		switch {
		case mode.IsDir():
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			continue
		case !mode.IsRegular():
			return fmt.Errorf("%s holds %q, which is neither a file nor a directory", archive, name)
		}
		if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if mode.Perm()&0o111 != 0 {
			perm = 0o755
		}
		if err := write(root, f, name, perm); err != nil {
			return err
		}
		written++
	}
	if written == 0 {
		return fmt.Errorf("%s holds no file under %v", archive, prefixes)
	}
	return nil
}

func write(root *os.Root, f *zip.File, name string, perm os.FileMode) error {
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, maxFileBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxFileBytes {
		err = fmt.Errorf("%q is larger than %d bytes", name, maxFileBytes)
	}
	return err
}
