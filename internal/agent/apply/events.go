package apply

import (
	"context"
	"errors"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Step is one step of one machine, as the engine reports it: the machine's
// address, whether it is a control plane, its state and the reason, all
// from closed lists. The Event of a step names the machine, the state and
// the reason only.
type Step struct {
	Machine      string
	ControlPlane bool
	State        State
	Reason       Reason
}

// Events records a step of the engine for the cluster's owner.
type Events interface {
	Record(ctx context.Context, s Step) error
}

// Planner is Events that is also told, once a rollout is planned and
// before any machine is changed, every machine the rollout will take, in
// the order it takes them, each Pending. It writes nothing anywhere: the
// relay of an apply request hands the list to the hub, so that the owner
// sees the whole rollout from its start.
type Planner interface {
	Planned(machines []Step)
}

// EventCreator is the part of the Kubernetes API the engine uses: create
// an Event in its own namespace. The typed client of client-go for the
// Events of one namespace fits it.
type EventCreator interface {
	Create(ctx context.Context, event *corev1.Event, opts metav1.CreateOptions) (*corev1.Event, error)
}

// The agent's namespace and Deployment, as the attach manifest names them.
const (
	namespace  = "minosd-system"
	deployment = "minosd-agent"
)

// KubeEvents records each step as a Kubernetes Event in the agent's
// namespace, about the agent's Deployment. Its reason is the state, its
// message names the machine, the state and the reason, nothing else.
// Kubernetes removes Events after their time to live (an hour by default),
// and with the namespace at detach.
type KubeEvents struct {
	Client EventCreator
	Now    func() time.Time
}

// InClusterEvents returns the recorder for the pod this process runs in.
func InClusterEvents() (*KubeEvents, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("apply: this process does not run in a pod with a service account")
	}
	cfg.Timeout = 30 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("apply: no Kubernetes client can be made from the pod's service account")
	}
	return &KubeEvents{Client: cs.CoreV1().Events(namespace), Now: time.Now}, nil
}

// EventMessage is the text of a step's Event.
func EventMessage(s Step) string {
	msg := "minosd-agent apply: machine " + s.Machine + ": " + string(s.State)
	if s.Reason != "" {
		msg += " (" + string(s.Reason) + ")"
	}
	return msg
}

func (k *KubeEvents) Record(ctx context.Context, s Step) error {
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	t := metav1.NewTime(now())
	typ := corev1.EventTypeNormal
	if s.State.Bad() {
		typ = corev1.EventTypeWarning
	}
	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{GenerateName: deployment + "-apply-", Namespace: namespace},
		InvolvedObject: corev1.ObjectReference{
			APIVersion: "apps/v1", Kind: "Deployment", Namespace: namespace, Name: deployment,
		},
		Reason:         "Apply" + s.State.Title(),
		Message:        EventMessage(s),
		Type:           typ,
		Source:         corev1.EventSource{Component: deployment},
		FirstTimestamp: t,
		LastTimestamp:  t,
		Count:          1,
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := k.Client.Create(ctx, ev, metav1.CreateOptions{}); err != nil {
		// The API server's message can quote the object; only its class.
		return errors.New("apply: the Event was not written")
	}
	return nil
}
