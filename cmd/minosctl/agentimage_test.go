package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
)

// The observe agent of v0.2.0-alpha.4 as the release published it, with the
// signature the release workflow made for it.
const (
	alpha4Observe       = "ghcr.io/minosfleet/minosd-agent:v0.2.0-alpha.4@sha256:ad56a971a241a0d472df164aa0acf408209eebe3de2338fc0917483cef4c14fa"
	alpha4ObserveBundle = "../../internal/agent/signature/testdata/observe-v0.2.0-alpha.4.sigstore.json"
	alpha4ManageBundle  = "../../internal/agent/signature/testdata/manage-v0.2.0-alpha.4.sigstore.json"
	alpha4Manage        = "ghcr.io/minosfleet/minosd-agent-manage:v0.2.0-alpha.4@sha256:2118311df9c6d50a445eb8d939632b1aca6256670d415485c2d193341da32e0f"
)

// registryGives makes the registry answer with the bundle of file, or err.
func registryGives(t *testing.T, file string, err error) *int {
	t.Helper()
	calls := 0
	old := fetchSignature
	t.Cleanup(func() { fetchSignature = old })
	fetchSignature = func(_ context.Context, image string) ([]byte, error) {
		calls++
		if err != nil {
			return nil, err
		}
		b, rerr := os.ReadFile(file)
		if rerr != nil {
			t.Fatal(rerr)
		}
		return b, nil
	}
	return &calls
}

// The hub's link chooses the agent image; minosctl takes it only as the
// observe agent minosd's release workflow signed, of minosctl's own
// release, or as the image the owner names.
func TestTheLinksImageIsTakenOnlyAsASignedReleaseOrTheOwnersOwn(t *testing.T) {
	other := strings.Replace(alpha4Observe, "sha256:ad56", "sha256:bd56", 1)
	for _, c := range []struct {
		name, image, trusted, own, bundle string
		fetchErr                          error
		says                              string // "" accepts
		fetches                           int
	}{
		{name: "the release's own observe agent", image: alpha4Observe, own: "v0.2.0-alpha.4", bundle: alpha4ObserveBundle, fetches: 1},
		{name: "a development minosctl takes any release", image: alpha4Observe, own: "0.0.0-dev", bundle: alpha4ObserveBundle, fetches: 1},
		{name: "another release's agent", image: alpha4Observe, own: "v0.2.0-alpha.11", bundle: alpha4ObserveBundle, says: "another release's agent", fetches: 1},
		{name: "another digest under the signature", image: other, own: "v0.2.0-alpha.4", bundle: alpha4ObserveBundle, says: "otherDigest", fetches: 1},
		{name: "the manage agent's signature on another digest", image: alpha4Observe, own: "v0.2.0-alpha.4", bundle: alpha4ManageBundle, says: "otherDigest", fetches: 1},
		{name: "the manage agent served as the observe agent", image: alpha4Manage, own: "v0.2.0-alpha.4", bundle: alpha4ManageBundle, says: "otherAgentImage", fetches: 1},
		{name: "no signature in the registry", image: alpha4Observe, own: "v0.2.0-alpha.4", fetchErr: agentsig.ErrNoSignature, says: "holds no signature", fetches: 1},
		{name: "a registry that cannot be reached", image: alpha4Observe, own: "v0.2.0-alpha.4", fetchErr: errors.New("dial: refused"), says: "could not be reached", fetches: 1},
		{name: "a registry on a private address", image: "10.0.0.5:5000/minosd-agent@sha256:" + strings.Repeat("ab", 32), own: "v0.2.0-alpha.4", bundle: alpha4ObserveBundle, says: "without HTTPS", fetches: 0},
		{name: "a registry on localhost", image: "localhost:5000/minosd-agent@sha256:" + strings.Repeat("ab", 32), own: "v0.2.0-alpha.4", bundle: alpha4ObserveBundle, says: "without HTTPS", fetches: 0},
		{name: "the owner's own image", image: other, trusted: other, own: "v0.2.0-alpha.4", fetchErr: errors.New("must not be read"), fetches: 0},
		{name: "not the owner's image", image: alpha4Observe, trusted: other, own: "v0.2.0-alpha.4", says: "not the one --trust-agent-image names", fetches: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := registryGives(t, c.bundle, c.fetchErr)
			said, err := checkServedImage(context.Background(), c.image, c.trusted, c.own)
			switch {
			case c.says == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)):
				t.Errorf("got %q, %v; want a refusal saying %q", said, err, c.says)
			}
			if *calls != c.fetches {
				t.Errorf("the registry was read %d times, want %d", *calls, c.fetches)
			}
			if err != nil && strings.Contains(err.Error(), "dial: refused") {
				t.Errorf("the refusal quotes the registry's answer: %v", err)
			}
		})
	}
}

// The command manage on|off runs is pasted from the hub's console, so the
// image it names is the hub's choice: it is taken only as the release's
// agent of that mode, signed, or as the owner's own.
func TestTheModesImageIsTakenOnlyAsTheModesSignedReleaseOrTheOwnersOwn(t *testing.T) {
	other := strings.Replace(alpha4Manage, "sha256:2118", "sha256:3118", 1)
	for _, c := range []struct {
		name           string
		on             bool
		image, trusted string
		own            string // "" is v0.2.0-alpha.4
		bundle         string
		says           string // "" accepts
		fetches        int
	}{
		{name: "on: the release's manage agent", on: true, image: alpha4Manage, bundle: alpha4ManageBundle, fetches: 1},
		{name: "off: the release's observe agent", image: alpha4Observe, bundle: alpha4ObserveBundle, fetches: 1},
		{name: "on: the observe agent as the manage image", on: true, image: alpha4Observe, bundle: alpha4ObserveBundle, says: "signed as its manage agent (otherAgentImage)", fetches: 1},
		{name: "off: the manage agent as the observe image", image: alpha4Manage, bundle: alpha4ManageBundle, says: "signed as its observe agent (otherAgentImage)", fetches: 1},
		{name: "on: another digest under the signature", on: true, image: other, bundle: alpha4ManageBundle, says: "otherDigest", fetches: 1},
		{name: "on: the owner's own image", on: true, image: other, trusted: other, fetches: 0},
		{name: "on: not the owner's image", on: true, image: alpha4Manage, trusted: other, says: "--agent-manage-image names the agent image", fetches: 0},
		{name: "on: another release's agent", on: true, image: alpha4Manage, own: "v0.2.0-alpha.11", bundle: alpha4ManageBundle, says: "minosctl applies only its own release's agent", fetches: 1},
		{name: "on: a development minosctl takes any release", on: true, image: alpha4Manage, own: "0.0.0-dev", bundle: alpha4ManageBundle, fetches: 1},
		{name: "off: a registry without HTTPS", image: "localhost:5000/minosd-agent@sha256:" + strings.Repeat("ab", 32), bundle: alpha4ObserveBundle, says: "without HTTPS", fetches: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := registryGives(t, c.bundle, nil)
			own := c.own
			if own == "" {
				own = "v0.2.0-alpha.4"
			}
			said, err := checkModeImage(context.Background(), c.on, c.image, c.trusted, own)
			switch {
			case c.says == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.says != "" && (err == nil || !strings.Contains(err.Error(), c.says)):
				t.Errorf("got %q, %v; want a refusal saying %q", said, err, c.says)
			case c.trusted != "" && err == nil && !strings.HasPrefix(said, "NOT CHECKED"):
				t.Errorf("the owner's image is said %q", said)
			}
			if *calls != c.fetches {
				t.Errorf("the registry was read %d times, want %d", *calls, c.fetches)
			}
		})
	}
}

// A refused image stops manage on before anything of the cluster is read.
func TestManageOnRefusesTheImageBeforeItReadsTheCluster(t *testing.T) {
	r := withRunner(t)
	registryGives(t, "", agentsig.ErrNoSignature)
	kc := t.TempDir() + "/kubeconfig"
	if err := os.WriteFile(kc, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := minosctl("manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--agent-manage-image", alpha4Manage, "--yes")
	if code != 1 || !strings.Contains(stderr, "holds no signature") || !strings.Contains(stderr, "Nothing in the cluster was read or changed") || !strings.Contains(stderr, "--trust-agent-image") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if r.calls != 0 {
		t.Errorf("%d tools were run", r.calls)
	}
}

// manage off checks its image as the observe agent's, with minosctl's own
// version, and says that a refusal leaves the agent as it is.
func TestManageOffChecksTheObserveImageOfItsOwnRelease(t *testing.T) {
	r := withRunner(t)
	kc := t.TempDir() + "/kubeconfig"
	if err := os.WriteFile(kc, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := version
	t.Cleanup(func() { version = old })
	for _, c := range []struct {
		name, image, bundle, version, says string
	}{
		{"the manage agent as the observe image", alpha4Manage, alpha4ManageBundle, "v0.2.0-alpha.4", "signed as its observe agent (otherAgentImage)"},
		{"the observe agent of another release", alpha4Observe, alpha4ObserveBundle, "v0.2.0-alpha.11", "the kubectl commands that take the manage mode back"},
	} {
		t.Run(c.name, func(t *testing.T) {
			registryGives(t, c.bundle, nil)
			version = c.version
			code, _, stderr := minosctl("manage", "off", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--agent-image", c.image, "--yes")
			if code != 1 || !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "in the manage mode if it is in it") {
				t.Errorf("exit %d: %s", code, stderr)
			}
		})
	}
	if r.calls != 0 {
		t.Errorf("%d tools were run", r.calls)
	}
}

// TestAttachApplyChecksTheGivenImage: without a link, attach --apply takes
// --agent-image only as the release's observe agent, signed, or as the
// image the owner names with --trust-agent-image: the console's join token
// dialog prints the hub's image into that command. A refusal comes before
// the cluster is read; a dry run reads no registry.
func TestAttachApplyChecksTheGivenImage(t *testing.T) {
	for _, c := range []struct {
		name, image, trusted, bundle string
		dryRun                       bool
		says                         string // "" goes on to the cluster
		fetches                      int
	}{
		{name: "no signature in the registry", image: testAgentImage, says: "holds no signature", fetches: 1},
		{name: "the release's observe agent", image: alpha4Observe, bundle: alpha4ObserveBundle, fetches: 1},
		{name: "the manage agent as the observe agent", image: alpha4Manage, bundle: alpha4ManageBundle, says: "otherAgentImage", fetches: 1},
		{name: "the owner's own", image: testAgentImage, trusted: testAgentImage, fetches: 0},
		{name: "not the owner's own", image: alpha4Observe, trusted: testAgentImage, says: "not the one --trust-agent-image names", fetches: 0},
		{name: "a dry run", image: testAgentImage, dryRun: true, fetches: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := withRunner(t)
			var fetchErr error
			if c.bundle == "" {
				fetchErr = agentsig.ErrNoSignature
			}
			calls := registryGives(t, c.bundle, fetchErr)
			args, _ := applyArgs(t)
			args = withoutFlag(withoutFlag(withoutFlag(args, "--talos-line"), "--agent-image"), "--trust-agent-image")
			args = append(args, "--agent-image", c.image)
			if c.trusted != "" {
				args = append(args, "--trust-agent-image", c.trusted)
			}
			files := clusterFiles(t)
			if c.dryRun {
				files = append(withoutFlag(files, "--yes"), "--dry-run")
			}
			args = append(append(args, files...), "--apply")
			code, _, stderr := minosctl(args...)
			if *calls != c.fetches {
				t.Errorf("the registry was read %d times, want %d", *calls, c.fetches)
			}
			if c.says != "" {
				if code != 1 || !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "Nothing in the cluster was read or changed") || r.calls != 0 {
					t.Errorf("exit %d, %d tools run: %s", code, r.calls, stderr)
				}
				return
			}
			if r.calls == 0 {
				t.Errorf("the cluster was not read (exit %d): %s", code, stderr)
			}
		})
	}
}

// The observe image manage on writes into manage-off.yaml is checked as
// manage off checks it, before anything of the cluster is read: vouching
// for the manage image does not vouch for it. The same image for both
// modes is refused at once.
func TestManageOnChecksTheWayBacksImage(t *testing.T) {
	r := withRunner(t)
	registryGives(t, "", agentsig.ErrNoSignature)
	kc := t.TempDir() + "/kubeconfig"
	if err := os.WriteFile(kc, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--yes",
		"--agent-manage-image", alpha4Manage, "--trust-agent-image", alpha4Manage}
	code, _, stderr := minosctl(append(args, "--agent-image", alpha4Observe)...)
	if code != 1 || !strings.Contains(stderr, "holds no signature") || !strings.Contains(stderr, "Nothing in the cluster was read or changed") ||
		!strings.Contains(stderr, "give --trust-agent-image a second time naming it; or leave out --agent-image") {
		t.Errorf("an unsigned observe image: exit %d: %s", code, stderr)
	}
	// Without --trust-agent-image too. The release's manage image is
	// signed, the observe one is not.
	oldVersion, oldFetch := version, fetchSignature
	t.Cleanup(func() { version, fetchSignature = oldVersion, oldFetch })
	version = "v0.2.0-alpha.4"
	fetchSignature = func(_ context.Context, image string) ([]byte, error) {
		if image != alpha4Manage {
			return nil, agentsig.ErrNoSignature
		}
		return os.ReadFile(alpha4ManageBundle)
	}
	code, _, stderr = minosctl("manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--yes",
		"--agent-manage-image", alpha4Manage, "--agent-image", alpha4Observe)
	if code != 1 || !strings.Contains(stderr, "give --trust-agent-image a second time naming it; or leave out --agent-image") || strings.Contains(stderr, "type --trust-agent-image") {
		t.Errorf("an unsigned observe image, no trust: exit %d: %s", code, stderr)
	}
	fetchSignature = oldFetch
	code, _, stderr = minosctl(append(args, "--agent-image", alpha4Manage)...)
	if code != 2 || !strings.Contains(stderr, "the same image as --agent-manage-image") {
		t.Errorf("one image for both modes: exit %d: %s", code, stderr)
	}
	if r.calls != 0 {
		t.Errorf("%d tools were run", r.calls)
	}
}

// manage on takes --trust-agent-image twice, so that an owner of their
// own builds vouches for both images and still gets manage-off.yaml. Each
// image vouched for must be one given; elsewhere the flag is taken once.
func TestManageOnVouchesForBothImages(t *testing.T) {
	withRunner(t)
	registryGives(t, "", agentsig.ErrNoSignature)
	kc := t.TempDir() + "/kubeconfig"
	if err := os.WriteFile(kc, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	on := []string{"manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--yes",
		"--agent-manage-image", alpha4Manage, "--agent-image", alpha4Observe}
	attachLine, _ := attachArgs(t)
	_, _, stderr := minosctl(append(on, "--trust-agent-image", alpha4Manage, "--trust-agent-image", alpha4Observe)...)
	for _, want := range []string{
		"The agent's image: " + alpha4Manage + " (NOT CHECKED: taken on --trust-agent-image",
		"The observe image of manage-off.yaml: " + alpha4Observe + " (NOT CHECKED: taken on --trust-agent-image",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("both images vouched for: %q is not said:\n%s", want, stderr)
		}
	}
	// The observe image alone vouched for: the manage image's signature
	// is read, and it has none.
	code, _, stderr := minosctl(append(on, "--trust-agent-image", alpha4Observe)...)
	if code != 1 || !strings.Contains(stderr, "holds no signature") || strings.Contains(stderr, "The observe image of manage-off.yaml") {
		t.Errorf("only the observe image vouched for: exit %d: %s", code, stderr)
	}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"an image vouched for that is none given", append(on, "--trust-agent-image", alpha4Manage, "--trust-agent-image", testAgentImage), "is none of the images given"},
		{"three", append(on, "--trust-agent-image", alpha4Manage, "--trust-agent-image", alpha4Observe, "--trust-agent-image", testAgentImage), "given more than 2 times"},
		{"twice on manage off", []string{"manage", "off", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", kc, "--kube-context", "admin@fake", "--yes",
			"--agent-image", alpha4Observe, "--trust-agent-image", alpha4Observe, "--trust-agent-image", alpha4Observe}, "given more than once"},
		// attachArgs vouches for its image once already.
		{"twice on attach", append(attachLine, "--trust-agent-image", testAgentImage), "given more than once"},
		{"no image", append(on, "--trust-agent-image", "not-an-image"), "--trust-agent-image:"},
	} {
		code, _, stderr := minosctl(c.args...)
		if code != 2 || !strings.Contains(stderr, c.says) || strings.Contains(stderr, "Usage") || strings.Count(stderr, "\n") > 3 {
			t.Errorf("%s: exit %d, want 2 saying %q in a line or two, not the help: %s", c.name, code, c.says, stderr)
		}
	}
}

// manage on writes manage-off.yaml into a new directory of the cluster
// beside attach's runs, for its owner only, never over a file; each run
// gets its own.
func TestManageOffFileIsTheOwnersOnly(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	// No umask hides a mode the code asked for.
	was := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(was) })
	const id = "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	first, err := writeManageOff(id, []byte("one\n"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeManageOff(id, []byte("two\n"))
	if err != nil {
		t.Fatal(err)
	}
	root, _ := attach.OutRoot()
	for _, path := range []string{first, second} {
		if filepath.Dir(filepath.Dir(path)) != filepath.Join(root, id) || filepath.Base(path) != attach.FileManageOff {
			t.Errorf("written at %s, want %s/<run>/%s", path, filepath.Join(root, id), attach.FileManageOff)
		}
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, mode %v, want 0600", path, err, fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(path))
		if err != nil || di.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, mode %v, want 0700", filepath.Dir(path), err, di.Mode().Perm())
		}
	}
	if first == second {
		t.Error("two runs wrote into one directory")
	}
	if b, _ := os.ReadFile(first); string(b) != "one\n" {
		t.Errorf("the first file holds %q", b)
	}
}

// The way back manage on prints is a command one can run: on a line of
// its own, with no full stop after the image, the observe image given or
// a placeholder that says where the image is shown, and the trust flag
// said in words for an image the owner vouched for.
func TestManageOnPrintsTheWayBack(t *testing.T) {
	const id = "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	var b bytes.Buffer
	manageOnBack(&b, id, "/home/o/my kube", "admin@c", alpha4Observe, false)
	done(&b, "The agent of "+id+" is in the manage mode")
	line := "  minosctl manage off --cluster-id " + id + " --kubeconfig '/home/o/my kube' --kube-context admin@c --agent-image " + alpha4Observe + "\n"
	if !strings.Contains(b.String(), line) {
		t.Errorf("with the observe image, no line %q in:\n%s", line, b.String())
	}
	b.Reset()
	manageOnBack(&b, id, "/k", "admin@c", "", false)
	if !strings.Contains(b.String(), "--agent-image OBSERVE-IMAGE@sha256:DIGEST\nOBSERVE-IMAGE is the observe image of the hub's release") {
		t.Errorf("without the observe image:\n%s", b.String())
	}
	b.Reset()
	manageOnBack(&b, id, "/k", "admin@c", alpha4Observe, true)
	if !strings.Contains(b.String(), "--agent-image "+alpha4Observe+"\nFor your own build of the observe image, type --trust-agent-image naming it too.") {
		t.Errorf("an observe image vouched for:\n%s", b.String())
	}
}
