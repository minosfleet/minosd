package link

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// refusalsDeclared reads, from the package's source, every constant of the
// type Refusal and its word.
func refusalsDeclared(t *testing.T) map[string]Refusal {
	t.Helper()
	f, err := parser.ParseFile(gotoken.NewFileSet(), "link.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Refusal{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != gotoken.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "Refusal" {
				continue
			}
			for i, name := range v.Names {
				word, err := strconv.Unquote(v.Values[i].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				out[name.Name] = Refusal(word)
			}
		}
	}
	return out
}

// refusingEnrolment answers every Pickup with the refusal its cluster id
// names, as a call's own answer.
type refusingEnrolment struct {
	linkv1alpha1connect.UnimplementedAgentEnrolmentHandler
	s *Server
}

func (h refusingEnrolment) Pickup(ctx context.Context, req *connect.Request[linkv1alpha1.PickupRequest]) (*connect.Response[linkv1alpha1.PickupResponse], error) {
	return nil, h.s.refusedError(ctx, Refusal(req.Msg.GetClusterId()), "", "test")
}

// No refusal is answered without a code: every word the package declares
// is in Refusals, and each, answered as a call's error or by the link
// before any call, comes on the wire with a status that is not the one of
// a fault and, for a call, a code of the protocol that is not "unknown".
func TestEveryRefusalIsAnsweredWithItsCode(t *testing.T) {
	declared := refusalsDeclared(t)
	// Counted by hand in link.go: handshake, certificate, unknown, revoked,
	// unavailable, join, request, busy, overload, fenced, report, size,
	// otherCluster, form.
	if len(declared) != 14 {
		t.Errorf("%d refusals read from link.go, want the 14 counted there", len(declared))
	}
	for name, word := range declared {
		if !slices.Contains(Refusals, word) {
			t.Errorf("%s (%q) is not in Refusals", name, word)
		}
	}
	if len(Refusals) != len(declared) {
		t.Errorf("Refusals has %d words, the package declares %d", len(Refusals), len(declared))
	}
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{CA: ca, Store: openStore(t, "sqlite"), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), IPs: []net.IP{net.ParseIP("127.0.0.1")}})
	if err != nil {
		t.Fatal(err)
	}
	path, handler := linkv1alpha1connect.NewAgentEnrolmentHandler(refusingEnrolment{s: srv})
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	mux.HandleFunc("/refuse/", func(w http.ResponseWriter, r *http.Request) {
		srv.refuse(w, r, Refusal(strings.TrimPrefix(r.URL.Path, "/refuse/")), "", nil)
	})
	hs := httptest.NewServer(mux)
	defer hs.Close()
	for _, word := range Refusals {
		// As a call's error: the protocol's own body names the code.
		body, err := proto.Marshal(&linkv1alpha1.PickupRequest{ClusterId: string(word)})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hs.Client().Post(hs.URL+linkv1alpha1connect.AgentEnrolmentPickupProcedure, callContentType, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var answer struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &answer)
		var known connect.Code
		if resp.StatusCode == http.StatusInternalServerError || known.UnmarshalText([]byte(answer.Code)) != nil ||
			strings.HasPrefix(answer.Code, "code_") || known == connect.CodeUnknown || known == connect.CodeInternal ||
			resp.Header.Get(RefusedHeader) != string(word) {
			t.Errorf("%q as a call's error: HTTP %d, %s", word, resp.StatusCode, raw)
		}
		if word == RefusedForm && answer.Code != "failed_precondition" {
			t.Errorf("%q as a call's error has the code %q, want failed_precondition, the code of otherCluster", word, answer.Code)
		}
		// Before any call: the link's own answer.
		resp, err = hs.Client().Get(hs.URL + "/refuse/" + string(word))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		var refused map[string]string
		if resp.StatusCode < 400 || resp.StatusCode >= 500 && resp.StatusCode != http.StatusServiceUnavailable ||
			json.Unmarshal(raw, &refused) != nil || refused["refused"] != string(word) || resp.Header.Get(RefusedHeader) != string(word) {
			t.Errorf("%q before any call: HTTP %d, %s", word, resp.StatusCode, raw)
		}
	}
}
