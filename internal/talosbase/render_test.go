package talosbase

import (
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
)

// Render leaves the base as it was, also in the fields the machinery's copy
// of a configuration shares with its source.
func TestRenderLeavesItsBase(t *testing.T) {
	base, err := configloader.NewFromBytes([]byte(`version: v1alpha1
machine:
  type: worker
  install:
    disk: /dev/sda
    grubUseUKICmdline: true
  nodeAnnotations:
    example/a: one
  features:
    imageCache:
      localEnabled: true
  baseRuntimeSpecOverrides:
    process:
      rlimits: one
cluster:
  network:
    cni:
      name: flannel
      flannel:
        kubeNetworkPoliciesEnabled: true
`), configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	before, err := base.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Compile([]byte(`machine:
  install:
    grubUseUKICmdline: false
  nodeAnnotations:
    example/a: two
    example/b: three
  features:
    imageCache:
      localEnabled: false
  baseRuntimeSpecOverrides:
    process:
      rlimits: two
cluster:
  network:
    cni:
      flannel:
        kubeNetworkPoliciesEnabled: false
`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Render(base, s)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := Equal(base, out); err != nil || len(d) == 0 {
		t.Errorf("the settings changed nothing: %v, %v", d, err)
	}
	// Nor when a settings before it says nothing: the copy is made for the
	// first patch, whichever settings holds it.
	nothing := Settings{Deletions: []byte("machine:\n  sysctls:\n    $patch: delete\n")}
	if again, err := RenderInTurn(base, nothing, s); err != nil {
		t.Error(err)
	} else if d, err := Equal(out, again); err != nil || len(d) > 0 {
		t.Errorf("after a settings of nothing: %v, %v; want the same", d, err)
	}
	after, err := base.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("the base was changed:\n%s\nit was\n%s", after, before)
	}
}

// Settings that say nothing, or remove only what the base lacks, give the
// base as it was given.
func TestRenderOfNothingIsTheBase(t *testing.T) {
	base, err := configloader.NewFromBytes([]byte("version: v1alpha1\nmachine:\n  type: worker\n"), configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Settings{
		"nothing":                 {},
		"a removal of the absent": {Deletions: []byte("machine:\n  nodeAnnotations:\n    $patch: delete\n")},
	} {
		if got, err := Render(base, s); err != nil || got != base {
			t.Errorf("%s: %v, %v; want the base itself", name, got, err)
		}
	}
}
