package apiserver

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// The system components of a cluster are derived here from its published
// snapshot: the control plane's static pods, etcd and the kubelet from what
// Talos reports, the Deployments and DaemonSets of kube-system from the
// Tables the agent read. Every value used passed the link's check; a value
// in clear is used as it is, an image only in the form of one, and a name
// that came as a digest is shown by its digest.

// controlPlanePods are the static pods of the control plane, in the order
// shown.
var controlPlanePods = []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"}

// componentKinds are the kinds of the snapshot that only the components
// are made of; their problems are not of the cluster's health.
var componentKinds = map[string]bool{
	content.KindStaticPod: true, content.KindKubeletStatus: true, content.KindEtcdStatus: true,
	content.KindDeployment: true, content.KindDaemonSet: true,
}

// maxImagesShown is the most images of one component shown.
const maxImagesShown = 8

// maxWorkloadsShown is the most workloads of kube-system shown: the agent
// reads at most 256 Deployments and 256 DaemonSets. An agent that sends
// more is not believed beyond that.
const maxWorkloadsShown = 512

// componentAcc gathers the values of one component.
type componentAcc struct {
	versions, images map[string]bool
	// cut says that an object of it had more images than were sent.
	cut bool
}

func newAcc() *componentAcc {
	return &componentAcc{versions: map[string]bool{}, images: map[string]bool{}}
}

// image adds an image in clear and the version its tag gives.
func (a *componentAcc) image(v *linkv1alpha1.ObservedValue) {
	img, ok := clearOf(v)
	if !ok || !allowlist.HasForm(allowlist.FormatImage, img) {
		return
	}
	a.images[img] = true
	if ver := componentVersion(v); ver != nil {
		a.versions[*ver] = true
	}
}

// componentVersion is the version an image's tag gives, as imageVersion
// reads it, or else the longest part of the tag before a "-" that has the
// form of a version: a tag such as "v1.35.9-1767794330-db497dd" gives
// "v1.35.9". Only for what is shown of a component; a version the hub
// acts on is read whole (imageVersion).
func componentVersion(v *linkv1alpha1.ObservedValue) *string {
	if ver := imageVersion(v); ver != nil {
		return ver
	}
	image, ok := clearOf(v)
	if !ok {
		return nil
	}
	image, _, _ = strings.Cut(image, "@")
	i := strings.LastIndexByte(image, ':')
	if i < 0 || strings.Contains(image[i:], "/") {
		return nil
	}
	tag := image[i+1:]
	for j := strings.LastIndexByte(tag, '-'); j > 0; j = strings.LastIndexByte(tag, '-') {
		tag = tag[:j]
		if allowlist.HasForm(allowlist.FormatVersion, tag) {
			return ptr(tag)
		}
	}
	return nil
}

// imagesOf adds the images of an object, and whether it had more than were
// sent.
func (a *componentAcc) imagesOf(o *linkv1alpha1.ObservedObject) {
	for _, f := range o.GetFields() {
		if isImagePath(f.GetPath()) {
			a.image(f.GetValue())
		}
	}
	if cut, _ := clearOf(fieldOf(o, "imagesCut")); cut == "true" {
		a.cut = true
	}
}

func sortedSet(m map[string]bool, most int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	if most > 0 && len(out) > most {
		out = out[:most]
	}
	return out
}

// stateOf says how a component stands from its counts. known is false when
// a machine answered and the read of the component on it failed. A
// component that wants none (a workload scaled to zero) is healthy.
func stateOf(ready, desired int32, known bool) server.HealthStatus {
	switch {
	case !known:
		return server.HealthStatusUnknown
	case ready >= desired:
		return server.HealthStatusHealthy
	case ready == 0:
		return server.HealthStatusUnhealthy
	}
	return server.HealthStatusDegraded
}

func (a *componentAcc) component(name string, kind server.ComponentKind, source server.ConditionSource, ready, desired int32, known bool) server.Component {
	return server.Component{Name: name, Kind: kind, Source: source, Versions: sortedSet(a.versions, 0), Images: sortedSet(a.images, maxImagesShown),
		MoreImages: a.cut || len(a.images) > maxImagesShown, Ready: ready, Desired: desired, State: stateOf(ready, desired, known)}
}

func isImagePath(p string) bool { return strings.HasPrefix(p, "images[") }

func count32(v *linkv1alpha1.ObservedValue) int32 {
	s, ok := clearOf(v)
	if !ok {
		return 0
	}
	var n int32
	for _, c := range []byte(s) {
		if c < '0' || c > '9' || n > 100_000_000 {
			return 0
		}
		n = n*10 + int32(c-'0')
	}
	return n
}

// talosParts are the kinds of problems of what Talos reports of the
// components, by the part of the API.
var talosParts = map[string]server.TalosComponentPart{
	content.KindStaticPod: server.StaticPods, content.KindEtcdStatus: server.EtcdStatus,
	content.KindKubeletStatus: server.KubeletStatus, content.KindService: server.Services,
}

// ComponentsOf derives the system components from a published snapshot and
// the machines derived from it (ObservationOf).
//
// What is wanted counts every member of the cluster: a control plane machine
// that did not answer is wanted and not ready, so its row reads 2 of 3. A
// machine that answered and whose read of a component failed makes that
// component unknown, and its part is named in talosNotRead.
func ComponentsOf(v View, machines []ObservedMachine) server.ClusterComponents {
	comps := []server.Component{}
	var controlPlanes, all []string
	kubeletFromConfig := map[string]*string{}
	isCP, read := map[string]bool{}, map[string]bool{}
	for _, m := range machines {
		all = append(all, m.UID)
		if m.Machine.Role == server.Controlplane {
			controlPlanes = append(controlPlanes, m.UID)
			isCP[m.UID] = true
		}
		if !m.Machine.LastSeenAt.IsZero() {
			read[m.UID] = true
			kubeletFromConfig[m.UID] = m.Machine.Versions.Kubelet
		}
	}

	// The parts whose read failed on a machine that answered.
	failed := map[string]bool{}
	serviceFailedCP := false // the services of a control plane machine: etcd's
	kube := server.KubernetesComponentsReadNotReported
	reported := false
	for _, p := range v.Problems {
		what := p.GetWhat()
		if componentKinds[what] {
			reported = true
		}
		// A list longer than the agent sends is not a part Talos did not
		// answer for.
		if _, ok := talosParts[what]; ok && read[p.GetMachine()] && p.GetCode() != "too-many" {
			switch {
			case what == content.KindService && isCP[p.GetMachine()]:
				failed[what], serviceFailedCP = true, true
			case what == content.KindService, what == content.KindKubeletStatus, isCP[p.GetMachine()]:
				failed[what] = true
			}
		}
	}

	pods := map[string]*componentAcc{}
	podReady := map[string]int32{}
	etcd, kubelet := newAcc(), newAcc()
	var etcdReady, kubeletReady int32
	kubeletStatus := map[string]bool{}
	type workload struct {
		obj  *linkv1alpha1.ObservedObject
		name string
	}
	var workloads []workload
	for _, o := range v.Objects {
		if componentKinds[o.GetKind()] {
			reported = true
		}
		switch o.GetKind() {
		case content.KindStaticPod:
			name, ok := clearOf(o.GetName())
			if !ok || !isCP[o.GetMachine()] {
				continue
			}
			if pods[name] == nil {
				pods[name] = newAcc()
			}
			pods[name].imagesOf(o)
			if r, _ := clearOf(fieldOf(o, "ready")); r == "true" {
				podReady[name]++
			}
		case content.KindEtcdStatus:
			if !isCP[o.GetMachine()] {
				continue
			}
			if ver, ok := clearOf(fieldOf(o, "version")); ok && allowlist.HasForm(allowlist.FormatVersion, ver) {
				etcd.versions[ver] = true
			}
		case content.KindKubeletStatus:
			if !read[o.GetMachine()] {
				continue
			}
			kubeletStatus[o.GetMachine()] = true
			kubelet.image(fieldOf(o, "image"))
		case content.KindService:
			id, _ := clearOf(o.GetName())
			running, _ := clearOf(fieldOf(o, "state"))
			healthy, _ := clearOf(fieldOf(o, "health.healthy"))
			up := running == "Running" && healthy == "true"
			switch {
			case id == "etcd" && isCP[o.GetMachine()] && up:
				etcdReady++
			case id == "kubelet" && up:
				kubeletReady++
			}
		case content.KindDeployment, content.KindDaemonSet:
			name, ok := clearOf(o.GetName())
			if !ok {
				d, isDigest := o.GetName().GetForm().(*linkv1alpha1.ObservedValue_Digest)
				if !isDigest {
					continue
				}
				name = "#" + hex.EncodeToString(d.Digest[:min(len(d.Digest), 8)])
			}
			workloads = append(workloads, workload{o, name})
		}
	}
	// On Talos 1.13 the kubelet's image is read from the configuration.
	for m, img := range kubeletFromConfig {
		if !kubeletStatus[m] && img != nil {
			kubelet.versions[*img] = true
		}
	}

	// The control plane's three rows stand whenever the agent reports
	// components and the cluster has control plane members: a pod that
	// was not seen anywhere is wanted and not ready.
	if reported && len(controlPlanes) > 0 {
		for _, name := range controlPlanePods {
			acc := pods[name]
			if acc == nil {
				acc = newAcc()
			}
			comps = append(comps, acc.component(name, server.StaticPod, server.Talos, podReady[name], int32(len(controlPlanes)), !failed[content.KindStaticPod]))
		}
	}
	if len(controlPlanes) > 0 {
		comps = append(comps, etcd.component("etcd", server.Service, server.Talos, etcdReady, int32(len(controlPlanes)), !serviceFailedCP))
	}
	if len(all) > 0 {
		comps = append(comps, kubelet.component("kubelet", server.Service, server.Talos, kubeletReady, int32(len(all)), !failed[content.KindService]))
	}

	slices.SortStableFunc(workloads, func(a, b workload) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.obj.GetKind(), b.obj.GetKind()))
	})
	if len(workloads) > maxWorkloadsShown {
		workloads = workloads[:maxWorkloadsShown]
	}
	for _, w := range workloads {
		acc := newAcc()
		acc.imagesOf(w.obj)
		kind := server.Deployment
		if w.obj.GetKind() == content.KindDaemonSet {
			kind = server.DaemonSet
		}
		comps = append(comps, acc.component(w.name, kind, server.Kubernetes,
			count32(fieldOf(w.obj, "ready")), count32(fieldOf(w.obj, "desired")), true))
	}

	// What kube-system's lists say: refused over failed over too many.
	if reported {
		kube = server.KubernetesComponentsReadRead
	}
	rank := map[server.KubernetesComponentsRead]int{server.KubernetesComponentsReadRead: 0, server.KubernetesComponentsReadTooMany: 1,
		server.KubernetesComponentsReadFailed: 2, server.KubernetesComponentsReadDenied: 3}
	for _, p := range v.Problems {
		if p.GetWhat() != content.KindDeployment && p.GetWhat() != content.KindDaemonSet {
			continue
		}
		next := server.KubernetesComponentsReadFailed
		switch p.GetCode() {
		case "permission-denied":
			next = server.KubernetesComponentsReadDenied
		case "too-many":
			next = server.KubernetesComponentsReadTooMany
		}
		if rank[next] > rank[kube] {
			kube = next
		}
	}

	notRead := []server.TalosComponentPart{}
	for what := range failed {
		notRead = append(notRead, talosParts[what])
	}
	slices.Sort(notRead)
	return server.ClusterComponents{Components: comps, Kubernetes: kube, TalosNotRead: notRead}
}

// GetClusterComponents reads the system components of a cluster.
func (s *Server) GetClusterComponents(ctx context.Context, req server.GetClusterComponentsRequestObject) (resp server.GetClusterComponentsResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !ok {
			resp = server.GetClusterComponents404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		doc, err := q.GetClusterComponents(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetClusterComponents200JSONResponse(server.ClusterComponents{
				ClusterId: req.ClusterId, Kubernetes: server.KubernetesComponentsReadNotReported, Components: []server.Component{}, TalosNotRead: []server.TalosComponentPart{},
			})
			return nil
		}
		if err != nil {
			return err
		}
		var c server.ClusterComponents
		if err := json.Unmarshal([]byte(doc.Doc), &c); err != nil {
			return fmt.Errorf("components of cluster %s: %w", req.ClusterId, err)
		}
		resp = server.GetClusterComponents200JSONResponse(c)
		return nil
	})
	return resp, err
}
