package agentimage

import (
	"strings"
	"testing"
)

const (
	d1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	d2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func TestTheFormOfAnImage(t *testing.T) {
	for _, ok := range []string{
		"ghcr.io/minosfleet/minosd-agent-manage@" + d1,
		"ghcr.io/minosfleet/minosd-agent-manage:v0.2.0@" + d1,
		"registry.example:5000/a/b:v1@" + d2,
		"localhost:5000/minosd-agent-manage@" + d1,
	} {
		if err := Valid(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "ghcr.io/minosfleet/minosd-agent-manage:v0.2.0",
		"ghcr.io/minosfleet/minosd-agent-manage@sha256:abc",
		"GHCR.io/minosfleet/minosd-agent-manage@" + d1,
		"ghcr.io/minosfleet/minosd-agent-manage@" + strings.ToUpper(d1),
		"minosd-agent-manage@" + d1,
		"ghcr.io/minosfleet/x@" + d1 + " ",
		"ghcr.io/" + strings.Repeat("a", MaxLen) + "@" + d1,
	} {
		if Valid(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestRepositoryAndDigest(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/minosfleet/minosd-agent-manage:v0.2.0@" + d1: "ghcr.io/minosfleet/minosd-agent-manage",
		"ghcr.io/minosfleet/minosd-agent-manage@" + d1:        "ghcr.io/minosfleet/minosd-agent-manage",
		"registry.example:5000/a/b:v1@" + d2:                  "registry.example:5000/a/b",
		"registry.example:5000/a/b@" + d2:                     "registry.example:5000/a/b",
		"not an image":                                        "",
	} {
		if got := Repository(in); got != want {
			t.Errorf("Repository(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Digest("registry.example:5000/a/b:v1@" + d2); got != d2 {
		t.Errorf("Digest = %q", got)
	}
	if Digest("x") != "" {
		t.Error("a digest of no image")
	}
}
