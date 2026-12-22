package apply

import (
	"context"
	"errors"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/agentimage"
)

// The agent update: in the manage mode, and only there, the agent changes
// the image of its own container, in its own Deployment, to an image the
// hub offers (the hub's manage image, which the owner asked for through the
// API), and only when the image's signature, which the hub relays and
// cannot make, shows it is this project's release of the manage agent at a
// version higher than the agent's own (package signature). It is the
// agent's one write to its own Deployment, and it is in this package so
// that only the manage build holds it: the observe binary links nothing of this package
// (cmd/minosd-agent, TestTheObserveBinaryLinksNoWriteCall).
//
// The right is the owner's: the manage mode's Role, which only the owner's
// "minosctl manage on" writes, lets the agent's account get and patch the
// Deployment minosd-agent in minosd-system, by its name. The Role's rule
// covers the whole Deployment; this code limits the change to the image.
// An agent switched to the manage mode by an older minosctl has no such
// rule: its read is refused (noRight), and the owner runs minosctl manage
// on again.
//
// How it is changed: as attach writes it, by a server-side apply under the
// field manager minosctl, of the fields minosctl applied (read from the
// Deployment's managed fields) with only the image replaced, at the
// Deployment's resource version. So the image stays attach's own: the
// documented ways back ("minosctl manage on", "minosctl attach" again,
// "kubectl apply --server-side --field-manager=minosctl") meet no conflict.
// A Deployment changed after it was read, or an image last written by
// another manager, is refused by the API server, and nothing is
// overwritten.
//
// The order: every check that reads nothing; the Deployment read; the
// signature; a server dry run of the apply, whose result must differ from
// the Deployment in the image alone; the Event naming both images; the
// apply. An answer to the apply that is lost is read back before it is
// reported.
//
// The Deployment runs two pods with a rolling update that starts a new pod
// before an old one goes, and counts a new pod available only after it has
// run for 30 seconds (minReadySeconds): once the apply is taken, pods of
// the new image replace the old ones one at a time, and the Lease, not the
// strategy, keeps one agent at a time. The process that took the update
// serves no more and gives the Lease up once its report is taken (package
// run), so another pod serves, until the Deployment names the image it runs
// again (RunsOwnImage). When the new image does not start,
// or ends within its first 30 seconds, the rollout stops there and the old
// pods run on, and the hub fails the update when no agent of the new image
// comes back. minosd does not roll back; the owner does it with minosctl or
// kubectl (docs/manage.md).
//
// What the agent says it runs (Image) is its own pod's image, not the
// Deployment's: while a rollout is under way the Deployment names the new
// image and the pod of an old one may hold the Lease, and the hub ends an
// update done on the word of the image a later session runs. For the same
// reason an update is made only by a pod whose Deployment names the image
// the pod runs: another is a rollout under way or a change by someone else
// (deploymentChanged).

// The refusals of an agent update: words of the hub's closed list, with
// the words of package signature.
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
	// UpdateOwnedElsewhere: the image of the agent's container was last
	// written by another than minosctl (kubectl apply without
	// --server-side, an edit by hand): the agent does not take it over.
	UpdateOwnedElsewhere = "ownedElsewhere"
	// UpdateNotOnlyImage: the dry run of the change would change more of
	// the Deployment than the image.
	UpdateNotOnlyImage = "notOnlyImage"
)

// UpdateUnknown is not a refusal: whether the Deployment changed is not
// known. The answer to the apply was lost and the read back failed or still
// showed the old image (a write whose answer was lost may land later), or
// the apply was accepted with an answer this code did not expect.
// The agent reports nothing and takes nothing more; the hub learns the end
// from the agent's next start, or from its bound.
const UpdateUnknown = "-"

// UpdateRefusals are the words above and those of the signature check, the
// closed list the hub holds a report to.
var UpdateRefusals = append([]string{
	UpdateObserveMode, UpdateImageNotPinned, UpdateOtherRepository, UpdateSameImage, UpdateNotAttach,
	UpdateUnreadable, UpdateDeploymentChanged, UpdateNoRight, UpdateEventNotWritten, UpdateUnexpected,
	UpdateOwnedElsewhere, UpdateNotOnlyImage,
}, signature.Refusals...)

// The container and the mark of the agent's Deployment, and the field
// manager, as attach writes them (a test holds them to attach).
const (
	agentContainer = "agent"
	markLabel      = "app.kubernetes.io/managed-by"
	markValue      = "minosctl"
	attachManager  = "minosctl"
)

// DeploymentApplier is the part of the Kubernetes API the agent update
// uses: read the agent's own Deployment by its name, and apply to it. The
// typed client of client-go for the Deployments of one namespace fits it.
type DeploymentApplier interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*appsv1.Deployment, error)
	Apply(ctx context.Context, deployment *appsv1ac.DeploymentApplyConfiguration, opts metav1.ApplyOptions) (*appsv1.Deployment, error)
}

// Signatures checks an update's signature: package signature's Checker.
type Signatures interface {
	Check(bundle []byte, digest, own string) (version, refused string)
}

// SelfUpdate changes the image of the agent's own Deployment.
type SelfUpdate struct {
	// Manage says that the agent runs in the manage mode. SelfUpdate
	// refuses everything without it.
	Manage bool
	// Deployments is the client of the agent's namespace.
	Deployments DeploymentApplier
	// Events writes the record of an update; the engine's Events client.
	Events EventCreator
	// Signatures checks the signature of the image offered.
	Signatures Signatures
	// Version is the agent's own version (its build's).
	Version string
	// PodImage reads the image of the agent's container in the pod this
	// process runs in (OwnPodImage). Without it Image fails: the agent then
	// says no image and is offered no update.
	PodImage func(ctx context.Context) (string, error)
	Now      func() time.Time

	// ran is the image this process read as its own pod's at its last
	// Update, "" before one: what RunsOwnImage compares with. The agent
	// calls the two one after the other, never at once.
	ran string
}

// InClusterSelfUpdate returns the agent update for the pod this process
// runs in, with its service account, the built-in Sigstore root and the
// agent's own version. pod names that pod (the Downward API's namespace,
// name and UID); a pod not named (podErr) reads no image of its own.
func InClusterSelfUpdate(manage bool, version string, pod OwnPod, podErr error) (*SelfUpdate, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("apply: this process does not run in a pod with a service account")
	}
	cfg.Timeout = 30 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("apply: no Kubernetes client can be made from the pod's service account")
	}
	sig, err := signature.New()
	if err != nil {
		return nil, err
	}
	podImage := func(ctx context.Context) (string, error) {
		if podErr != nil {
			return "", podErr
		}
		return OwnPodImage(ctx, cs.CoreV1().Pods(pod.Namespace), pod)
	}
	return &SelfUpdate{Manage: manage, Deployments: cs.AppsV1().Deployments(namespace), Events: cs.CoreV1().Events(namespace),
		Signatures: sig, Version: version, PodImage: podImage, Now: time.Now}, nil
}

// OwnPod names the pod the agent runs in, as the Downward API gives it.
type OwnPod struct {
	Namespace, Name, UID string
}

// PodLister lists pods of one namespace; client-go's typed client of the
// Pods of a namespace fits it. The manage mode's ClusterRole lets the
// agent's account list pods (the drain of an upgrade reads them too).
type PodLister interface {
	List(ctx context.Context, opts metav1.ListOptions) (*corev1.PodList, error)
}

// ErrOwnPodImage: the image of the agent's container could not be read
// from its own pod.
var ErrOwnPodImage = errors.New("apply: the image of the agent's container could not be read from its own pod")

// OwnPodImage reads the image of the agent's container in its own pod,
// found under its namespace and name with its UID: the image the pod was
// made with, which the kubelet runs. It must be of the pinned form.
func OwnPodImage(ctx context.Context, pods PodLister, own OwnPod) (string, error) {
	if pods == nil || own.Namespace != namespace || own.Name == "" || own.UID == "" {
		return "", ErrOwnPodImage
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := pods.List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + own.Name})
	switch {
	case apierrors.IsForbidden(err):
		return "", ErrNoRight
	case err != nil || list == nil:
		return "", ErrOwnPodImage
	}
	for _, p := range list.Items {
		if p.Namespace != own.Namespace || p.Name != own.Name || string(p.UID) != own.UID {
			continue
		}
		for _, c := range p.Spec.Containers {
			if c.Name == agentContainer && agentimage.Valid(c.Image) == nil {
				return c.Image, nil
			}
		}
		return "", ErrOwnPodImage
	}
	return "", ErrOwnPodImage
}

// own reads the agent's Deployment: it must carry attach's mark, not be
// going, and hold the one container attach writes, with an image of the
// pinned form.
func (u *SelfUpdate) own(ctx context.Context) (d *appsv1.Deployment, refused string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d, err := u.Deployments.Get(ctx, deployment, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, UpdateNotAttach
	case apierrors.IsForbidden(err):
		return nil, UpdateNoRight
	case err != nil:
		return nil, UpdateUnreadable
	case d == nil || d.Name != deployment || d.Namespace != namespace || d.Labels[markLabel] != markValue || d.DeletionTimestamp != nil:
		return nil, UpdateNotAttach
	}
	cs := d.Spec.Template.Spec.Containers
	if len(cs) != 1 || cs[0].Name != agentContainer || agentimage.Valid(cs[0].Image) != nil {
		return nil, UpdateNotAttach
	}
	return d, ""
}

// ModeManageArg is the argument of the agent's container that sets the
// manage mode: the Deployment that holds it runs the manage mode.
const ModeManageArg = "--mode=manage"

// RunsManage reads the agent's own Deployment and says whether its container
// is still told the manage mode. A Deployment that is not read as attach's
// (missing, going, another shape) or a read the cluster refuses decides
// nothing: an error, and the agent asks the hub for nothing meanwhile.
func (u *SelfUpdate) RunsManage(ctx context.Context) (bool, error) {
	d, refused := u.own(ctx)
	if refused != "" {
		return false, errors.New("apply: the agent's own Deployment could not be read: " + refused)
	}
	return slices.Contains(d.Spec.Template.Spec.Containers[0].Args, ModeManageArg), nil
}

// RunsOwnImage reads the agent's own Deployment once and says whether it
// runs the manage mode with the image, by its digest, that this process's
// pod ran when it made an agent update: the update came to nothing or was
// taken back, and no rollout will replace the pod. It needs no right but
// the read of the Deployment, which both modes have. An image not known (no
// update was made: one is refused while the pod's image is not known) or a
// Deployment not read as attach's decides nothing: an error.
func (u *SelfUpdate) RunsOwnImage(ctx context.Context) (bool, error) {
	if u.ran == "" {
		return false, ErrOwnPodImage
	}
	d, refused := u.own(ctx)
	if refused != "" {
		return false, errors.New("apply: the agent's own Deployment could not be read: " + refused)
	}
	c := d.Spec.Template.Spec.Containers[0]
	return slices.Contains(c.Args, ModeManageArg) && agentimage.Digest(c.Image) == agentimage.Digest(u.ran), nil
}

// Image reads the image the agent runs, for its Hello: its own pod's, once
// its Deployment is read as attach's. It reads nothing in the observe mode.
// A read the cluster refuses says so:
// errors.Is(err, ErrNoRight).
func (u *SelfUpdate) Image(ctx context.Context) (string, error) {
	if !u.Manage {
		return "", errors.New("apply: the agent's image is read only in the manage mode")
	}
	_, refused := u.own(ctx)
	switch refused {
	case "":
	case UpdateNoRight:
		return "", ErrNoRight
	default:
		return "", errors.New("apply: the agent's own Deployment could not be read: " + refused)
	}
	if u.PodImage == nil {
		return "", ErrOwnPodImage
	}
	return u.PodImage(ctx)
}

// ErrNoRight: the cluster does not let the agent read its own Deployment
// or list its own pod (a manage mode switched on by an older minosctl).
var ErrNoRight = errors.New("apply: the cluster does not let the agent read its own Deployment or its own pod: run minosctl manage on again")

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

// change is the apply of the image: the fields minosctl applied, read
// from the Deployment's managed fields, with the image of the agent's
// container replaced, at the Deployment's resource version. ownedElsewhere
// says that minosctl does not hold the image.
func change(d *appsv1.Deployment, image string) (ac *appsv1ac.DeploymentApplyConfiguration, ownedElsewhere bool, err error) {
	if d.ResourceVersion == "" {
		// Without a resource version the apply would hold no
		// precondition: a Deployment changed after the read would be
		// overwritten.
		return nil, false, errors.New("apply: the agent's Deployment was read without a resource version")
	}
	ac, err = appsv1ac.ExtractDeployment(d, attachManager)
	if err != nil {
		return nil, false, err
	}
	if ac.Spec == nil || ac.Spec.Template == nil || ac.Spec.Template.Spec == nil {
		return nil, true, nil
	}
	cs := ac.Spec.Template.Spec.Containers
	if len(cs) != 1 || cs[0].Name == nil || *cs[0].Name != agentContainer || cs[0].Image == nil {
		return nil, true, nil
	}
	cs[0].Image = &image
	ac.WithResourceVersion(d.ResourceVersion)
	return ac, false, nil
}

// onlyImage says that after differs from before in the image of the
// agent's container and in what the API server keeps itself (the resource
// version, the generation, the managed fields), and in nothing else.
func onlyImage(before, after *appsv1.Deployment, image string) bool {
	if after == nil || len(after.Spec.Template.Spec.Containers) != 1 || after.Spec.Template.Spec.Containers[0].Image != image {
		return false
	}
	want := before.DeepCopy()
	want.Spec.Template.Spec.Containers[0].Image = image
	got := after.DeepCopy()
	for _, m := range []*metav1.ObjectMeta{&want.ObjectMeta, &got.ObjectMeta} {
		m.ResourceVersion, m.Generation, m.ManagedFields = "", 0, nil
	}
	return apiequality.Semantic.DeepEqual(want.ObjectMeta, got.ObjectMeta) && apiequality.Semantic.DeepEqual(want.Spec, got.Spec)
}

// UpdateMessage is the text of the update's Event: the two images, which
// are public, and the signed version.
func UpdateMessage(from, to, version string) string {
	return "minosd-agent update: the agent changes its own image from " + from + " to " + to + " (" + version + ", its release signature checked), as the hub asked"
}

// Update changes the image of the agent's own container to image, signed
// by bundle, or refuses with a word of UpdateRefusals; "" says that the
// change was taken and the Deployment rolls to the new image, UpdateUnknown
// that it may have been. Nothing is written on a refusal, except the Event
// when the apply itself is refused after it.
func (u *SelfUpdate) Update(ctx context.Context, image string, bundle []byte) (refused string) {
	if !u.Manage {
		return UpdateObserveMode
	}
	if agentimage.Valid(image) != nil {
		return UpdateImageNotPinned
	}
	d, refused := u.own(ctx)
	if refused != "" {
		return refused
	}
	current := d.Spec.Template.Spec.Containers[0].Image
	// The Deployment must name the image this pod runs: another is a
	// rollout under way or a change by someone else, and the update is not
	// this pod's to make. A pod image that cannot be read decides nothing.
	if u.PodImage == nil {
		return UpdateUnreadable
	}
	switch own, err := u.PodImage(ctx); {
	case errors.Is(err, ErrNoRight):
		return UpdateNoRight
	case err != nil:
		return UpdateUnreadable
	case own != current:
		return UpdateDeploymentChanged
	default:
		u.ran = own
	}
	if refused := u.Check(current, image); refused != "" {
		return refused
	}
	if u.Signatures == nil {
		return signature.SignatureInvalid
	}
	version, refused := u.Signatures.Check(bundle, agentimage.Digest(image), u.Version)
	if refused != "" {
		return refused
	}
	ac, elsewhere, err := change(d, image)
	switch {
	case err != nil:
		return UpdateUnexpected
	case elsewhere:
		return UpdateOwnedElsewhere
	}
	// The server says what the apply would make of the Deployment, and
	// writes nothing: that must be the image alone.
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	dry, err := u.Deployments.Apply(dctx, ac, metav1.ApplyOptions{FieldManager: attachManager, DryRun: []string{metav1.DryRunAll}})
	cancel()
	if err != nil {
		return applyRefusal(err)
	}
	if !onlyImage(d, dry, image) {
		return UpdateNotOnlyImage
	}
	if !u.record(ctx, current, image, version) {
		return UpdateEventNotWritten
	}
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	after, err := u.Deployments.Apply(actx, ac, metav1.ApplyOptions{FieldManager: attachManager})
	switch {
	case err == nil && after != nil && len(after.Spec.Template.Spec.Containers) == 1 && after.Spec.Template.Spec.Containers[0].Image == image:
		return ""
	case err != nil && !answered(err):
		// The answer was lost: what the Deployment says now decides.
		return u.readBack(ctx, current, image)
	case err != nil:
		return applyRefusal(err)
	}
	// Accepted, with an answer this code did not expect: the change may
	// have been made. Nothing is reported and nothing more is taken.
	return UpdateUnknown
}

// answered says that the API server answered the apply with a status: it
// was refused, and nothing changed. A timeout or a broken connection is
// not an answer.
func answered(err error) bool {
	var s apierrors.APIStatus
	if !errors.As(err, &s) {
		return false
	}
	switch {
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err), apierrors.IsTooManyRequests(err),
		apierrors.IsInternalError(err), apierrors.IsServiceUnavailable(err), apierrors.IsUnexpectedServerError(err):
		return false
	}
	return true
}

// readBack decides a change whose answer was lost: the image the
// Deployment names now.
func (u *SelfUpdate) readBack(ctx context.Context, current, image string) string {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	d, err := u.Deployments.Get(rctx, deployment, metav1.GetOptions{})
	if err != nil || d == nil || len(d.Spec.Template.Spec.Containers) != 1 {
		return UpdateUnknown
	}
	switch d.Spec.Template.Spec.Containers[0].Image {
	case image:
		return ""
	case current:
		// Still the old image: but a write whose answer was lost may land
		// after this read. Nothing is reported and nothing more is taken
		// until the pod serves again (RunsOwnImage). A write that lands
		// after that is an ordinary rollout to an image whose signature was
		// checked: the pod serves until the rollout replaces it, and an
		// update it is given meanwhile is refused, since the Deployment no
		// longer names its image.
		return UpdateUnknown
	}
	// Somebody else changed it meanwhile.
	return UpdateDeploymentChanged
}

// applyRefusal classes the answer to the apply or its dry run: a Deployment
// changed since it was read, an image that another manager holds, a
// refusal of the right, or anything else. The API server's message is
// never kept: it can quote the object.
func applyRefusal(err error) string {
	switch {
	case err == nil:
		return ""
	case apierrors.IsForbidden(err):
		return UpdateNoRight
	case apierrors.IsNotFound(err):
		return UpdateNotAttach
	case apierrors.IsConflict(err) && fieldConflict(err):
		return UpdateOwnedElsewhere
	case apierrors.IsConflict(err):
		return UpdateDeploymentChanged
	}
	return UpdateUnexpected
}

// fieldConflict says that a conflict is server-side apply's: a field
// another manager holds.
func fieldConflict(err error) bool {
	var s apierrors.APIStatus
	if !errors.As(err, &s) || s.Status().Details == nil {
		return false
	}
	for _, c := range s.Status().Details.Causes {
		if c.Type == metav1.CauseTypeFieldManagerConflict {
			return true
		}
	}
	return false
}

// record writes the Event of an update, about the agent's Deployment.
func (u *SelfUpdate) record(ctx context.Context, from, to, version string) bool {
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
		Message:        UpdateMessage(from, to, version),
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
