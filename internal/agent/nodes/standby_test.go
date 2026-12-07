package nodes

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// agentPodOf is a pod of the agent: its name, UID, template, node, phase
// and Ready condition.
func agentPodOf(name, uid, hash, node string, phase corev1.PodPhase, ready bool) *corev1.Pod {
	cond := corev1.ConditionFalse
	if ready {
		cond = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: agentNS, Name: name, UID: types.UID(uid),
			Labels: map[string]string{"app.kubernetes.io/name": "minosd-agent", templateHash: hash}},
		Spec:   corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Phase: phase, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: cond}}},
	}
}

// A standby is another pod of the agent's template, Running and Ready, not
// being deleted, on another node; any one of those missing is no standby.
func TestAStandbyIsAReadyPodOfTheSameTemplateOnAnotherNode(t *testing.T) {
	own := Pod{Namespace: agentNS, Name: "a", UID: "uid-a"}
	mine := agentPodOf("a", "uid-a", "h1", "n1", corev1.PodRunning, true)
	deleting := agentPodOf("b", "uid-b", "h1", "n2", corev1.PodRunning, true)
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	notAgent := agentPodOf("b", "uid-b", "h1", "n2", corev1.PodRunning, true)
	notAgent.Labels["app.kubernetes.io/name"] = "other"
	for name, tc := range map[string]struct {
		other *corev1.Pod
		want  bool
	}{
		"ready on another node":   {agentPodOf("b", "uid-b", "h1", "n2", corev1.PodRunning, true), true},
		"none":                    {nil, false},
		"same node":               {agentPodOf("b", "uid-b", "h1", "n1", corev1.PodRunning, true), false},
		"another template":        {agentPodOf("b", "uid-b", "h2", "n2", corev1.PodRunning, true), false},
		"not ready":               {agentPodOf("b", "uid-b", "h1", "n2", corev1.PodRunning, false), false},
		"pending":                 {agentPodOf("b", "uid-b", "h1", "n2", corev1.PodPending, true), false},
		"not placed":              {agentPodOf("b", "uid-b", "h1", "", corev1.PodRunning, true), false},
		"being deleted":           {deleting, false},
		"not a pod of the agent":  {notAgent, false},
		"own pod under a new UID": {agentPodOf("a2", "uid-a", "h1", "n2", corev1.PodRunning, true), false},
	} {
		t.Run(name, func(t *testing.T) {
			objs := []runtime.Object{mine}
			if tc.other != nil {
				objs = append(objs, tc.other)
			}
			got, err := (&Standby{Client: fake.NewClientset(objs...), Own: own}).Ready(context.Background())
			if err != nil || got != tc.want {
				t.Errorf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// Its own pod not found under its name and UID, or with no template or no
// node, names no standby; a refused list says so; a config without its own
// pod refuses.
func TestNoStandbyWithoutItsOwnPod(t *testing.T) {
	own := Pod{Namespace: agentNS, Name: "a", UID: "uid-a"}
	other := agentPodOf("b", "uid-b", "h1", "n2", corev1.PodRunning, true)
	noHash := agentPodOf("a", "uid-a", "", "n1", corev1.PodRunning, true)
	for name, objs := range map[string][]runtime.Object{
		"own pod gone":     {other},
		"own pod replaced": {agentPodOf("a", "uid-x", "h1", "n1", corev1.PodRunning, true), other},
		"no template":      {noHash, other},
		"no node":          {agentPodOf("a", "uid-a", "h1", "", corev1.PodRunning, true), other},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := (&Standby{Client: fake.NewClientset(objs...), Own: own}).Ready(context.Background())
			if got || !errors.Is(err, ErrOwnPodNotFound) {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
	cs := fake.NewClientset()
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("no"))
	})
	if got, err := (&Standby{Client: cs, Own: own}).Ready(context.Background()); got || !errors.Is(err, ErrForbidden) {
		t.Errorf("refused: %v, %v", got, err)
	}
	if got, err := (&Standby{Client: cs}).Ready(context.Background()); got || !errors.Is(err, ErrOwnPodUnknown) {
		t.Errorf("no own pod: %v, %v", got, err)
	}
}
