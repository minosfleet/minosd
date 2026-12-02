//go:build devtool

// Command trustedroot refreshes the Sigstore trusted root that the manage
// agent checks an update's signature against (make agent-trusted-root).
//
// It reads the target trusted_root.json from Sigstore's public TUF
// repository through sigstore-go's TUF client, which checks the whole TUF
// chain from the root of trust built into sigstore-go, and writes it with
// its SHA-256 next to it. The agent never fetches it: the file is built
// into the manage binary, and a test holds it to the recorded SHA-256.
//
//	go run -tags devtool ./tools/trustedroot internal/agent/signature
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: trustedroot DIR")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "trustedroot:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	cache, err := os.MkdirTemp("", "trustedroot-tuf-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cache)
	c, err := tuf.New(tuf.DefaultOptions().WithCachePath(cache))
	if err != nil {
		return fmt.Errorf("the TUF repository %s: %w", tuf.DefaultMirror, err)
	}
	b, err := c.GetTarget("trusted_root.json")
	if err != nil {
		return fmt.Errorf("the target trusted_root.json: %w", err)
	}
	// What is written must be a root the verifier reads.
	if _, err := root.NewTrustedRootFromJSON(b); err != nil {
		return fmt.Errorf("the target trusted_root.json does not read as a trusted root: %w", err)
	}
	sum := sha256.Sum256(b)
	if err := os.WriteFile(filepath.Join(dir, "trusted_root.json"), b, 0o644); err != nil {
		return err
	}
	line := hex.EncodeToString(sum[:]) + "  trusted_root.json\n"
	if err := os.WriteFile(filepath.Join(dir, "trusted_root.json.sha256"), []byte(line), 0o644); err != nil {
		return err
	}
	fmt.Print(line)
	return nil
}
