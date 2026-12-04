package nodes

import (
	"context"
	"errors"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// reviewing is a fake API server that answers each SelfSubjectAccessReview
// by the right it asks about: granted holds the rights the account has, as
// "resource verb"; fail, when set, answers every review with it.
func reviewing(granted map[string]bool, fail error) (*fake.Clientset, *[]string) {
	cs := fake.NewClientset()
	var asked []string
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if fail != nil {
			return true, nil, fail
		}
		r := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		ra := r.Spec.ResourceAttributes
		res := ra.Resource
		if ra.Subresource != "" {
			res += "/" + ra.Subresource
		}
		key := res + " " + ra.Verb
		if ra.Namespace != "" {
			key += " in " + ra.Namespace
		}
		asked = append(asked, key)
		out := r.DeepCopy()
		out.Status.Allowed = granted[key]
		return true, out, nil
	})
	return cs, &asked
}

func everyRight() map[string]bool {
	return map[string]bool{"nodes list": true, "nodes patch": true, "pods list": true, "pods/eviction create": true}
}

// The agent says it runs upgrade requests only when the API server says,
// now, that its account has every right of the manage mode's ClusterRole,
// cluster-wide: one denied, or an answer that did not come, and it does
// not.
func TestAllowedOnlyWithEveryRight(t *testing.T) {
	cs, asked := reviewing(everyRight(), nil)
	if err := Allowed(context.Background(), cs); err != nil {
		t.Fatalf("every right: %v", err)
	}
	if got := strings.Join(*asked, ", "); got != "nodes list, nodes patch, pods list, pods/eviction create" {
		t.Errorf("asked: %s", got)
	}
	for right := range everyRight() {
		granted := everyRight()
		delete(granted, right)
		cs, _ := reviewing(granted, nil)
		if err := Allowed(context.Background(), cs); !errors.Is(err, ErrNoRight) {
			t.Errorf("without %q: %v", right, err)
		}
	}
	// The API server refusing the question is a settled no.
	cs, _ = reviewing(everyRight(), apierrors.NewForbidden(schema.GroupResource{Group: "authorization.k8s.io", Resource: "selfsubjectaccessreviews"}, "", errors.New(marker)))
	if err := Allowed(context.Background(), cs); !errors.Is(err, ErrNoRight) || strings.Contains(err.Error(), marker) {
		t.Errorf("a refused review: %v", err)
	}
	// An answer that did not come decides nothing: it is unread.
	cs, _ = reviewing(everyRight(), apierrors.NewServiceUnavailable(marker))
	err := Allowed(context.Background(), cs)
	if !errors.Is(err, ErrRightUnread) || strings.Contains(err.Error(), marker) {
		t.Errorf("no answer: %v", err)
	}
	// A review the API server answers "denied" while "allowed" too is no.
	cs = fake.NewClientset()
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		out := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview).DeepCopy()
		out.Status.Allowed, out.Status.Denied = true, true
		return true, out, nil
	})
	if err := Allowed(context.Background(), cs); !errors.Is(err, ErrNoRight) {
		t.Errorf("allowed and denied: %v", err)
	}
	if err := Allowed(context.Background(), nil); !errors.Is(err, ErrRightUnread) {
		t.Errorf("no client: %v", err)
	}
}

// The agent's own machine is the node its pod runs on, read from the pod
// found by its namespace, name and UID: another pod of the same name (one
// that replaced it) is not it.
func TestOwnAddressIsThePodsNode(t *testing.T) {
	own := Pod{Namespace: agentNS, Name: agentPod, UID: "uid-own"}
	mk := func(uid, hostIP string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: agentNS, Name: agentPod, UID: types.UID(uid)}, Status: corev1.PodStatus{HostIP: hostIP}}
	}
	cs := fake.NewClientset(mk("uid-own", "10.5.0.3"))
	if got, err := OwnAddress(context.Background(), cs, own); err != nil || got != "10.5.0.3" {
		t.Errorf("own address: %q, %v", got, err)
	}
	cs = fake.NewClientset(mk("uid-other", "10.5.0.3"))
	if _, err := OwnAddress(context.Background(), cs, own); !errors.Is(err, ErrOwnPodNotFound) {
		t.Errorf("another pod of the name: %v", err)
	}
	for _, bad := range []string{"", "node-1", "fe80::1%eth0"} {
		cs = fake.NewClientset(mk("uid-own", bad))
		if _, err := OwnAddress(context.Background(), cs, own); !errors.Is(err, ErrOwnAddress) {
			t.Errorf("host IP %q: %v", bad, err)
		}
	}
	cs = fake.NewClientset()
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, agentPod, errors.New(marker))
	})
	if _, err := OwnAddress(context.Background(), cs, own); !errors.Is(err, ErrNoRight) || strings.Contains(err.Error(), marker) {
		t.Errorf("forbidden: %v", err)
	}
	if _, err := OwnAddress(context.Background(), cs, Pod{}); !errors.Is(err, ErrOwnAddress) {
		t.Errorf("no pod named: %v", err)
	}
}

// A node is alone when no other node is Ready and schedulable: a cordoned
// or NotReady node does not take its pods.
func TestAloneOnlyWithoutAnotherReadySchedulableNode(t *testing.T) {
	notReady := node("worker-2", "10.0.1.12", false)
	notReady.Status.Conditions[0].Status = corev1.ConditionFalse
	n := func(objs ...runtime.Object) *Nodes {
		t.Helper()
		out, err := New(Config{Client: fake.NewClientset(objs...), Own: Pod{Namespace: agentNS, Name: agentPod, UID: "uid"}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	cases := []struct {
		name string
		objs []runtime.Object
		want bool
	}{
		{"one node", []runtime.Object{node("worker-1", machine.Address, false)}, true},
		{"a tainted control plane is still Ready and schedulable by the field", []runtime.Object{node("worker-1", machine.Address, false), node("cp-1", "10.0.0.10", false)}, false},
		{"the other is cordoned", []runtime.Object{node("worker-1", machine.Address, false), node("worker-2", "10.0.1.12", true)}, true},
		{"the other is NotReady", []runtime.Object{node("worker-1", machine.Address, false), notReady}, true},
		{"another one takes pods", []runtime.Object{node("worker-1", machine.Address, false), node("worker-2", "10.0.1.12", true), node("worker-3", "10.0.1.13", false)}, false},
	}
	for _, c := range cases {
		got, err := n(c.objs...).Alone(context.Background(), machine)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	if _, err := n().Alone(context.Background(), machine); !errors.Is(err, ErrNoNode) {
		t.Errorf("no node: %v", err)
	}
}
