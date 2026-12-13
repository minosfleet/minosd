package observe

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// The system components of a cluster: the control plane, etcd and the
// kubelet as Talos reports them, and the Deployments and DaemonSets of the
// namespace kube-system as Kubernetes lists them.
//
// From Talos the agent reads the status of each static pod (never the
// static pod itself, which holds the owner's arguments and environment),
// the image of the kubelet on Talos 1.14 (never the kubelet's spec) and the
// version etcd reports. From Kubernetes it asks only for the Table form of
// the two lists, without the objects (includeObject=None): the columns a
// "kubectl get" prints, never a pod template, so no environment value of a
// workload reaches the agent at all.
//
// What leaves: the name of a component, its images (at most 16, and a flag
// when there were more), what etcd says of itself (its version, member id,
// a count of its errors and whether it knows a leader), whether a static pod
// is ready, the ready and desired counts of a workload, and nothing else. Of
// a static pod's status the agent decodes its Ready condition, its
// containers' images and, kept in the agent only, each container's restart
// count, a waiting reason of a closed list and whether its last termination
// failed; of a Table only the name, ready, desired and images columns. No
// message, reason, restart count, selector or container name is read into a
// snapshot.

// The kinds of objects of the system components.
const (
	// KindStaticPod is a static pod of the control plane on one machine.
	KindStaticPod = "talos/static-pod"
	// KindKubeletStatus is the image of the kubelet of one machine (Talos
	// 1.14 and later).
	KindKubeletStatus = "talos/kubelet-status"
	// KindEtcdStatus is what etcd reports about itself on one control plane
	// machine: its version, its member id, a count of its errors and
	// whether it knows a leader.
	KindEtcdStatus = "talos/etcd-status"
	// KindDeployment and KindDaemonSet are workloads of kube-system. They
	// are of the cluster, not of a machine: their Machine is empty.
	KindDeployment = "kube/deployment"
	KindDaemonSet  = "kube/daemonset"
)

// ControlPlanePods are the static pods Talos runs on a control plane
// machine. A static status is one of them only when it is named exactly
// "kube-system/<name>-<the node's own name>" (controlPlanePod); any other
// static pod (the owner's own, from the machine configuration, or one whose
// name only begins the same) is not read into a snapshot.
var ControlPlanePods = []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"}

// SystemNamespace is the one namespace whose workloads are read.
const SystemNamespace = "kube-system"

// TableAccept is the one form in which the agent asks for a list of
// workloads: a Table of the meta.k8s.io API, its printed columns only.
const TableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io"

// The limits of what is read of the components.
const (
	// MaxWorkloads is the most Deployments, and the most DaemonSets, one
	// pass reads; the list is asked for with this limit.
	MaxWorkloads = 256
	// maxImages is the most images of one workload or static pod sent.
	maxImages = 16
	// maxCount is the largest ready or desired count sent.
	maxCount = 999_999
)

// Workload is one row of a Table of Deployments or DaemonSets: only what
// leaves the cluster is read of it.
type Workload struct {
	Name    string
	Images  []string
	Desired int64
	Ready   int64
}

// Workloads is one list of kube-system: its first MaxWorkloads rows, and
// whether the API server holds more (More).
type Workloads struct {
	Items []Workload
	More  bool
}

// SystemWorkloads reads the workloads of kube-system as Tables. Both
// methods read; neither can change anything.
type SystemWorkloads interface {
	Deployments(ctx context.Context) (Workloads, error)
	DaemonSets(ctx context.Context) (Workloads, error)
}

// errNotTable is returned for an answer that is not a Table of the columns
// asked for, or that carries the objects: nothing of it is used.
var errNotTable = errors.New("observe: the answer is not a Table of printed columns alone")

// tableReader asks the API server for Tables through a REST client of the
// apps group.
type tableReader struct {
	c rest.Interface
}

// InClusterSystemWorkloads returns the reader of kube-system's workloads,
// with the service account of the pod this process runs in. The Role attach
// creates in kube-system lets that account list Deployments and DaemonSets
// there, and nothing else.
func InClusterSystemWorkloads() (SystemWorkloads, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("observe: this process does not run in a pod with a service account")
	}
	return NewSystemWorkloads(cfg)
}

// NewSystemWorkloads returns the reader of kube-system's workloads for a
// configuration of the API server.
func NewSystemWorkloads(cfg *rest.Config) (SystemWorkloads, error) {
	c := rest.CopyConfig(cfg)
	c.Timeout = KubeTimeout
	cs, err := kubernetes.NewForConfig(c)
	if err != nil {
		return nil, errors.New("observe: no Kubernetes client can be made for the workloads of kube-system")
	}
	return &tableReader{c: cs.AppsV1().RESTClient()}, nil
}

func (t *tableReader) Deployments(ctx context.Context) (Workloads, error) {
	return t.list(ctx, "deployments", deploymentColumns)
}

func (t *tableReader) DaemonSets(ctx context.Context) (Workloads, error) {
	return t.list(ctx, "daemonsets", daemonSetColumns)
}

// list asks for one list of kube-system as a Table without the objects. The
// request is the same every time: GET, the Table form in Accept, the two
// parameters includeObject=None and limit.
func (t *tableReader) list(ctx context.Context, resource string, cols columns) (Workloads, error) {
	raw, err := t.c.Get().
		Namespace(SystemNamespace).
		Resource(resource).
		Param("includeObject", "None").
		Param("limit", strconv.Itoa(MaxWorkloads)).
		SetHeader("Accept", TableAccept).
		Do(ctx).
		Raw()
	if err != nil {
		return Workloads{}, err
	}
	return parseTable(raw, cols)
}

// columns names the printed columns a list is read from.
type columns struct {
	ready, desired, images string
	// readyOfDesired says that the ready column reads "ready/desired", as
	// that of a Deployment does.
	readyOfDesired bool
}

// The printed columns of the two kinds, as the API server names them.
var (
	deploymentColumns = columns{ready: "Ready", images: "Images", readyOfDesired: true}
	daemonSetColumns  = columns{ready: "Ready", desired: "Desired", images: "Images"}
)

// table is the part of a Table the agent decodes. The object of a row is
// decoded only to see that there is none.
type table struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Metadata   struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	ColumnDefinitions []struct {
		Name string `json:"name"`
	} `json:"columnDefinitions"`
	Rows []struct {
		Cells  []json.RawMessage `json:"cells"`
		Object json.RawMessage   `json:"object"`
	} `json:"rows"`
}

var reReadyOf = regexp.MustCompile(`^([0-9]{1,6})/([0-9]{1,6})$`)

// parseTable reads a Table. It refuses, whole, an answer that is not a Table
// of meta.k8s.io/v1, lacks a column it reads, has a row that carries its
// object, or a cell that is not of the type of its column. Of more than
// MaxWorkloads rows, or a list the API server would go on with, it keeps the
// first MaxWorkloads and says that there are more.
func parseTable(raw []byte, cols columns) (Workloads, error) {
	var tb table
	if err := json.Unmarshal(raw, &tb); err != nil || tb.Kind != "Table" || tb.APIVersion != "meta.k8s.io/v1" {
		return Workloads{}, errNotTable
	}
	more := tb.Metadata.Continue != "" || len(tb.Rows) > MaxWorkloads
	if len(tb.Rows) > MaxWorkloads {
		tb.Rows = tb.Rows[:MaxWorkloads]
	}
	at := map[string]int{}
	for i, c := range tb.ColumnDefinitions {
		at[c.Name] = i
	}
	need := []string{"Name", cols.ready, cols.images}
	if cols.desired != "" {
		need = append(need, cols.desired)
	}
	for _, n := range need {
		if _, ok := at[n]; !ok {
			return Workloads{}, errNotTable
		}
	}
	out := make([]Workload, 0, len(tb.Rows))
	for _, r := range tb.Rows {
		if len(r.Object) > 0 && string(r.Object) != "null" {
			return Workloads{}, errNotTable
		}
		if len(r.Cells) != len(tb.ColumnDefinitions) {
			return Workloads{}, errNotTable
		}
		var w Workload
		if json.Unmarshal(r.Cells[at["Name"]], &w.Name) != nil {
			return Workloads{}, errNotTable
		}
		var images string
		if json.Unmarshal(r.Cells[at[cols.images]], &images) != nil {
			return Workloads{}, errNotTable
		}
		if images != "" {
			w.Images = strings.Split(images, ",")
		}
		var ok bool
		if cols.readyOfDesired {
			var s string
			m := (func() []string {
				if json.Unmarshal(r.Cells[at[cols.ready]], &s) != nil {
					return nil
				}
				return reReadyOf.FindStringSubmatch(s)
			})()
			if m == nil {
				return Workloads{}, errNotTable
			}
			w.Ready, _ = strconv.ParseInt(m[1], 10, 64)
			w.Desired, _ = strconv.ParseInt(m[2], 10, 64)
		} else {
			if w.Ready, ok = cellCount(r.Cells[at[cols.ready]]); !ok {
				return Workloads{}, errNotTable
			}
			if w.Desired, ok = cellCount(r.Cells[at[cols.desired]]); !ok {
				return Workloads{}, errNotTable
			}
		}
		out = append(out, w)
	}
	return Workloads{Items: out, More: more}, nil
}

// cellCount reads a cell that holds a whole number from 0 to maxCount.
func cellCount(cell json.RawMessage) (int64, bool) {
	var n json.Number
	if json.Unmarshal(cell, &n) != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || v < 0 || v > maxCount {
		return 0, false
	}
	return v, true
}

// controlPlanePod returns the name of the control plane component a static
// pod status is of. Talos names the status "kube-system/<pod name>", and the
// kubelet names a static pod "<name>-<node name>", with the node's own name:
// the id must be exactly that for one of ControlPlanePods. Anything else
// ("kube-apiserver-proxy-<node>", an owner's pod) is not a component, and
// without the node's name nothing is. The node name is never sent.
func controlPlanePod(id, node string) (string, bool) {
	if node == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(id, SystemNamespace+"/")
	if !ok {
		return "", false
	}
	for _, name := range ControlPlanePods {
		if rest == name+"-"+node {
			return name, true
		}
	}
	return "", false
}

// lineAtLeast114 says whether a Talos version tag is of line 1.14 or later,
// where Talos has the kubelet's status resource.
func lineAtLeast114(tag string) bool {
	line, ok := talosLine(tag)
	if !ok {
		return false
	}
	major, minor, _ := strings.Cut(line, ".")
	ma, err1 := strconv.Atoi(major)
	mi, err2 := strconv.Atoi(minor)
	return err1 == nil && err2 == nil && (ma > 1 || (ma == 1 && mi >= 14))
}

// imageFields are the images of a workload or a static pod: at most
// maxImages, and the flag "imagesCut" when there were more. That is said of
// the one object, not as a problem of a whole list.
func (b *builder) imageFields(kind string, images []string) []Field {
	var out []Field
	if len(images) > maxImages {
		images = images[:maxImages]
		out = append(out, flag("imagesCut", true))
	}
	for i, img := range images {
		out = append(out, b.formed(kind, "images["+strconv.Itoa(i)+"]", allowlist.FormatImage, img))
	}
	return out
}

func countField(path string, n int64) Field {
	return Field{Path: path, Value: Value{Kind: KindClear, Clear: strconv.FormatInt(min(max(n, 0), maxCount), 10)}}
}

func (b *builder) staticPod(addr, name string, s StaticPodStatus) {
	o := Object{Machine: addr, Kind: KindStaticPod, Name: Value{Kind: KindClear, Clear: name}}
	o.Fields = append(o.Fields, flag("ready", s.Ready))
	o.Fields = append(o.Fields, b.imageFields(KindStaticPod, s.Images)...)
	b.add(o)
}

func (b *builder) kubeletStatus(addr, image string) {
	b.add(Object{Machine: addr, Kind: KindKubeletStatus, Fields: []Field{b.formed(KindKubeletStatus, "image", allowlist.FormatImage, image)}})
}

func (b *builder) etcdStatus(addr string, s EtcdStatus) {
	o := Object{Machine: addr, Kind: KindEtcdStatus, Fields: []Field{
		countField("errors", int64(s.Errors)),
		flag("hasLeader", s.HasLeader),
		b.formed(KindEtcdStatus, "version", allowlist.FormatVersion, s.Version),
	}}
	// The member's id, as the etcd member object of the same member is
	// named: a number etcd draws, not the owner's text. Zero names no
	// member and is left out.
	if s.MemberID != 0 {
		o.Fields = append(o.Fields, Field{Path: "memberId", Value: Value{Kind: KindClear, Clear: strconv.FormatUint(s.MemberID, 16)}})
	}
	b.add(o)
}

// etcdMemberStatusPaths are the fields of etcd's status that an older hub
// does not take.
var etcdMemberStatusPaths = map[string]bool{"memberId": true, "errors": true, "hasLeader": true}

// WithoutEtcdMemberStatus is the snapshot with etcd's status holding its
// version alone: for a hub that does not take the rest.
func WithoutEtcdMemberStatus(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen, Problems: s.Problems}
	for _, o := range s.Objects {
		if o.Kind == KindEtcdStatus {
			var fields []Field
			for _, f := range o.Fields {
				if !etcdMemberStatusPaths[f.Path] {
					fields = append(fields, f)
				}
			}
			o.Fields = fields
		}
		out.Objects = append(out.Objects, o)
	}
	return out
}

func (b *builder) workload(kind string, w Workload) {
	o := Object{Kind: kind, Name: b.formed(kind, "name", allowlist.FormatName, w.Name).Value}
	o.Fields = append(o.Fields,
		countField("desired", w.Desired),
		countField("ready", w.Ready),
	)
	o.Fields = append(o.Fields, b.imageFields(kind, w.Images)...)
	b.add(o)
}

// components reads the control plane's static pods, etcd's version and the
// kubelet's image of one machine. Called within the machine's deadline.
func (b *builder) components(ctx context.Context, r TalosReader, t target, tag string) {
	if t.controlPlane {
		if pods, err := r.StaticPodStatuses(ctx, t.addr); err != nil {
			b.problem(t.addr, KindStaticPod, err)
		} else {
			seen := map[string]bool{}
			for _, p := range pods {
				name, ok := controlPlanePod(p.ID, t.name)
				if !ok || seen[name] {
					continue
				}
				seen[name] = true
				b.staticPod(t.addr, name, p)
			}
		}
		if st, err := r.EtcdStatus(ctx, t.addr); err != nil {
			b.problem(t.addr, KindEtcdStatus, err)
		} else {
			b.etcdStatus(t.addr, st)
		}
	}
	// Talos 1.13 has no status of the kubelet: its image is in the
	// configuration, which the snapshot carries already. A machine whose
	// line is not known is asked all the same: a failure is then named,
	// never a part dropped without a word.
	if _, known := talosLine(tag); !known || lineAtLeast114(tag) {
		if img, err := r.KubeletImage(ctx, t.addr); err != nil {
			b.problem(t.addr, KindKubeletStatus, err)
		} else {
			b.kubeletStatus(t.addr, img)
		}
	}
}

// workloads reads the Deployments and DaemonSets of kube-system once per
// pass. A list that cannot be read is a problem of the cluster as a whole:
// "permission-denied" when the Role that allows it is not there (an agent
// attached before it was in the inventory). A list of more than
// MaxWorkloads sends its first MaxWorkloads and the problem "too-many".
func (b *builder) workloads(ctx context.Context, k SystemWorkloads, timeout time.Duration) {
	for _, l := range []struct {
		kind string
		read func(context.Context) (Workloads, error)
	}{{KindDeployment, k.Deployments}, {KindDaemonSet, k.DaemonSets}} {
		lctx, cancel := context.WithTimeout(ctx, timeout)
		list, err := l.read(lctx)
		cancel()
		switch {
		case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
			b.limit("", l.kind, ProblemDenied)
			continue
		case err != nil:
			b.limit("", l.kind, ProblemRead)
			continue
		}
		if list.More {
			b.limit("", l.kind, ProblemTooMany)
		}
		seen := map[string]bool{}
		for _, w := range list.Items {
			if seen[w.Name] {
				continue
			}
			seen[w.Name] = true
			b.workload(l.kind, w)
		}
	}
}

// componentKinds are the kinds of objects and problems that only a hub that
// takes components is sent.
var componentKinds = map[string]bool{
	KindStaticPod: true, KindKubeletStatus: true, KindEtcdStatus: true, KindDeployment: true, KindDaemonSet: true,
}

// IsComponentKind says whether a kind is one of the system components.
func IsComponentKind(kind string) bool { return componentKinds[kind] }

// WithoutComponents returns the snapshot without the objects and problems
// of the system components: what a hub that does not take them is sent.
func WithoutComponents(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen}
	for _, o := range s.Objects {
		if !componentKinds[o.Kind] {
			out.Objects = append(out.Objects, o)
		}
	}
	for _, p := range s.Problems {
		if !componentKinds[p.What] {
			out.Problems = append(out.Problems, p)
		}
	}
	return out
}
