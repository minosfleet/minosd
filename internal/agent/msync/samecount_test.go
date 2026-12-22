package msync

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	agentupgrade "github.com/minosfleet/minosd/internal/agent/upgrade"
)

// Two control planes that render as many manifests, one of them another
// object, differ: the sync is refused. Made from either, it would delete the
// object only the other one renders.
func TestControlPlanesThatRenderAsManyManifestsCanDiffer(t *testing.T) {
	ctx := context.Background()
	cps := []string{"10.0.0.10", "10.0.0.11"}
	h := newHarness(t, "v1.37.2")
	swapped := append([]*unstructured.Unstructured{}, h.objs[:len(h.objs)-1]...)
	swapped = append(swapped, obj("v1", "ConfigMap", "kube-system", "only-the-second-renders-it", nil))
	h.others = map[string][]*unstructured.Unstructured{"10.0.0.11": swapped}
	if why := h.s.Check(ctx, "v1.37.1", "v1.37.2", cps, nil); why != agentupgrade.ReasonManifestsDiffer {
		t.Errorf("the check: %q, want %q", why, agentupgrade.ReasonManifestsDiffer)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsDiffer {
		t.Errorf("the sync: %q, want %q", why, agentupgrade.ReasonManifestsDiffer)
	}
	if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
		t.Errorf("applied %v, deleted %v", h.rm.applied, h.rm.deleted)
	}
}
