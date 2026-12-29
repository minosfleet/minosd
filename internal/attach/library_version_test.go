package attach

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/talosline"
)

// libraryClient is the version of the Talos client that minosctl's own
// runner answers, from the library this binary links: never a stand-in.
func libraryClient(t *testing.T) string {
	t.Helper()
	out, err := (&NativeRunner{}).Run(context.Background(), "talosctl", []string{"version", "--client", "--short"}, nil)
	if err != nil {
		t.Fatalf("the built-in client does not say its version: %v", err)
	}
	v := clientVersionRE.FindString(string(out))
	if v == "" {
		t.Fatalf("the built-in client's answer holds no version: %q", out)
	}
	return v
}

// The Talos library minosctl links may be of a line newer than every
// supported one (it is now): attach, attach again, the dry run of detach
// and detach itself take it on the oldest and the newest supported line.
func TestTheBuiltInLibraryServesEverySupportedLine(t *testing.T) {
	client := libraryClient(t)
	if !minorAtLeast(minorOf(client), talosline.Newest()) {
		t.Fatalf("the library (%s) is older than the newest supported line %s", client, talosline.Newest())
	}
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f, a, m, _ := attachedWith(t, version, func(f *fakeCluster) { f.clientVersion = client })
			if f.clientVersion != client {
				t.Fatalf("the client is %s, want the library's %s", f.clientVersion, client)
			}
			line, err := a.DetectLine(context.Background())
			if err != nil || line != m.Line {
				t.Fatalf("the line read with the library's client: %q, %v", line, err)
			}
			// Attach again over what is there.
			dir := t.TempDir()
			if err := m.Write(dir); err != nil {
				t.Fatal(err)
			}
			var again bytes.Buffer
			if err := a.Apply(context.Background(), m, dir, &again); err != nil {
				t.Fatalf("attach again: %v\n%s", err, again.String())
			}
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			if strings.Contains(listing.String(), "with a minosctl whose Talos library") {
				t.Fatalf("the dry run of detach refuses the library's client:\n%s", listing.String())
			}
			var out bytes.Buffer
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("detach: %v\n%s", err, out.String())
			}
			if got := f.conf["10.6.0.2"].feature(); got.equal(ours(m.Line)) {
				t.Errorf("detach left the feature attach wrote: %s", got)
			}
		})
	}
}

// A client older than the cluster's line is refused, and one whose version
// cannot be read is refused in words of its own, both before any change.
func TestAClientOlderOrUnreadableIsRefusedInItsOwnWords(t *testing.T) {
	for _, c := range []struct{ cluster, client, says string }{
		{"v1.14.5", "v1.13.12", "older than Talos 1.14"},
		{"v1.14.5", "", "cannot be read as a Talos version"},
	} {
		f := newFakeCluster(t, c.cluster)
		f.clientVersion = c.client
		_, err := f.access1().DetectLine(context.Background())
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("client %q on %s: %v, want it to say %q", c.client, c.cluster, err, c.says)
		}
		if len(f.mutations) != 0 {
			t.Errorf("changed the cluster before refusing: %v", f.mutations)
		}
	}
}
