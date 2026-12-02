package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	updFrom  = "registry.example/minosd/minosd-agent-manage:v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	updTo    = "registry.example/minosd/minosd-agent-manage:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	updOther = "registry.example/someone/else:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// agentDeployment is the agent's Deployment as attach writes it, in the
// parts the update reads.
func agentDeployment(image string) *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deployment, Namespace: namespace, Labels: map[string]string{
			"app.kubernetes.io/name": "minosd-agent", "app.kubernetes.io/part-of": "minosd", markLabel: markValue}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				ServiceAccountName: "minosd-agent",
				Containers: []corev1.Container{{Name: agentContainer, Image: image,
					Args: []string{"--hub-url=https://hub.example:8443", "--cluster-id=cl-1", "--mode=manage"}}},
			}},
		},
	}
}

// deployments is the Deployments of the agent's namespace in client-go's
// fake, whose tracker applies a JSON patch as the API server does, tests
// included. A failed patch is answered as the API server answers it: 422
// (k8s.io/apiserver, pkg/endpoints/handlers/patch.go, the JSON patch
// case), which the fake does not.
type deployments struct {
	cs *kubefake.Clientset
}

func (d deployments) Get(ctx context.Context, name string, opts metav1.GetOptions) (*appsv1.Deployment, error) {
	return d.cs.AppsV1().Deployments(namespace).Get(ctx, name, opts)
}

func (d deployments) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*appsv1.Deployment, error) {
	out, err := d.cs.AppsV1().Deployments(namespace).Patch(ctx, name, pt, data, opts, sub...)
	var status apierrors.APIStatus
	if err != nil && !errors.As(err, &status) {
		return nil, apierrors.NewGenericServerResponse(http.StatusUnprocessableEntity, "", schema.GroupResource{}, "", err.Error(), 0, false)
	}
	return out, err
}

type updFixture struct {
	cs     *kubefake.Clientset
	u      *SelfUpdate
	events []*corev1.Event
	evErr  error
}

func (f *updFixture) Create(_ context.Context, ev *corev1.Event, _ metav1.CreateOptions) (*corev1.Event, error) {
	if f.evErr != nil {
		return nil, f.evErr
	}
	f.events = append(f.events, ev)
	return ev, nil
}

func newUpdFixture(t *testing.T, d *appsv1.Deployment) *updFixture {
	t.Helper()
	var objs []runtime.Object
	if d != nil {
		objs = append(objs, d)
	}
	f := &updFixture{cs: kubefake.NewClientset(objs...)}
	f.u = &SelfUpdate{Manage: true, Deployments: deployments{f.cs}, Events: f, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	return f
}

func (f *updFixture) current(t *testing.T) *appsv1.Deployment {
	t.Helper()
	d, err := f.cs.AppsV1().Deployments(namespace).Get(context.Background(), deployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *updFixture) patches() int {
	n := 0
	for _, a := range f.cs.Actions() {
		if a.GetVerb() == "patch" {
			n++
		}
	}
	return n
}

// The update changes the image of the agent's container, and nothing else
// of the Deployment; it writes one Event naming both images first.
func TestTheUpdateChangesOnlyTheImage(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	before := f.current(t)
	if refused := f.u.Update(context.Background(), updTo); refused != "" {
		t.Fatalf("refused %q", refused)
	}
	after := f.current(t)
	if got := after.Spec.Template.Spec.Containers[0].Image; got != updTo {
		t.Fatalf("the image after the update: %s", got)
	}
	// Everything else is as it was, but the record of who wrote which field,
	// which the API server keeps itself.
	after.Spec.Template.Spec.Containers[0].Image = updFrom
	after.ManagedFields = before.ManagedFields
	if !reflect.DeepEqual(before, after) {
		t.Errorf("the update changed more than the image:\nbefore %+v\nafter  %+v", before, after)
	}
	if len(f.events) != 1 || f.events[0].Message != UpdateMessage(updFrom, updTo) || f.events[0].InvolvedObject.Name != deployment {
		t.Errorf("the Event: %+v", f.events)
	}
	// The patch is the one the code says: three tests, then the image.
	var sent []map[string]string
	for _, a := range f.cs.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok {
			if p.GetPatchType() != types.JSONPatchType {
				t.Errorf("a patch of type %s", p.GetPatchType())
			}
			if err := json.Unmarshal(p.GetPatch(), &sent); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := []map[string]string{
		{"op": "test", "path": markPointer, "value": markValue},
		{"op": "test", "path": namePath, "value": agentContainer},
		{"op": "test", "path": imagePath, "value": updFrom},
		{"op": "replace", "path": imagePath, "value": updTo},
	}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("the patch sent: %v", sent)
	}
}

// Every refusal changes nothing: no patch is sent and the Deployment is as
// it was.
func TestTheUpdateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		dep    *appsv1.Deployment
		manage bool
		image  string
		want   string
	}{
		{"the observe mode", agentDeployment(updFrom), false, updTo, UpdateObserveMode},
		{"an image not pinned by digest", agentDeployment(updFrom), true, "registry.example/minosd/minosd-agent-manage:v2", UpdateImageNotPinned},
		{"another repository", agentDeployment(updFrom), true, updOther, UpdateOtherRepository},
		{"the same digest", agentDeployment(updFrom), true, strings.Replace(updFrom, ":v1@", ":v1.0@", 1), UpdateSameImage},
		{"no Deployment", nil, true, updTo, UpdateNotAttach},
		{"a Deployment without attach's mark", func() *appsv1.Deployment {
			d := agentDeployment(updFrom)
			delete(d.Labels, markLabel)
			return d
		}(), true, updTo, UpdateNotAttach},
		{"a second container", func() *appsv1.Deployment {
			d := agentDeployment(updFrom)
			d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers, corev1.Container{Name: "side", Image: updFrom})
			return d
		}(), true, updTo, UpdateNotAttach},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFixture(t, tc.dep)
			f.u.Manage = tc.manage
			if got := f.u.Update(context.Background(), tc.image); got != tc.want {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
			if f.patches() != 0 || len(f.events) != 0 {
				t.Errorf("a refusal sent %d patches and %d Events", f.patches(), len(f.events))
			}
			if tc.dep != nil {
				if got := f.current(t).Spec.Template.Spec.Containers[0].Image; got != updFrom {
					t.Errorf("the image after a refusal: %s", got)
				}
			}
		})
	}
}

// A Deployment changed between the read and the patch is not overwritten:
// the patch's test of the current image fails, and the refusal says so.
func TestTheUpdateDoesNotOverwriteAChangedDeployment(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	owners := strings.Replace(updFrom, "1111", "3333", 1)
	// The owner changes the image after the agent read it, before its
	// patch arrives.
	f.cs.PrependReactor("patch", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		// The tracker directly: the fake holds its lock while a reactor runs.
		gvr := appsv1.SchemeGroupVersion.WithResource("deployments")
		o, err := f.cs.Tracker().Get(gvr, namespace, deployment)
		if err != nil {
			t.Fatal(err)
		}
		d := o.(*appsv1.Deployment).DeepCopy()
		if d.Spec.Template.Spec.Containers[0].Image == updFrom {
			d.Spec.Template.Spec.Containers[0].Image = owners
			if err := f.cs.Tracker().Update(gvr, d, namespace); err != nil {
				t.Fatal(err)
			}
		}
		return false, nil, nil
	})
	if got := f.u.Update(context.Background(), updTo); got != UpdateDeploymentChanged {
		t.Errorf("refused %q, want %q", got, UpdateDeploymentChanged)
	}
	if got := f.current(t).Spec.Template.Spec.Containers[0].Image; got != owners {
		t.Errorf("the owner's image was overwritten: %s", got)
	}
}

// Without the manage mode's rule the API server refuses the patch: the
// refusal says the right is missing, and nothing changed.
func TestTheUpdateWithoutTheRight(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.cs.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, deployment, errors.New("no rule"))
	})
	if got := f.u.Update(context.Background(), updTo); got != UpdateNoRight {
		t.Errorf("refused %q, want %q", got, UpdateNoRight)
	}
	if got := f.current(t).Spec.Template.Spec.Containers[0].Image; got != updFrom {
		t.Errorf("the image: %s", got)
	}
}

// No record, no change: an Event that cannot be written refuses the update
// before the patch.
func TestTheUpdateWithoutItsEvent(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.evErr = errors.New("forbidden")
	if got := f.u.Update(context.Background(), updTo); got != UpdateEventNotWritten {
		t.Errorf("refused %q, want %q", got, UpdateEventNotWritten)
	}
	if f.patches() != 0 {
		t.Error("a patch was sent without its Event")
	}
}

// The answers to the patch, as the API server gives them.
func TestThePatchRefusals(t *testing.T) {
	gr := schema.GroupResource{Group: "apps", Resource: "deployments"}
	for err, want := range map[error]string{
		nil: "",
		apierrors.NewForbidden(gr, deployment, errors.New("x")): UpdateNoRight,
		apierrors.NewNotFound(gr, deployment):                   UpdateNotAttach,
		apierrors.NewConflict(gr, deployment, errors.New("x")):  UpdateDeploymentChanged,
		// What the API server answers a JSON patch whose test fails.
		apierrors.NewGenericServerResponse(http.StatusUnprocessableEntity, "", schema.GroupResource{}, "", "testing value failed", 0, false): UpdateDeploymentChanged,
		apierrors.NewInternalError(errors.New("x")): UpdateUnexpected,
		errors.New("a connection reset"):            UpdateUnexpected,
	} {
		if got := patchRefusal(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

// The image is read only in the manage mode.
func TestTheImageIsReadOnlyInTheManageMode(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	if got, err := f.u.Image(context.Background()); err != nil || got != updFrom {
		t.Errorf("the image: %q, %v", got, err)
	}
	f.u.Manage = false
	before := len(f.cs.Actions())
	if got, err := f.u.Image(context.Background()); err == nil || got != "" {
		t.Errorf("an observe agent read its image: %q", got)
	}
	if len(f.cs.Actions()) != before {
		t.Error("an observe agent asked the API server")
	}
}

// The names the update tests and patches are the ones attach writes.
func TestTheUpdateNamesAreAttachs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "attach", "templates", "deployment.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"name: " + deployment, "namespace: " + namespace, markLabel + ": " + markValue, "- name: " + agentContainer, "type: Recreate"} {
		if !bytes.Contains(b, []byte(s)) {
			t.Errorf("deployment.tmpl does not hold %q", s)
		}
	}
	if markPointer != "/metadata/labels/"+strings.ReplaceAll(markLabel, "/", "~1") {
		t.Errorf("the mark's pointer %s is not the mark %s", markPointer, markLabel)
	}
}
