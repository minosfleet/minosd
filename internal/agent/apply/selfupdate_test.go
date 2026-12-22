package apply

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/attach"
)

const (
	updFrom  = "registry.example/minosd/minosd-agent-manage:v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	updTo    = "registry.example/minosd/minosd-agent-manage:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	updOther = "registry.example/someone/else:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// agentDeployment is the agent's Deployment as attach writes it, in the
// parts the update reads.
func agentDeployment(image string) *appsv1.Deployment {
	two := int32(2)
	zero, one := intstr.FromInt32(0), intstr.FromInt32(1)
	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: deployment, Namespace: namespace, Labels: map[string]string{
			"app.kubernetes.io/name": "minosd-agent", "app.kubernetes.io/part-of": "minosd", markLabel: markValue}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &two,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "minosd-agent"}},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{MaxUnavailable: &zero, MaxSurge: &one}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "minosd-agent"}},
				Spec: corev1.PodSpec{
					ServiceAccountName: "minosd-agent",
					Containers: []corev1.Container{{Name: agentContainer, Image: image,
						Args: []string{"--hub-url=https://hub.example:8443", "--cluster-id=cl-1", "--mode=manage"}}},
				}},
		},
	}
}

// applyConfig is d as a server-side apply of all of it, as kubectl apply
// --server-side sends a manifest.
func applyConfig(t *testing.T, d *appsv1.Deployment) *appsv1ac.DeploymentApplyConfiguration {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	ac := &appsv1ac.DeploymentApplyConfiguration{}
	if err := json.Unmarshal(b, ac); err != nil {
		t.Fatal(err)
	}
	return ac
}

// deployments is the Deployments of the agent's namespace in client-go's
// fake, whose tracker keeps managed fields and applies server-side as the
// API server does, conflicts included. What the fake does not, this does
// as the API server does (k8s.io/apiserver, the generic registry's
// update): a resource version in the apply is a precondition (409 when the
// object has another), and a dry run writes nothing. Options let a test
// change what the server answers.
type deployments struct {
	cs *kubefake.Clientset
	mu sync.Mutex
	// log names each call in order, with the Events of the fixture.
	log *[]string
	// dryExtra changes the result of a dry run (a mutating webhook would).
	dryExtra func(*appsv1.Deployment)
	// lose answers the real apply with a timeout; with lostBeforeWrite
	// the apply is not made.
	lose, lostBeforeWrite bool
	// getErrAfterApply fails every read after an apply was sent.
	getErrAfterApply bool
	applied          bool
}

func (d *deployments) note(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	*d.log = append(*d.log, s)
}

func (d *deployments) Get(ctx context.Context, name string, opts metav1.GetOptions) (*appsv1.Deployment, error) {
	d.note("get")
	if d.getErrAfterApply && d.applied {
		return nil, errors.New("a connection reset")
	}
	out, err := d.cs.AppsV1().Deployments(namespace).Get(ctx, name, opts)
	if err == nil {
		out.ResourceVersion = version(out)
	}
	return out, err
}

// version is a resource version of d as the API server gives one: it
// changes whenever d changes. The fake keeps none.
func version(d *appsv1.Deployment) string {
	c := d.DeepCopy()
	c.ResourceVersion = ""
	for i := range c.ManagedFields {
		c.ManagedFields[i].Time = nil
	}
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (d *deployments) Apply(ctx context.Context, ac *appsv1ac.DeploymentApplyConfiguration, opts metav1.ApplyOptions) (*appsv1.Deployment, error) {
	dry := slices.Contains(opts.DryRun, metav1.DryRunAll)
	if dry {
		d.note("apply dry-run manager=" + opts.FieldManager + " force=" + boolWord(opts.Force))
	} else {
		d.note("apply manager=" + opts.FieldManager + " force=" + boolWord(opts.Force))
		d.applied = true
	}
	cur, err := d.cs.AppsV1().Deployments(namespace).Get(ctx, *ac.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if ac.ResourceVersion != nil && *ac.ResourceVersion != version(cur) {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, *ac.Name,
			errors.New("the object has been modified; please apply your changes to the latest version and try again"))
	}
	// The fake takes no resource version in an apply.
	sent := *ac
	sent.ResourceVersion = nil
	cs := d.cs
	if dry {
		// A copy of the server, with the object and its managed fields.
		cs = kubefake.NewClientset(cur.DeepCopy())
	}
	if !dry && d.lose && d.lostBeforeWrite {
		return nil, apierrors.NewTimeoutError("the request timed out", 0)
	}
	out, err := cs.AppsV1().Deployments(namespace).Apply(ctx, &sent, metav1.ApplyOptions{FieldManager: opts.FieldManager, Force: opts.Force})
	if err != nil {
		return nil, err
	}
	if dry && d.dryExtra != nil {
		d.dryExtra(out)
	}
	if !dry && d.lose {
		return nil, apierrors.NewTimeoutError("the request timed out", 0)
	}
	return out, nil
}

func boolWord(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// sigs is a fake of the signature check.
type sigs struct {
	refuse, version string
	asked           []string
}

func (s *sigs) Check(bundle []byte, digest, own string) (string, string) {
	s.asked = append(s.asked, string(bundle)+" "+digest+" "+own)
	if s.refuse != "" {
		return "", s.refuse
	}
	return s.version, ""
}

type updFixture struct {
	cs     *kubefake.Clientset
	d      *deployments
	u      *SelfUpdate
	sig    *sigs
	log    []string
	events []*corev1.Event
	evErr  error
	// podImage is the image of the agent's own pod, as PodImage reads it.
	podImage string
}

func (f *updFixture) Create(_ context.Context, ev *corev1.Event, _ metav1.CreateOptions) (*corev1.Event, error) {
	f.d.note("event")
	if f.evErr != nil {
		return nil, f.evErr
	}
	f.events = append(f.events, ev)
	return ev, nil
}

// newUpdFixture makes a cluster whose agent Deployment d minosctl applied
// server-side, as attach and "minosctl manage on" do.
func newUpdFixture(t *testing.T, d *appsv1.Deployment) *updFixture {
	t.Helper()
	f := &updFixture{cs: kubefake.NewClientset(), sig: &sigs{version: "v0.2.0-alpha.5"}}
	if d != nil {
		f.applyAs(t, d, attach.FieldManager, true)
	}
	f.d = &deployments{cs: f.cs, log: &f.log}
	f.podImage = updFrom
	f.u = &SelfUpdate{Manage: true, Deployments: f.d, Events: f, Signatures: f.sig, Version: "v0.2.0-alpha.4",
		PodImage: func(context.Context) (string, error) { return f.podImage, nil },
		Now:      func() time.Time { return time.Unix(1700000000, 0) }}
	return f
}

func (f *updFixture) applyAs(t *testing.T, d *appsv1.Deployment, manager string, force bool) error {
	t.Helper()
	_, err := f.cs.AppsV1().Deployments(namespace).Apply(context.Background(), applyConfig(t, d), metav1.ApplyOptions{FieldManager: manager, Force: force})
	return err
}

func (f *updFixture) current(t *testing.T) *appsv1.Deployment {
	t.Helper()
	d, err := f.cs.AppsV1().Deployments(namespace).Get(context.Background(), deployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *updFixture) image(t *testing.T) string {
	t.Helper()
	return f.current(t).Spec.Template.Spec.Containers[0].Image
}

// writes are the calls that write: the real apply and the Event.
func (f *updFixture) writes() []string {
	var out []string
	for _, s := range f.log {
		if s == "event" || strings.HasPrefix(s, "apply manager") {
			out = append(out, s)
		}
	}
	return out
}

func update(f *updFixture, image string) string {
	return f.u.Update(context.Background(), image, []byte("bundle"))
}

// The update changes the image of the agent's container and nothing else of
// the Deployment, in this order: read, signature, dry run, Event, apply,
// both applies as minosctl without force.
func TestTheUpdateChangesOnlyTheImage(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	before := f.current(t)
	if refused := update(f, updTo); refused != "" {
		t.Fatalf("refused %q", refused)
	}
	after := f.current(t)
	if got := after.Spec.Template.Spec.Containers[0].Image; got != updTo {
		t.Fatalf("the image after the update: %s", got)
	}
	after.Spec.Template.Spec.Containers[0].Image = updFrom
	for _, m := range []*metav1.ObjectMeta{&before.ObjectMeta, &after.ObjectMeta} {
		m.ResourceVersion, m.Generation, m.ManagedFields = "", 0, nil
	}
	if !apiequality.Semantic.DeepEqual(before, after) {
		t.Errorf("the update changed more than the image:\nbefore %+v\nafter  %+v", before, after)
	}
	want := []string{"get", "apply dry-run manager=minosctl force=false", "event", "apply manager=minosctl force=false"}
	if !slices.Equal(f.log, want) {
		t.Errorf("the calls:\n%s\nwant\n%s", strings.Join(f.log, "\n"), strings.Join(want, "\n"))
	}
	if len(f.events) != 1 || f.events[0].Message != UpdateMessage(updFrom, updTo, "v0.2.0-alpha.5") || f.events[0].InvolvedObject.Name != deployment {
		t.Errorf("the Event: %+v", f.events)
	}
	if len(f.sig.asked) != 1 || f.sig.asked[0] != "bundle sha256:"+strings.Repeat("2", 64)+" v0.2.0-alpha.4" {
		t.Errorf("the signature was asked: %q", f.sig.asked)
	}
}

// After an update the image is still minosctl's: the documented ways back
// (minosctl manage on, minosctl attach again, kubectl apply --server-side
// --field-manager=minosctl) put the previous image back without a
// conflict and without force.
func TestTheWaysBackMeetNoConflict(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	if refused := update(f, updTo); refused != "" {
		t.Fatalf("refused %q", refused)
	}
	if err := f.applyAs(t, agentDeployment(updFrom), attach.FieldManager, false); err != nil {
		t.Fatalf("applying agent.yaml again as minosctl: %v", err)
	}
	if got := f.image(t); got != updFrom {
		t.Errorf("the image after the way back: %s", got)
	}
	// No manager but minosctl's apply holds a field of the container.
	for _, m := range f.current(t).ManagedFields {
		if m.Manager != attach.FieldManager || m.Operation != metav1.ManagedFieldsOperationApply {
			t.Errorf("a manager %s (%s) holds fields of the Deployment", m.Manager, m.Operation)
		}
	}
}

// Every refusal before the dry run writes nothing and sends no apply.
func TestTheUpdateRefusals(t *testing.T) {
	gone := metav1.Now()
	for _, tc := range []struct {
		name   string
		dep    *appsv1.Deployment
		manage bool
		image  string
		sig    string
		want   string
	}{
		{"the observe mode", agentDeployment(updFrom), false, updTo, "", UpdateObserveMode},
		{"an image not pinned by digest", agentDeployment(updFrom), true, "registry.example/minosd/minosd-agent-manage:v2", "", UpdateImageNotPinned},
		{"another repository", agentDeployment(updFrom), true, updOther, "", UpdateOtherRepository},
		{"the same digest", agentDeployment(updFrom), true, strings.Replace(updFrom, ":v1@", ":v1.0@", 1), "", UpdateSameImage},
		{"no Deployment", nil, true, updTo, "", UpdateNotAttach},
		{"a Deployment without attach's mark", func() *appsv1.Deployment {
			d := agentDeployment(updFrom)
			delete(d.Labels, markLabel)
			return d
		}(), true, updTo, "", UpdateNotAttach},
		{"a second container", func() *appsv1.Deployment {
			d := agentDeployment(updFrom)
			d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers, corev1.Container{Name: "side", Image: updFrom})
			return d
		}(), true, updTo, "", UpdateNotAttach},
		{"a container of another name", func() *appsv1.Deployment {
			d := agentDeployment(updFrom)
			d.Spec.Template.Spec.Containers[0].Name = "other"
			return d
		}(), true, updTo, "", UpdateNotAttach},
		{"a container image not pinned", agentDeployment("registry.example/minosd/minosd-agent-manage:v1"), true, updTo, "", UpdateNotAttach},
		{"a signature refused", agentDeployment(updFrom), true, updTo, signature.NotNewer, signature.NotNewer},
		{"another signature refusal", agentDeployment(updFrom), true, updTo, signature.OtherAgentImage, signature.OtherAgentImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFixture(t, tc.dep)
			if tc.dep != nil {
				f.podImage = tc.dep.Spec.Template.Spec.Containers[0].Image
			}
			f.u.Manage = tc.manage
			f.sig.refuse = tc.sig
			if got := update(f, tc.image); got != tc.want {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
			for _, s := range f.log {
				if s != "get" {
					t.Errorf("a refusal sent %q", s)
				}
			}
			if tc.dep != nil {
				if got := f.image(t); got != tc.dep.Spec.Template.Spec.Containers[0].Image {
					t.Errorf("the image after a refusal: %s", got)
				}
			}
		})
	}
	// What the server answers for the Deployment, which the fake would not
	// hold: another name or namespace, one being deleted.
	for name, edit := range map[string]func(*appsv1.Deployment){
		"another name":      func(d *appsv1.Deployment) { d.Name = "other" },
		"another namespace": func(d *appsv1.Deployment) { d.Namespace = "default" },
		"being deleted":     func(d *appsv1.Deployment) { d.DeletionTimestamp = &gone },
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpdFixture(t, agentDeployment(updFrom))
			f.cs.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				d := agentDeployment(updFrom)
				edit(d)
				return true, d, nil
			})
			if got := update(f, updTo); got != UpdateNotAttach {
				t.Errorf("refused %q, want %q", got, UpdateNotAttach)
			}
			if len(f.writes()) != 0 {
				t.Errorf("writes: %v", f.writes())
			}
		})
	}
}

// The update is the pod's to make only when its Deployment names the image
// the pod runs: a Deployment that names another (a rollout under way, a
// change by someone else), the offered one included, is refused
// deploymentChanged, and a pod image that cannot be read decides nothing.
// Nothing is written.
func TestTheUpdateRefusesWhenThePodRunsAnotherImage(t *testing.T) {
	for _, tc := range []struct {
		name, dep string
		pod       func(context.Context) (string, error)
		want      string
	}{
		{"the Deployment names a newer image", updFrom, func(context.Context) (string, error) { return strings.Replace(updFrom, "1111", "3333", 1), nil }, UpdateDeploymentChanged},
		{"the Deployment names the offered image already", updTo, func(context.Context) (string, error) { return updFrom, nil }, UpdateDeploymentChanged},
		{"the pod image unreadable", updFrom, func(context.Context) (string, error) { return "", ErrOwnPodImage }, UpdateUnreadable},
		{"the pod list refused", updFrom, func(context.Context) (string, error) { return "", ErrNoRight }, UpdateNoRight},
		{"no pod image reader", updFrom, nil, UpdateUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFixture(t, agentDeployment(tc.dep))
			f.u.PodImage = tc.pod
			if got := update(f, updTo); got != tc.want {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
			if len(f.writes()) != 0 {
				t.Errorf("writes: %v", f.writes())
			}
			if got := f.image(t); got != tc.dep {
				t.Errorf("the image after a refusal: %s", got)
			}
		})
	}
}

// A read the cluster refuses (a manage mode switched on by an older
// minosctl has no rule for it) is noRight, and the image read for a Hello
// says so; any other failed read is unreadable.
func TestAReadTheClusterRefuses(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.cs.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, deployment, errors.New("no rule"))
	})
	if got := update(f, updTo); got != UpdateNoRight {
		t.Errorf("refused %q, want %q", got, UpdateNoRight)
	}
	if _, err := f.u.Image(context.Background()); !errors.Is(err, ErrNoRight) {
		t.Errorf("the image read: %v", err)
	}
	f = newUpdFixture(t, agentDeployment(updFrom))
	f.cs.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("x"))
	})
	if got := update(f, updTo); got != UpdateUnreadable {
		t.Errorf("refused %q, want %q", got, UpdateUnreadable)
	}
}

// A Deployment changed between the read and the apply is not overwritten:
// the apply's resource version does not match, and the refusal says so.
func TestTheUpdateDoesNotOverwriteAChangedDeployment(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	owners := agentDeployment(updFrom)
	owners.Spec.Template.Spec.Containers[0].Args = append(owners.Spec.Template.Spec.Containers[0].Args, "--period=2m")
	// The read the agent decides on, then the owner's change.
	d, refused := f.u.own(context.Background())
	if refused != "" {
		t.Fatal(refused)
	}
	if err := f.applyAs(t, owners, attach.FieldManager, false); err != nil {
		t.Fatal(err)
	}
	ac, elsewhere, err := change(d, updTo)
	if err != nil || elsewhere {
		t.Fatal(err, elsewhere)
	}
	_, err = f.d.Apply(context.Background(), ac, metav1.ApplyOptions{FieldManager: attachManager})
	if got := applyRefusal(err); got != UpdateDeploymentChanged {
		t.Errorf("refused %q, want %q", got, UpdateDeploymentChanged)
	}
	if got := f.current(t); got.Spec.Template.Spec.Containers[0].Image != updFrom || len(got.Spec.Template.Spec.Containers[0].Args) != 4 {
		t.Errorf("the owner's Deployment was overwritten: %+v", got.Spec.Template.Spec.Containers[0])
	}
	if !strings.Contains(string(mustJSON(t, ac)), `"resourceVersion":"`+d.ResourceVersion+`"`) {
		t.Errorf("the apply holds no resource version: %s", mustJSON(t, ac))
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An image another manager wrote last is not taken over: by kubectl apply
// without --server-side or an edit, minosctl no longer holds it; shared
// with another server-side applier, the API server refuses the apply.
func TestAnImageOwnedElsewhereIsNotTakenOver(t *testing.T) {
	// Written by another manager: minosctl holds the image no more.
	f := newUpdFixture(t, agentDeployment(updFrom))
	edited := f.current(t)
	edited.Spec.Template.Spec.Containers[0].Image = strings.Replace(updFrom, "1111", "3333", 1)
	if _, err := f.cs.AppsV1().Deployments(namespace).Update(context.Background(), edited, metav1.UpdateOptions{FieldManager: "kubectl-edit"}); err != nil {
		t.Fatal(err)
	}
	f.podImage = edited.Spec.Template.Spec.Containers[0].Image // its pods run it
	if got := update(f, updTo); got != UpdateOwnedElsewhere {
		t.Errorf("an image written by another: refused %q, want %q", got, UpdateOwnedElsewhere)
	}
	if len(f.writes()) != 0 || slices.ContainsFunc(f.log, func(s string) bool { return strings.HasPrefix(s, "apply") }) {
		t.Errorf("calls: %v", f.log)
	}
	// Shared: the dry run is refused with the conflict.
	f = newUpdFixture(t, agentDeployment(updFrom))
	if err := f.applyAs(t, agentDeployment(updFrom), "someone-else", false); err != nil {
		t.Fatal(err)
	}
	if got := update(f, updTo); got != UpdateOwnedElsewhere {
		t.Errorf("a shared image: refused %q, want %q", got, UpdateOwnedElsewhere)
	}
	if len(f.writes()) != 0 || f.image(t) != updFrom {
		t.Errorf("writes %v, image %s", f.writes(), f.image(t))
	}
}

// A dry run whose result differs in more than the image (a mutating
// webhook, a default the server adds) refuses before the Event.
func TestADryRunThatChangesMoreRefuses(t *testing.T) {
	for name, extra := range map[string]func(*appsv1.Deployment){
		"a label":    func(d *appsv1.Deployment) { d.Labels["added"] = "x" },
		"an arg":     func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Args = nil },
		"a replica":  func(d *appsv1.Deployment) { three := int32(3); d.Spec.Replicas = &three },
		"the image":  func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = updOther },
		"a template": func(d *appsv1.Deployment) { d.Spec.Template.Annotations = map[string]string{"x": "y"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpdFixture(t, agentDeployment(updFrom))
			f.d.dryExtra = extra
			if got := update(f, updTo); got != UpdateNotOnlyImage {
				t.Errorf("refused %q, want %q", got, UpdateNotOnlyImage)
			}
			if len(f.writes()) != 0 || f.image(t) != updFrom {
				t.Errorf("writes %v, image %s", f.writes(), f.image(t))
			}
		})
	}
}

// No record, no change: an Event that cannot be written refuses the update
// before the apply.
func TestTheUpdateWithoutItsEvent(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.evErr = errors.New("forbidden")
	if got := update(f, updTo); got != UpdateEventNotWritten {
		t.Errorf("refused %q, want %q", got, UpdateEventNotWritten)
	}
	if slices.Contains(f.log, "apply manager=minosctl force=false") || f.image(t) != updFrom {
		t.Errorf("an apply was sent without its Event: %v", f.log)
	}
}

// A lost answer to the apply is read back: taken when the Deployment names
// the new image; unknown when it still names the old (a write whose answer
// was lost may land after the read) or cannot be read.
func TestALostAnswerIsReadBack(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.d.lose = true
	if got := update(f, updTo); got != "" {
		t.Errorf("an apply made and its answer lost: %q, want taken", got)
	}
	if f.log[len(f.log)-1] != "get" {
		t.Errorf("not read back: %v", f.log)
	}
	f = newUpdFixture(t, agentDeployment(updFrom))
	f.d.lose, f.d.lostBeforeWrite = true, true
	if got := update(f, updTo); got != UpdateUnknown {
		t.Errorf("an apply not seen made and its answer lost: %q, want %q", got, UpdateUnknown)
	}
	f = newUpdFixture(t, agentDeployment(updFrom))
	f.d.lose, f.d.getErrAfterApply = true, true
	if got := update(f, updTo); got != UpdateUnknown {
		t.Errorf("an answer lost and no read back: %q, want %q", got, UpdateUnknown)
	}
}

// The answers to the apply, as the API server gives them.
func TestTheApplyRefusals(t *testing.T) {
	gr := schema.GroupResource{Group: "apps", Resource: "deployments"}
	fieldConflict := apierrors.NewApplyConflict([]metav1.StatusCause{{Type: metav1.CauseTypeFieldManagerConflict, Field: ".spec.template.spec.containers[name=\"agent\"].image"}}, "conflict")
	for _, tc := range []struct {
		err      error
		want     string
		answered bool
	}{
		{apierrors.NewForbidden(gr, deployment, errors.New("x")), UpdateNoRight, true},
		{apierrors.NewNotFound(gr, deployment), UpdateNotAttach, true},
		{apierrors.NewConflict(gr, deployment, errors.New("x")), UpdateDeploymentChanged, true},
		{fieldConflict, UpdateOwnedElsewhere, true},
		{apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, deployment, nil), UpdateUnexpected, true},
		{apierrors.NewGenericServerResponse(http.StatusUnprocessableEntity, "", gr, "", "x", 0, false), UpdateUnexpected, true},
		{apierrors.NewInternalError(errors.New("x")), UpdateUnexpected, false},
		{apierrors.NewTimeoutError("x", 0), UpdateUnexpected, false},
		{apierrors.NewServiceUnavailable("x"), UpdateUnexpected, false},
		{apierrors.NewTooManyRequests("x", 1), UpdateUnexpected, false},
		{errors.New("a connection reset"), UpdateUnexpected, false},
	} {
		if got := applyRefusal(tc.err); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
		if got := answered(tc.err); got != tc.answered {
			t.Errorf("%v: answered %v", tc.err, got)
		}
	}
	if applyRefusal(nil) != "" {
		t.Error("no error is a refusal")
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

// The names the update reads and writes are the ones attach writes, and
// its field manager is attach's.
func TestTheUpdateNamesAreAttachs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "attach", "templates", "deployment.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"name: " + deployment, "namespace: " + namespace, markLabel + ": " + markValue, "- name: " + agentContainer, "type: RollingUpdate"} {
		if !bytes.Contains(b, []byte(s)) {
			t.Errorf("deployment.tmpl does not hold %q", s)
		}
	}
	if attachManager != attach.FieldManager {
		t.Errorf("the update applies as %s; attach as %s", attachManager, attach.FieldManager)
	}
}

// The words of the closed list are distinct.
func TestTheUpdateRefusalsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, w := range UpdateRefusals {
		if seen[w] || w == UpdateUnknown {
			t.Errorf("the word %q", w)
		}
		seen[w] = true
	}
}

// A Deployment read without a resource version gives no apply: the apply
// would hold no precondition.
func TestNoApplyWithoutAResourceVersion(t *testing.T) {
	d := agentDeployment(updFrom)
	if _, _, err := change(d, updTo); err == nil {
		t.Error("an apply was made of a Deployment with no resource version")
	}
	d.ResourceVersion = "7"
	// With one, the apply is made of what minosctl holds: here nothing (the
	// fixture has no managed fields), so the image is another's.
	ac, elsewhere, err := change(d, updTo)
	if err != nil || ac != nil || !elsewhere {
		t.Errorf("%v %v %v", ac, elsewhere, err)
	}
}

// What the agent says it runs is its own pod's image, not the one its
// Deployment names: while a rollout is under way the Deployment names the
// new image and an old pod may hold the Lease, and the hub ends an update
// done on the word of a later session.
func TestTheImageSaidIsThePods(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updTo))
	f.podImage = updFrom
	if got, err := f.u.Image(context.Background()); err != nil || got != updFrom {
		t.Errorf("the image said: %q, %v; the pod runs %s and its Deployment names %s", got, err, updFrom, updTo)
	}
	f.u.PodImage = nil
	if got, err := f.u.Image(context.Background()); !errors.Is(err, ErrOwnPodImage) || got != "" {
		t.Errorf("without a read of its pod the agent says %q, %v", got, err)
	}
	f.u.PodImage = func(context.Context) (string, error) { return "", ErrNoRight }
	if _, err := f.u.Image(context.Background()); !errors.Is(err, ErrNoRight) {
		t.Errorf("a pod read the cluster refuses: %v", err)
	}
	// The Deployment is still read first: one that is not attach's says
	// no image, whatever the pod runs.
	f = newUpdFixture(t, nil)
	if got, err := f.u.Image(context.Background()); err == nil || got != "" {
		t.Errorf("no Deployment: %q, %v", got, err)
	}
}

// RunsManage says whether the agent's own Deployment still tells its
// container the manage mode; a Deployment not read as attach's decides
// nothing.
func TestRunsManageReadsTheMode(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	if yes, err := f.u.RunsManage(context.Background()); err != nil || !yes {
		t.Errorf("the manage Deployment: %v, %v", yes, err)
	}
	observe := agentDeployment(updFrom)
	observe.Spec.Template.Spec.Containers[0].Args = []string{"--hub-url=https://hub.example:8443", "--cluster-id=cl-1"}
	f = newUpdFixture(t, observe)
	if yes, err := f.u.RunsManage(context.Background()); err != nil || yes {
		t.Errorf("the observe Deployment: %v, %v", yes, err)
	}
	f = newUpdFixture(t, nil)
	if _, err := f.u.RunsManage(context.Background()); err == nil {
		t.Error("no Deployment decided the mode")
	}
}

// RunsOwnImage says whether the Deployment runs the manage mode with the
// image the pod of an update ran, by its digest: not while it names the new
// image, and again after each way back, "kubectl rollout undo" before or
// after "minosctl manage on". An undo after manage on goes back to the new
// image, the revision before.
func TestRunsOwnImageFollowsTheWaysBack(t *testing.T) {
	names := func(t *testing.T, f *updFixture, want bool, when string) {
		t.Helper()
		if got, err := f.u.RunsOwnImage(context.Background()); err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", when, got, err, want)
		}
	}
	manageOn := func(t *testing.T, f *updFixture) {
		t.Helper()
		if err := f.applyAs(t, agentDeployment(updFrom), attach.FieldManager, true); err != nil {
			t.Fatal(err)
		}
	}
	// undo writes the template of a revision back, as kubectl does.
	undo := func(t *testing.T, f *updFixture, image string) {
		t.Helper()
		d := f.current(t)
		d.Spec.Template = agentDeployment(image).Spec.Template
		if _, err := f.cs.AppsV1().Deployments(namespace).Update(context.Background(), d, metav1.UpdateOptions{FieldManager: "kubectl-rollout"}); err != nil {
			t.Fatal(err)
		}
	}
	updated := func(t *testing.T) *updFixture {
		t.Helper()
		f := newUpdFixture(t, agentDeployment(updFrom))
		if refused := update(f, updTo); refused != "" {
			t.Fatalf("refused %q", refused)
		}
		names(t, f, false, "after the update")
		return f
	}
	t.Run("undo, then manage on", func(t *testing.T) {
		f := updated(t)
		undo(t, f, updFrom)
		names(t, f, true, "after the undo")
		manageOn(t, f)
		names(t, f, true, "after manage on")
	})
	t.Run("manage on, then undo", func(t *testing.T) {
		f := updated(t)
		manageOn(t, f)
		names(t, f, true, "after manage on")
		undo(t, f, updTo)
		names(t, f, false, "after the undo to the new image")
		undo(t, f, updFrom)
		names(t, f, true, "after the second undo")
	})
	t.Run("the write never made", func(t *testing.T) {
		f := newUpdFixture(t, agentDeployment(updFrom))
		f.d.lose, f.d.lostBeforeWrite = true, true
		if refused := update(f, updTo); refused != UpdateUnknown {
			t.Fatalf("refused %q", refused)
		}
		names(t, f, true, "after the lost answer")
	})
	t.Run("the same image under another name", func(t *testing.T) {
		f := updated(t)
		undo(t, f, "mirror.example/minosd-agent-manage:other@"+agentimage.Digest(updFrom))
		names(t, f, true, "the digest the pod runs")
	})
	t.Run("the observe mode", func(t *testing.T) {
		f := updated(t)
		d := f.current(t)
		d.Spec.Template = agentDeployment(updFrom).Spec.Template
		d.Spec.Template.Spec.Containers[0].Args = []string{"--cluster-id=cl-1"}
		if _, err := f.cs.AppsV1().Deployments(namespace).Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		names(t, f, false, "a Deployment that observes")
	})
}

// RunsOwnImage decides nothing without the pod's image (an update is then
// refused, so no process has made one) or without its Deployment, and reads
// nothing else than the Deployment, the one read both modes' Roles give.
func TestRunsOwnImageThatIsNotKnown(t *testing.T) {
	f := newUpdFixture(t, agentDeployment(updFrom))
	f.u.PodImage = func(context.Context) (string, error) { return "", ErrOwnPodImage }
	if refused := update(f, updTo); refused != UpdateUnreadable {
		t.Errorf("an update by a pod whose image is not known: refused %q", refused)
	}
	if yes, err := f.u.RunsOwnImage(context.Background()); yes || !errors.Is(err, ErrOwnPodImage) {
		t.Errorf("a pod whose image is not known: %v, %v", yes, err)
	}

	f = newUpdFixture(t, agentDeployment(updFrom))
	if refused := update(f, updTo); refused != "" {
		t.Fatalf("refused %q", refused)
	}
	f.u.PodImage = func(context.Context) (string, error) {
		t.Error("the pod was listed")
		return "", ErrNoRight
	}
	f.log = nil
	if _, err := f.u.RunsOwnImage(context.Background()); err != nil || !slices.Equal(f.log, []string{"get"}) {
		t.Errorf("the calls %v, %v; want one get", f.log, err)
	}
	f.d.getErrAfterApply = true
	if yes, err := f.u.RunsOwnImage(context.Background()); yes || err == nil {
		t.Errorf("a Deployment that cannot be read: %v, %v", yes, err)
	}
}

// OwnPodImage finds the agent's pod under its name and UID, and takes the
// pinned image of its agent container; anything else is no image.
func TestOwnPodImage(t *testing.T) {
	own := OwnPod{Namespace: namespace, Name: "minosd-agent-5d4f8-abcde", UID: "0f6e4c4e-6d1b-4b9a-9d55-2b1e0c3f7a10"}
	pod := func(name, uid, container, image string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID(uid)},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: container, Image: image}}}}
	}
	for _, tc := range []struct {
		name string
		pods []runtime.Object
		own  OwnPod
		want string
	}{
		{"its pod", []runtime.Object{pod(own.Name, own.UID, agentContainer, updFrom), pod("minosd-agent-5d4f8-zzzzz", "1f6e4c4e-6d1b-4b9a-9d55-2b1e0c3f7a10", agentContainer, updTo)}, own, updFrom},
		{"another UID under its name", []runtime.Object{pod(own.Name, "1f6e4c4e-6d1b-4b9a-9d55-2b1e0c3f7a10", agentContainer, updFrom)}, own, ""},
		{"no pod", nil, own, ""},
		{"another container", []runtime.Object{pod(own.Name, own.UID, "other", updFrom)}, own, ""},
		{"an image not pinned", []runtime.Object{pod(own.Name, own.UID, agentContainer, "registry.example/minosd/minosd-agent-manage:v1")}, own, ""},
		{"another namespace", []runtime.Object{pod(own.Name, own.UID, agentContainer, updFrom)}, OwnPod{Namespace: "default", Name: own.Name, UID: own.UID}, ""},
		{"no UID", []runtime.Object{pod(own.Name, own.UID, agentContainer, updFrom)}, OwnPod{Namespace: namespace, Name: own.Name}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := kubefake.NewClientset(tc.pods...)
			got, err := OwnPodImage(context.Background(), cs.CoreV1().Pods(namespace), tc.own)
			if got != tc.want || (tc.want == "") != (err != nil) {
				t.Errorf("%q, %v; want %q", got, err, tc.want)
			}
		})
	}
	cs := kubefake.NewClientset()
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("no rule"))
	})
	if _, err := OwnPodImage(context.Background(), cs.CoreV1().Pods(namespace), own); !errors.Is(err, ErrNoRight) {
		t.Errorf("a list the cluster refuses: %v", err)
	}
}
