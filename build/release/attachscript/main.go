//go:build devtool

// Command attachscript writes the release's attach.sh: the script of the
// attach line, holding the sums of the release's three minosctl archives,
// read from a list in the form of checksums.txt (what the hub's image
// carries, build/release/clients.sh).
//
// Usage: go run -tags devtool ./build/release/attachscript -version vX.Y.Z -list FILE -o FILE
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/minosfleet/minosd/internal/attachscript"
)

func main() {
	version := flag.String("version", "", "the release's version, vX.Y.Z")
	list := flag.String("list", "", "the list of the minosctl archives' sums")
	out := flag.String("o", "", "the file to write")
	flag.Parse()
	if err := run(*version, *list, *out); err != nil {
		fmt.Fprintln(os.Stderr, "attachscript:", err)
		os.Exit(1)
	}
}

func run(version, list, out string) error {
	if version == "" || list == "" || out == "" || flag.NArg() > 0 {
		return fmt.Errorf("usage: attachscript -version vX.Y.Z -list FILE -o FILE")
	}
	b, err := os.ReadFile(list)
	if err != nil {
		return err
	}
	sums, err := attachscript.SumsOf(version, b)
	if err != nil {
		return err
	}
	// A release's script names every platform minosctl is built for.
	if len(sums) != len(attachscript.Platforms) {
		return fmt.Errorf("%s names %d of the %d minosctl archives of %s", list, len(sums), len(attachscript.Platforms), version)
	}
	script, err := attachscript.Render(attachscript.Params{Version: version, Sums: sums})
	if err != nil {
		return err
	}
	return os.WriteFile(out, script, 0o644)
}
