//go:build manage

package main

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"
)

// The manage build makes the engine only inside a pod; outside one it says
// so, and it is not the observe build's refusal.
func TestTheManageBuildMakesTheEngineInAPod(t *testing.T) {
	if buildKind != "manage" {
		t.Errorf("the build says it is %q", buildKind)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if ok, err := newEngine(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))); ok != nil || err == nil || errors.Is(err, errNotHere) {
		t.Errorf("an engine outside a pod: %v, %v", ok, err)
	}
}

// errNotHere stands for the observe build's refusal, which this build does
// not have.
var errNotHere = errors.New("not this build")
