package hub

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/faults/faultstore"
)

// TestWhoAmIUnderEveryStoreFault: who am I reads nothing but what the check
// of the credential read, so a fault of the store at any step of the call,
// of any class, is that check's 503, never a 401 that would make a client
// take a good credential for a bad one, and never a 500. The answer then
// tells nothing of the server and carries no secret; with no fault it is
// the token's own answer.
func TestWhoAmIUnderEveryStoreFault(t *testing.T) {
	const path = "/api/v1alpha1/me"
	ref := newFaultyAPI(t)
	ref.fs.Disarm()
	code, body := ref.do(http.MethodGet, path, nil, "")
	steps := ref.fs.Log()
	ref.close()
	if code != http.StatusOK || !strings.Contains(body, `"kind":"token"`) || !strings.Contains(body, `"id":"tk-1"`) {
		t.Fatalf("the reference run: %d %s", code, body)
	}
	if len(steps) == 0 {
		t.Fatal("the reference run took no step of the store")
	}
	for _, s := range steps {
		if s.Write {
			t.Errorf("who am I wrote to the store: %+v", s)
		}
	}
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			for n := 1; ; n++ {
				if n > len(steps)+1 {
					t.Fatalf("the sweep did not end after the %d steps of the reference run", len(steps))
				}
				a := newFaultyAPI(t)
				if err := a.fs.Arm(n, class); err != nil {
					t.Fatal(err)
				}
				code, resp := a.do(http.MethodGet, path, nil, "")
				step, fired := a.fs.Fired()
				a.fs.Disarm()
				a.noSecret(fmt.Sprintf("the log, step %d", n), a.logs.String())
				a.close()
				if !fired {
					if code != http.StatusOK || n != len(steps)+1 {
						t.Errorf("with no fault, after %d steps (the reference took %d): %d %s", n-1, len(steps), code, resp)
					}
					return
				}
				what := fmt.Sprintf("the fault at step %d (%s)", step.N, step.Point)
				if code != http.StatusServiceUnavailable {
					t.Errorf("%s: %d %s, want 503", what, code, resp)
				}
				a.noSecret(what+": the answer", resp)
				if strings.Contains(resp, "sqlite") || strings.Contains(resp, "tk-1") {
					t.Errorf("%s: the answer tells of the server or the token: %s", what, resp)
				}
			}
		})
	}
}
