package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
)

const linkCAAbout = `minosctl link-ca reads the certificate of the hub's link CA, the authority
agents check the hub's link address against, saves it to the file --out
names and prints its SHA-256 fingerprint. That file is what
"minosctl attach --apply" takes as --hub-ca-file. (It is not the
--link-ca-file of "attach --link", which is the authority of the hub's
public address.) It changes nothing.

The certificate is public; the hub never serves its key. Compare the
fingerprint printed here with the one the hub logs at start ("the link CA
was loaded", or "a new link CA was created", field fingerprint) before you
trust the file: that check does not depend on the connection the file came
over.

The file must not exist yet: nothing is overwritten. The credential is the
one minosctl login saved, or --token-file with --hub-url, as for whoami.

Exit codes: 0 saved; 1 refused or failed; 2 wrong usage.

Usage:
  minosctl link-ca --out FILE [--hub-url https://HOST[:PORT] --token-file FILE] [--hub-ca-file FILE]`

// linkCATimeout bounds the whole call.
const linkCATimeout = 30 * time.Second

func runLinkCA(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("link-ca", linkCAAbout, stderr)
	var hub hubFlags
	var out string
	hub.register(fs)
	fs.StringVar(&out, "out", "", "`file` to save the certificate to (PEM); it must not exist yet")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("link-ca", stderr)
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %s", shownArg(fs.Arg(0))))
	}
	if out == "" {
		return fail(2, errors.New("--out is required: the file to save the certificate to"))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, linkCATimeout)
	defer cancel()
	resp, err := c.GetLinkCAWithResponse(ctx)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
	case resp.StatusCode() == http.StatusOK:
		return fail(1, errors.New("the hub answered 200 with a body that is not the API's link CA"))
	case refusedCredential(resp.StatusCode()) != nil:
		return fail(1, refusedCredential(resp.StatusCode()))
	default:
		return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
	}
	certPEM, fingerprint, err := checkLinkCA(resp.JSON200.Authority, resp.JSON200.Fingerprint)
	if err != nil {
		return fail(1, err)
	}
	if err := writeNewFile(out, certPEM); err != nil {
		return fail(1, err)
	}
	fmt.Fprintf(stdout, "Saved the hub's link CA certificate to %s.\nSHA-256 fingerprint: %s\n", out, fingerprint)
	fmt.Fprintln(stderr, "Compare the fingerprint with the hub's log line \"a new link CA was created\" (its first start) or \"the link CA was loaded\" (every later one) before you give the file to minosctl attach --hub-ca-file.")
	return 0
}

// checkLinkCA takes what the hub sent only when it is one CA certificate in
// PEM, valid now, and the fingerprint is that certificate's. It returns the
// certificate as minosctl encodes it, never the bytes as they came.
func checkLinkCA(certificate, fingerprint string) ([]byte, string, error) {
	if err := attach.CheckHubCA([]byte(certificate)); err != nil {
		return nil, "", fmt.Errorf("the hub's answer is not a link CA certificate: %w", err)
	}
	block, rest := pem.Decode([]byte(certificate))
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, "", errors.New("the hub's answer holds more than one certificate; a link CA is one")
	}
	sum := sha256.Sum256(block.Bytes)
	got := hex.EncodeToString(sum[:])
	if got != fingerprint {
		return nil, "", fmt.Errorf("the hub's fingerprint %s is not the SHA-256 of the certificate it sent (%s): nothing was saved", printable(fingerprint), got)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes}), got, nil
}

// writeNewFile writes b to a file that does not exist yet, readable by
// others: a certificate is public.
func writeNewFile(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s exists: nothing is overwritten; name a new file", path)
		}
		return fmt.Errorf("cannot create %s: %v", path, err)
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(path)
		return fmt.Errorf("cannot write %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return fmt.Errorf("cannot write %s: %v", path, err)
	}
	return nil
}
