package hub

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// The link of a process is told of apply requests only when the API runs
// in that process, and what the API is given is that link's word.
func TestTheLinkIsToldOfRequestsOnlyBesideTheAPI(t *testing.T) {
	for role, want := range map[Role]bool{RoleAll: true, RoleAPI: true, RoleGateway: false, RoleWorker: false} {
		if got := linkHearsWords(&Config{Role: role}); got != want {
			t.Errorf("role %s: the link hears words %v; want %v", role, got, want)
		}
	}
	if applyWordOf(nil) != nil {
		t.Error("a process without a link gives the API a word")
	}
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv, err := link.New(link.Options{CA: ca, Store: st, DNSNames: []string{"hub.example.test"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	word := applyWordOf(srv)
	if word == nil {
		t.Fatal("a process with a link gives the API no word")
	}
	word("cl-1")
	if n := srv.WordsTold(); n != 1 {
		t.Errorf("the link was told %d words; want 1", n)
	}
}
