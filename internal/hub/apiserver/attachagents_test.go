package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// TestAgentsAttachSaysWhyNot: a new link either names the agents' address
// or says why it does not, and a hub that carries no minosctl says so first,
// since then the line fails on either address.
func TestAgentsAttachSaysWhyNot(t *testing.T) {
	ca := []byte("-----BEGIN CERTIFICATE-----\nca\n-----END CERTIFICATE-----\n")
	sum := "cd0000000000000000000000000000000000000000000000000000000000000c"
	full := AttachLinks{LinkURL: "https://link.example.test:8443", LinkCAPEM: ca, AgentsServeAttach: true, ScriptSHA256: sum}
	for _, c := range []struct {
		name  string
		links func(a *AttachLinks)
		want  server.AgentsAttachNotOffered
	}{
		{"served", func(*AttachLinks) {}, ""},
		{"no minosctl", func(a *AttachLinks) { a.ScriptSHA256 = "" }, server.AgentsAttachNoMinosctl},
		{"no minosctl, other process", func(a *AttachLinks) { a.ScriptSHA256, a.AgentsServeAttach, a.LinkCAPEM = "", false, nil }, server.AgentsAttachNoMinosctl},
		{"other process", func(a *AttachLinks) { a.AgentsServeAttach, a.LinkCAPEM = false, nil }, server.AgentsAttachOtherProcess},
		{"other process, CA from the store", func(a *AttachLinks) { a.AgentsServeAttach = false }, server.AgentsAttachOtherProcess},
	} {
		a := full
		c.links(&a)
		via, why := a.agentsAttach("minosd_attach_x", ca)
		switch {
		case c.want == "" && (via == nil || why != nil):
			t.Errorf("%s: via %v, why %v; want the agents' link", c.name, via, why)
		case c.want != "" && via != nil:
			t.Errorf("%s: names the agents' address", c.name)
		case c.want != "" && (why == nil || *why != c.want):
			t.Errorf("%s: why %v, want %s", c.name, why, c.want)
		}
	}
}
