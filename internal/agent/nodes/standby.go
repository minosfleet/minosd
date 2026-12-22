package nodes

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// agentPods selects the agent's pods in its namespace: the label of the
// Deployment's template (internal/attach/templates/deployment.tmpl).
const agentPods = "app.kubernetes.io/name=minosd-agent"

// templateHash is the label the Deployment's controller puts on the pods
// of one template: two pods with the same value run the same image and
// arguments, so a standby of it runs upgrade requests as this pod does.
const templateHash = "pod-template-hash"

// Standby is upgrade.Standby on the Kubernetes API: one list of the
// agent's pods in its namespace, on the right of the manage mode's
// ClusterRole to list pods (the drain's), asked before a step on the
// machine the agent's pod runs on.
type Standby struct {
	Client kubernetes.Interface
	// Own is the agent's own pod.
	Own Pod
}

var _ upgrade.Standby = (*Standby)(nil)

// Ready says whether a pod of the agent other than its own could take a
// run over now: of its own pod's template, not being deleted, Running with
// the condition Ready true, on another node than its own. While a pod of
// another template is there that has not finished, it is
// upgrade.ErrStandbyRolling: the Lease goes to whichever pod asks first,
// and while the Deployment rolls ("manage on", an update of the agent)
// that may be a pod of the template before, which may only observe. Its own
// pod not found under its name and UID, or without a template or a node,
// is ErrOwnPodNotFound: no other pod can be told a standby of it.
func (s *Standby) Ready(ctx context.Context) (bool, error) {
	if s.Client == nil || s.Own.Namespace == "" || s.Own.Name == "" || s.Own.UID == "" {
		return false, ErrOwnPodUnknown
	}
	list, err := s.Client.CoreV1().Pods(s.Own.Namespace).List(ctx, metav1.ListOptions{LabelSelector: agentPods})
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return false, ErrForbidden
		}
		return false, readError(ctx, err)
	}
	var own *corev1.Pod
	for i := range list.Items {
		p := &list.Items[i]
		if p.Namespace == s.Own.Namespace && p.Name == s.Own.Name && string(p.UID) == s.Own.UID {
			own = p
			break
		}
	}
	if own == nil || own.Labels[templateHash] == "" || own.Spec.NodeName == "" {
		return false, ErrOwnPodNotFound
	}
	ready := false
	for i := range list.Items {
		p := &list.Items[i]
		if p.Namespace != own.Namespace || p.UID == own.UID {
			continue
		}
		if p.Labels[templateHash] != own.Labels[templateHash] {
			if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
				return false, upgrade.ErrStandbyRolling
			}
			continue
		}
		if p.DeletionTimestamp != nil || p.Spec.NodeName == "" || p.Spec.NodeName == own.Spec.NodeName ||
			p.Status.Phase != corev1.PodRunning || !podReady(p) {
			continue
		}
		ready = true
	}
	return ready, nil
}

// podReady says whether the pod has the condition Ready true.
func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
