package apply

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/minosfleet/minosd/internal/agentimage"
)

// The agent update: in the manage mode, and only there, the agent changes
// the image of its own container, in its own Deployment, to an image the
// hub offers (the hub's manage image, which the owner asked for through the
// API). It is the one write of the agent to a Kubernetes object other than
// its Secrets, its Lease and its Events, and it is in this package so that
// only the manage build holds it: the observe binary links nothing of this
// package (cmd/minosd-agent, TestTheObserveBinaryLinksNoWriteCall).
//
// The right is the owner's: the manage mode's Role, which only the owner's
// "minosctl manage on" writes, lets the agent's account get and patch the
// Deployment minosd-agent in minosd-system, by its name, and nothing else of
// it. An agent switched to the manage mode by an older minosctl has no such
// rule: the patch is refused (noRight).
//
// What is changed: the image of the one container named agent, by a JSON
// patch that first tests the current image, the container's name and
// attach's mark, so that a Deployment the owner changed after it was read is
// not overwritten. Nothing else of the Deployment, and no other object.
//
// What is refused, before anything is written: the observe mode; an image
// that is not pinned by digest; an image of another repository (registry and
// name) than the image the agent runs; the same digest; a Deployment that is
// not attach's (its mark, its one container). An Event naming the old and
// the new image is written first: no record, no change.
//
// The Deployment is Recreate: once the patch is taken, this pod is stopped
// and a pod of the new image starts. When the new image does not start, the
// cluster has no agent; minosd cannot roll back without one, and the owner
// does it with minosctl or kubectl (docs/agent.md).

// The refusals of an agent update: words of the hub's closed list.
const (
	UpdateObserveMode       = "observeMode"
	UpdateImageNotPinned    = "imageNotPinned"
	UpdateOtherRepository   = "otherRepository"
	UpdateSameImage         = "sameImage"
	UpdateNotAttach         = "notAttach"
	UpdateUnreadable        = "unreadable"
	UpdateDeploymentChanged = "deploymentChanged"
	UpdateNoRight           = "noRight"
	UpdateEventNotWritten   = "eventNotWritten"
	UpdateUnexpected        = "unexpected"
)

// UpdateRefusals are the words above, the closed list the hub holds a
// report to.
var UpdateRefusals = []string{
	UpdateObserveMode, UpdateImageNotPinned, UpdateOtherRepository, UpdateSameImage, UpdateNotAttach,
	UpdateUnreadable, UpdateDeploymentChanged, UpdateNoRight, UpdateEventNotWritten, UpdateUnexpected,
}

// The container and the mark of the agent's Deployment, as attach writes
// them (a test holds them to the template).
const (
	agentContainer = "agent"
	markLabel      = "app.kubernetes.io/managed-by"
	markValue      = "minosctl"
	// markPointer is markLabel as a JSON pointer: "/" is written "~1".
	markPointer = "/metadata/labels/app.kubernetes.io~1managed-by"
	imagePath   = "/spec/template/spec/containers/0/image"
	namePath    = "/spec/template/spec/containers/0/name"
	// updateManager names the agent as the writer of the patch.
	updateManager = "minosd-agent"
)

// DeploymentPatcher is the part of the Kubernetes API the agent update
// uses: read the agent's own Deployment by its name, and patch it. The
// typed client of client-go for the Deployments of one namespace fits it.
type DeploymentPatcher interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*appsv1.Deployment, error)
	Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, subresources ...string) (*appsv1.Deployment, error)
}

// SelfUpdate changes the image of the agent's own Deployment.
type SelfUpdate struct {
	// Manage says that the agent runs in the manage mode. SelfUpdate
	// refuses everything without it.
	Manage bool
	// Deployments is the client of the agent's namespace.
	Deployments DeploymentPatcher
	// Events writes the record of an update; the engine's Events client.
	Events EventCreator
	Now    func() time.Time
}

// InClusterSelfUpdate returns the agent update for the pod this process
// runs in, with its service account.
func InClusterSelfUpdate(manage bool) (*SelfUpdate, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("apply: this process does not run in a pod with a service account")
	}
	cfg.Timeout = 30 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("apply: no Kubernetes client can be made from the pod's service account")
	}
	return &SelfUpdate{Manage: manage, Deployments: cs.AppsV1().Deployments(namespace), Events: cs.CoreV1().Events(namespace), Now: time.Now}, nil
}

// errNotAttach is a Deployment that is not the one attach writes.
var errNotAttach = errors.New("apply: the agent's Deployment is not the one attach writes")

// own reads the agent's Deployment and returns the image of its container:
// it must carry attach's mark, not be going, and hold the one container
// attach writes, with an image of the pinned form.
func (u *SelfUpdate) own(ctx context.Context) (image string, refused string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, err := u.Deployments.Get(ctx, deployment, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return "", UpdateNotAttach
	case apierrors.IsForbidden(err):
		return "", UpdateNoRight
	case err != nil:
		return "", UpdateUnreadable
	case d == nil || d.Name != deployment || d.Namespace != namespace || d.Labels[markLabel] != markValue || d.DeletionTimestamp != nil:
		return "", UpdateNotAttach
	}
	cs := d.Spec.Template.Spec.Containers
	if len(cs) != 1 || cs[0].Name != agentContainer || agentimage.Valid(cs[0].Image) != nil {
		return "", UpdateNotAttach
	}
	return cs[0].Image, ""
}

// Image reads the image the agent runs, from its own Deployment, for its
// Hello. It reads nothing in the observe mode.
func (u *SelfUpdate) Image(ctx context.Context) (string, error) {
	if !u.Manage {
		return "", errors.New("apply: the agent's image is read only in the manage mode")
	}
	image, refused := u.own(ctx)
	if refused != "" {
		return "", errors.New("apply: the agent's own Deployment could not be read: " + refused)
	}
	return image, nil
}

// Check says why an update to image would be refused when the agent runs
// current, or "" when it would not. It reads nothing.
func (u *SelfUpdate) Check(current, image string) string {
	switch {
	case !u.Manage:
		return UpdateObserveMode
	case agentimage.Valid(image) != nil:
		return UpdateImageNotPinned
	case agentimage.Valid(current) != nil:
		return UpdateNotAttach
	case agentimage.Repository(image) != agentimage.Repository(current):
		return UpdateOtherRepository
	case agentimage.Digest(image) == agentimage.Digest(current):
		return UpdateSameImage
	}
	return ""
}

// patchOf is the JSON patch that changes the image from current to image:
// it tests attach's mark, the container's name and the current image, then
// replaces the image, and does nothing else.
func patchOf(current, image string) ([]byte, error) {
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value string `json:"value"`
	}
	return json.Marshal([]op{
		{"test", markPointer, markValue},
		{"test", namePath, agentContainer},
		{"test", imagePath, current},
		{"replace", imagePath, image},
	})
}

// UpdateMessage is the text of the update's Event: the two images, which
// are public, and nothing else.
func UpdateMessage(from, to string) string {
	return "minosd-agent update: the agent changes its own image from " + from + " to " + to + ", as the hub asked"
}

// Update changes the image of the agent's own container to image, or
// refuses with a word of UpdateRefusals; "" says that the patch was taken
// and the Deployment rolls to the new image. Nothing is written on a
// refusal, except the Event when the patch itself is refused after it.
func (u *SelfUpdate) Update(ctx context.Context, image string) (refused string) {
	if !u.Manage {
		return UpdateObserveMode
	}
	if agentimage.Valid(image) != nil {
		return UpdateImageNotPinned
	}
	current, refused := u.own(ctx)
	if refused != "" {
		return refused
	}
	if refused := u.Check(current, image); refused != "" {
		return refused
	}
	patch, err := patchOf(current, image)
	if err != nil {
		return UpdateUnexpected
	}
	if !u.record(ctx, current, image) {
		return UpdateEventNotWritten
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = u.Deployments.Patch(pctx, deployment, types.JSONPatchType, patch, metav1.PatchOptions{FieldManager: updateManager})
	return patchRefusal(err)
}

// patchRefusal classes the answer to the patch: a failed test of the patch
// (the Deployment changed since it was read), a refusal of the right, or
// anything else. The API server's message is never kept: it can quote the
// object.
func patchRefusal(err error) string {
	switch {
	case err == nil:
		return ""
	case apierrors.IsForbidden(err):
		return UpdateNoRight
	case apierrors.IsNotFound(err):
		return UpdateNotAttach
	case apierrors.IsConflict(err), apierrors.IsInvalid(err), statusCode(err) == unprocessable:
		// A JSON patch whose test fails is refused 422 by the API server.
		return UpdateDeploymentChanged
	}
	return UpdateUnexpected
}

// unprocessable is HTTP 422, written here so that the agent's apply package
// does not import net/http (the agent's binary check allows HTTP only to the
// link).
const unprocessable = 422

func statusCode(err error) int32 {
	var s apierrors.APIStatus
	if errors.As(err, &s) {
		return s.Status().Code
	}
	return 0
}

// record writes the Event of an update, about the agent's Deployment.
func (u *SelfUpdate) record(ctx context.Context, from, to string) bool {
	now := time.Now
	if u.Now != nil {
		now = u.Now
	}
	t := metav1.NewTime(now())
	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{GenerateName: deployment + "-update-", Namespace: namespace},
		InvolvedObject: corev1.ObjectReference{
			APIVersion: "apps/v1", Kind: "Deployment", Namespace: namespace, Name: deployment,
		},
		Reason:         "AgentUpdate",
		Message:        UpdateMessage(from, to),
		Type:           corev1.EventTypeNormal,
		Source:         corev1.EventSource{Component: deployment},
		FirstTimestamp: t,
		LastTimestamp:  t,
		Count:          1,
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := u.Events.Create(ctx, ev, metav1.CreateOptions{})
	return err == nil
}
