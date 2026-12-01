package livelist_test

import (
	"testing"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
)

// TestTheLineIsReadAsTheIntentReadsIt holds the copy of intent.Line here to
// the original.
func TestTheLineIsReadAsTheIntentReadsIt(t *testing.T) {
	for _, tag := range []string{"v1.13.12", "v1.14.5", "v1.14.0-beta.1", "1.14.5", "v1.14", "v1.15.0", "v2.14.0", "v01.014.1", "v1.1234.0", "vx.14.0", "v1.14.", ""} {
		major, minor, ok := intent.Line(tag)
		_, managed := livelist.For(tag)
		want := ok && major == 1 && (minor == 13 || minor == 14)
		if managed != want {
			t.Errorf("%q: managed %v, intent.Line says %d.%d %v", tag, managed, major, minor, ok)
		}
	}
}

// TestSettableIsWhatTheEngineChanges: allowed, refused, denied and locked
// out, on each line.
func TestSettableIsWhatTheEngineChanges(t *testing.T) {
	l13, _ := livelist.Named("1.13")
	l14, _ := livelist.Named("1.14")
	cases := []struct {
		line livelist.Line
		kind string
		path []string
		want bool
	}{
		{l13, "v1alpha1", []string{"machine", "kubelet", "extraArgs", "max-pods"}, true},
		{l13, "v1alpha1", []string{"machine", "kubelet", "extraArgs", "kubeconfig"}, false},
		{l13, "v1alpha1", []string{"cluster", "apiServer", "extraArgs", "bind-address"}, false},
		{l13, "v1alpha1", []string{"cluster", "apiServer", "extraArgs", "feature-gates"}, true},
		{l13, "v1alpha1", []string{"cluster", "etcd", "extraArgs", "x"}, false},
		{l13, "v1alpha1", []string{"machine", "env", "A"}, false},
		{l14, "v1alpha1", []string{"machine", "files"}, false},
		{l13, "KubeNodeConfig", []string{"labels", "a"}, false},
		{l14, "KubeNodeConfig", []string{"labels", "a"}, true},
		{l14, "v1alpha1", []string{"machine", "install", "image"}, false},
	}
	for _, c := range cases {
		if got := c.line.Settable(c.kind, c.path); got != c.want {
			t.Errorf("%s %v: %v, want %v", c.kind, c.path, got, c.want)
		}
	}
}
