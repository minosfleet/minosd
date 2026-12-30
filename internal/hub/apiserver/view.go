package apiserver

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/talosline"
)

// What the API shows of a cluster is derived here from the snapshot its
// agent published on the link: machines and health, and the
// changes against the view before it. The snapshot's values passed the
// link's check (internal/link/content); a value is used in clear only when
// the agent sent it in clear, and a digest only ever stands for "the same"
// or "not the same".
//
// A machine is identified by the address it was read at: the agent reads a
// member at its node IP, the address Kubernetes shows as the node's
// InternalIP, when Talos gives one. That address stands first in the
// machine's addresses, and the machine's id is derived from it. Its host
// name leaves the cluster in clear only when it has the strict form of a
// DNS name, and as a digest otherwise (and from an agent that sends every
// host name as a digest): the API's "hostname" holds the clear name, or
// that address when there is none.

// View is a published snapshot, as the link hands it over.
type View struct {
	Objects  []*linkv1alpha1.ObservedObject
	Problems []*linkv1alpha1.Problem
	// Compared says that Previous is the view this one replaces and that
	// both carry digests of one key generation. Without it nothing is held
	// against anything, and no change is recorded.
	Compared bool
	Previous []*linkv1alpha1.ObservedObject
}

// stages are the stages of a machine the API knows, by the word Talos
// reports.
var stages = map[string]server.MachineStage{
	"booting": server.MachineStageBooting, "installing": server.MachineStageInstalling, "maintenance": server.MachineStageMaintenance,
	"rebooting": server.MachineStageRebooting, "resetting": server.MachineStageResetting, "running": server.MachineStageRunning,
	"upgrading": server.MachineStageUpgrading,
}

func clearOf(v *linkv1alpha1.ObservedValue) (string, bool) {
	c, ok := v.GetForm().(*linkv1alpha1.ObservedValue_Clear)
	if !ok {
		return "", false
	}
	return c.Clear, true
}

// hostnameOf returns the host name of a member or an etcd member when it
// came in clear. The link's check let it in only in the form of a host
// name; it is held to that form here again, so that a view never names a
// machine by other text.
func hostnameOf(o *linkv1alpha1.ObservedObject) (string, bool) {
	name, ok := clearOf(fieldOf(o, "hostname"))
	if !ok || !allowlist.HasForm(allowlist.FormatHostname, name) {
		return "", false
	}
	return name, true
}

func fieldOf(o *linkv1alpha1.ObservedObject, path string) *linkv1alpha1.ObservedValue {
	for _, f := range o.GetFields() {
		if f.GetPath() == path {
			return f.GetValue()
		}
	}
	return nil
}

// Talos API access from Kubernetes, which the agent's credential comes
// from: a field of the legacy document, and Talos 1.14's own document.
const (
	talosAccessField    = "machine.features.kubernetesTalosAPIAccess.enabled"
	talosAccessDocument = "KubeTalosAPIAccessConfig"
)

// The documents of a machine configuration that name the image of the
// kubelet and of the API server on Talos 1.14, each in its field "image".
const (
	kubeletDocument   = "KubeletConfig"
	apiServerDocument = "KubeAPIServerConfig"
)

// imageOf returns the image a machine's configuration names: the field
// "image" of the document that holds it on Talos 1.14 when the machine has
// that document, and the field of the legacy document otherwise, where
// Talos 1.13 holds it.
func imageOf(document, legacy *linkv1alpha1.ObservedObject, legacyPath string) *linkv1alpha1.ObservedValue {
	if v := fieldOf(document, "image"); v != nil {
		return v
	}
	return fieldOf(legacy, legacyPath)
}

// addVersion adds v to the versions vs, once, kept in version order.
func addVersion(vs []string, v string) []string {
	if slices.Contains(vs, v) {
		return vs
	}
	vs = append(vs, v)
	slices.SortFunc(vs, semver.Compare)
	return vs
}

// maxServicesNamed is the most services one condition's message names.
const maxServicesNamed = 8

// servicesNotHealthy names the services of a machine that are not running
// and healthy, as their states were reported: one that has stopped short of
// running, or one running whose health check failed. A service that
// finished or was skipped, or whose health is not known, is not named, nor
// one whose name came as a digest. Nil when none is named.
func servicesNotHealthy(services []*linkv1alpha1.ObservedObject) *string {
	var names []string
	for _, s := range services {
		id, ok := clearOf(s.GetName())
		if !ok {
			continue
		}
		state, _ := clearOf(fieldOf(s, "state"))
		healthy, _ := clearOf(fieldOf(s, "health.healthy"))
		unknown, _ := clearOf(fieldOf(s, "health.unknown"))
		switch state {
		case "Running":
			if unknown == "true" || healthy != "false" {
				continue
			}
		case "Finished", "Skipped", "":
			continue
		}
		names = append(names, id)
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	more := ""
	if len(names) > maxServicesNamed {
		more = fmt.Sprintf(" and %d more", len(names)-maxServicesNamed)
		names = names[:maxServicesNamed]
	}
	return ptr("not running and healthy: " + strings.Join(names, ", ") + more)
}

// imageVersion returns the tag of an image reference when it has the form
// of a version: what runs is named by the tag of its image.
func imageVersion(v *linkv1alpha1.ObservedValue) *string {
	image, ok := clearOf(v)
	if !ok {
		return nil
	}
	image, _, _ = strings.Cut(image, "@")
	i := strings.LastIndexByte(image, ':')
	if i < 0 || strings.Contains(image[i:], "/") || !allowlist.HasForm(allowlist.FormatVersion, image[i+1:]) {
		return nil
	}
	return ptr(image[i+1:])
}

// valueKey is a value as something to compare: equal keys are equal
// values. ok is false for a withheld value, which compares with nothing.
func valueKey(v *linkv1alpha1.ObservedValue) (string, bool) {
	switch f := v.GetForm().(type) {
	case *linkv1alpha1.ObservedValue_Clear:
		return "c" + f.Clear, true
	case *linkv1alpha1.ObservedValue_Digest:
		return "d" + string(f.Digest), true
	}
	return "", false
}

// apiValue is a value in the form of the API; nil for one that is absent or
// withheld. The document of the value is written here and not by the
// encoder of the generated types, which costs kilobytes a value: a view
// holds tens of thousands. A test holds the two forms together.
func apiValue(v *linkv1alpha1.ObservedValue) *server.ObservedValue {
	var doc []byte
	switch f := v.GetForm().(type) {
	case *linkv1alpha1.ObservedValue_Clear:
		text, err := json.Marshal(f.Clear)
		if err != nil {
			return nil
		}
		// Plain appends, no size arithmetic: the link bounds a clear value
		// (allowlist.MaxClear) and append grows the slice itself.
		doc = append([]byte(`{"kind":"clear","text":`), text...)
		doc = append(doc, '}')
	case *linkv1alpha1.ObservedValue_Digest:
		doc = make([]byte, 0, 64+2*len(f.Digest))
		doc = append(doc, `{"digest":{"algorithm":"hmac-sha256","hex":"`...)
		doc = hex.AppendEncode(doc, f.Digest)
		doc = append(doc, `"},"kind":"digest"}`...)
	default:
		return nil
	}
	var out server.ObservedValue
	if out.UnmarshalJSON(doc) != nil {
		return nil
	}
	return &out
}

// configPath names a field of a configuration document for the API: the
// path itself in the legacy document, and behind the kind and the name of
// its document otherwise. ok is false for an object that is no document.
func configPath(o *linkv1alpha1.ObservedObject, path string) (string, bool) {
	kind, ok := strings.CutPrefix(o.GetKind(), content.ConfigKindPrefix)
	switch {
	case !ok:
		return "", false
	case kind == allowlist.LegacyKind:
		return path, true
	}
	switch n := o.GetName().GetForm().(type) {
	case *linkv1alpha1.ObservedValue_Clear:
		kind += "[" + n.Clear + "]"
	case *linkv1alpha1.ObservedValue_Digest:
		kind += "[#" + hex.EncodeToString(n.Digest[:min(len(n.Digest), 8)]) + "]"
	}
	return kind + "." + path, true
}

// What a view holds, held before anything is derived from a snapshot. The
// work and the memory of the derivation grow with the fields of the
// snapshot and with nothing else, and these bounds are what both are
// measured against: the hub's chart gives it 256 MiB by default, and the
// worst snapshot inside the bounds, with a view of the same size to be held
// against, must leave more than half of that free
// (docs/adr/0039-snapshot-commits.md; TestTheWorstViewFitsTheHub). The
// first users run 10 to 200 machines, and the configuration Talos generates
// has about 90 fields a machine.
const (
	// MaxViewMachines is the most machines of one view.
	MaxViewMachines = 256
	// MaxViewFields is the most fields of configuration documents of one
	// view, over all its machines: 250 a machine at 200 machines.
	MaxViewFields = 50_000
	// MaxViewPaths is the most distinct paths of configuration among them.
	// The lists of a Talos line hold under a thousand; positions in lists
	// and keys of maps multiply them.
	MaxViewPaths = 10_000
)

// ErrViewTooLarge is wrapped by the refusal of a snapshot that holds more
// than a view does. It also wraps ErrReportRefused.
var ErrViewTooLarge = fmt.Errorf("%w: larger than a view", ErrReportRefused)

func tooLarge(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrViewTooLarge}, args...)...)
}

// configField is one field of a machine's configuration: the number of its
// path and its value.
type configField struct {
	path  int32
	value *linkv1alpha1.ObservedValue
}

// paths numbers the API paths of configuration fields, so that the work on
// them is on numbers.
type paths struct {
	number map[string]int32
	name   []string
}

func (p *paths) of(name string) int32 {
	if n, ok := p.number[name]; ok {
		return n
	}
	n := int32(len(p.name))
	p.number[name] = n
	p.name = append(p.name, name)
	return n
}

// configOf returns, per machine, the fields of its configuration. It is an
// error when they are more than a view holds, in number or in distinct
// paths, and when ctx ends.
func configOf(ctx context.Context, objects []*linkv1alpha1.ObservedObject, p *paths) (map[string][]configField, error) {
	out := map[string][]configField{}
	fields := 0
	for _, o := range objects {
		if !strings.HasPrefix(o.GetKind(), content.ConfigKindPrefix) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if fields += len(o.GetFields()); fields > MaxViewFields {
			return nil, tooLarge("more than %d fields of configuration", MaxViewFields)
		}
		of := slices.Grow(out[o.GetMachine()], len(o.GetFields()))
		for _, f := range o.GetFields() {
			path, ok := configPath(o, f.GetPath())
			if !ok || len(path) > maxPathBytes {
				continue
			}
			of = append(of, configField{p.of(path), f.GetValue()})
		}
		out[o.GetMachine()] = of
		if len(p.name) > MaxViewPaths {
			return nil, tooLarge("more than %d distinct paths of configuration", MaxViewPaths)
		}
	}
	return out, nil
}

// ObservationOf derives what the API shows of the cluster from a published
// snapshot. The work is proportional to the number of fields of the
// snapshot. It is an error that wraps ErrViewTooLarge when the snapshot
// holds more than a view does, which is decided before anything is
// derived, and the context's error when ctx ends. notes says, in words
// that hold no value of the cluster, what was left out because a bound of
// what is shown was reached.
func ObservationOf(ctx context.Context, clusterID string, v View, now time.Time) (o Observation, notes []string, err error) {
	type machine struct {
		addr, id               string
		member, status, legacy *linkv1alpha1.ObservedObject
		// kubelet and apiServer are the documents in which Talos 1.14 holds
		// the two images; on Talos 1.13 they are fields of the legacy one.
		kubelet, apiServer *linkv1alpha1.ObservedObject
		// kubeletStatus is the image the running kubelet reports (Talos
		// 1.14 and later), outside the configuration.
		kubeletStatus *linkv1alpha1.ObservedObject
		version       *linkv1alpha1.ObservedObject
		// etcdStatus is what the machine's etcd says about itself, and
		// etcdService is Talos's etcd service on it.
		etcdStatus, etcdService *linkv1alpha1.ObservedObject
		// services are Talos's services on it, etcd's among them.
		services []*linkv1alpha1.ObservedObject
		// read says that something of the machine itself was read in this
		// pass: more than its line in the member list.
		read bool
		// accessDoc says that the machine's configuration holds Talos 1.14's
		// document of Talos API access from Kubernetes.
		accessDoc bool
	}
	byAddr := map[string]*machine{}
	var order []*machine
	etcd := map[string]server.EtcdMember{}
	for _, obj := range v.Objects {
		if obj.GetMachine() == "" {
			continue // of the cluster as a whole: a workload of kube-system
		}
		if obj.GetKind() == content.KindDrainHold || obj.GetKind() == content.KindPinnedPod {
			continue // a pod held or pinned on a machine: read by HoldsOf or PinnedOf, never a machine of its own
		}
		m := byAddr[obj.GetMachine()]
		if m == nil {
			if len(order) == MaxViewMachines {
				return Observation{}, nil, tooLarge("more than %d machines", MaxViewMachines)
			}
			m = &machine{addr: obj.GetMachine(), id: MachineID(clusterID, obj.GetMachine())}
			byAddr[m.addr] = m
			order = append(order, m)
		}
		if obj.GetKind() != content.KindMember {
			m.read = true
		}
		switch obj.GetKind() {
		case content.KindMember:
			m.member = obj
		case content.KindVersion:
			m.version = obj
		case content.KindMachineStatus:
			m.status = obj
		case content.ConfigKindPrefix + allowlist.LegacyKind:
			m.legacy = obj
		case content.ConfigKindPrefix + kubeletDocument:
			m.kubelet = obj
		case content.ConfigKindPrefix + apiServerDocument:
			m.apiServer = obj
		case content.ConfigKindPrefix + talosAccessDocument:
			m.accessDoc = true
		case content.KindKubeletStatus:
			m.kubeletStatus = obj
		case content.KindEtcdStatus:
			m.etcdStatus = obj
		case content.KindService:
			m.services = append(m.services, obj)
			if id, _ := clearOf(obj.GetName()); id == "etcd" {
				m.etcdService = obj
			}
		case content.KindEtcdMember:
			if id, ok := clearOf(obj.GetName()); ok {
				learner, _ := clearOf(fieldOf(obj, "learner"))
				// A member is shown by its host name when that came in
				// clear, and by its id when it came as a digest.
				name, ok := hostnameOf(obj)
				if !ok {
					name = id
				}
				etcd[id] = server.EtcdMember{MemberId: id, Name: name, Learner: learner == "true", PeerUrls: []string{}}
			}
		}
	}
	p := &paths{number: map[string]int32{}}
	config, err := configOf(ctx, v.Objects, p)
	if err != nil {
		return Observation{}, nil, err
	}
	var before map[string][]configField
	if v.Compared {
		if before, err = configOf(ctx, v.Previous, p); err != nil {
			return Observation{}, nil, err
		}
	}
	slices.SortFunc(order, func(a, b *machine) int { return cmp.Compare(a.addr, b.addr) })

	ready := 0
	// The control planes whose configuration was read, and of them those
	// that let pods of the cluster reach the Talos API: the feature the
	// agent's credential comes from.
	accessRead, accessOn := 0, 0
	o.Health.Conditions, o.Health.EtcdMembers = []server.HealthCondition{}, []server.EtcdMember{}
	for _, m := range order {
		am := server.Machine{Hostname: m.addr, Addresses: []string{}, Role: server.Worker, Stage: server.MachineStageUnknown,
			Versions: server.MachineVersions{Extensions: []server.MachineExtension{}}}
		if name, ok := hostnameOf(m.member); ok {
			am.Hostname = name
		}
		// A machine of which nothing was read in this pass was not seen:
		// the time is left unset, and the one before it stays.
		if m.read {
			am.LastSeenAt = now
		}
		for _, f := range m.member.GetFields() {
			if a, ok := clearOf(f.GetValue()); ok && strings.HasPrefix(f.GetPath(), "addresses[") {
				am.Addresses = append(am.Addresses, a)
			}
		}
		// The address the machine is named by comes first; the others keep
		// the order the member listed them in.
		if i := slices.Index(am.Addresses, m.addr); i > 0 {
			am.Addresses = slices.Insert(slices.Delete(am.Addresses, i, i+1), 0, m.addr)
		} else if i < 0 {
			am.Addresses = slices.Insert(am.Addresses, 0, m.addr)
		}
		machineType, _ := clearOf(fieldOf(m.legacy, "machine.type"))
		if cp, _ := clearOf(fieldOf(m.member, "controlPlane")); cp == "true" || (m.member == nil && (machineType == "controlplane" || machineType == "init")) {
			am.Role = server.Controlplane
		}
		if am.Role == server.Controlplane && m.legacy != nil {
			accessRead++
			// On Talos 1.13 a field of the legacy document; on 1.14 its own
			// document, or still that field.
			if on, _ := clearOf(fieldOf(m.legacy, talosAccessField)); on == "true" || m.accessDoc {
				accessOn++
			}
		}
		if stage, ok := clearOf(fieldOf(m.status, "stage")); ok {
			if known, ok := stages[strings.ToLower(stage)]; ok {
				am.Stage = known
			}
		}
		isReady, _ := clearOf(fieldOf(m.status, "ready"))
		am.Ready = isReady == "true"
		am.Versions.Talos, _ = clearOf(fieldOf(m.version, "tag"))
		// The kernel's release and the boot time, as the link's check let
		// them in; held to their forms again, as host names are.
		if k, ok := clearOf(fieldOf(m.version, "kernel")); ok && allowlist.HasForm(allowlist.FormatKernel, k) {
			am.Versions.Kernel = &k
		}
		if s, ok := clearOf(fieldOf(m.status, "bootTime")); ok {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 1e9 && n < 1e11 {
				at := time.Unix(n, 0).UTC()
				am.BootedAt = &at
			}
		}
		am.Versions.Kubelet = imageVersion(imageOf(m.kubelet, m.legacy, "machine.kubelet.image"))
		if _, ok := talosline.Of(am.Versions.Talos); ok && talosline.BeyondNewest(am.Versions.Talos) && m.legacy == nil && m.kubelet == nil {
			// A machine of a line newer than the newest supported one,
			// whose configuration the agent does not read: the version is
			// the tag of the image the running kubelet reports. On a
			// supported line a configuration that was not read leaves the
			// version unknown, as it always did.
			am.Versions.Kubelet = imageVersion(fieldOf(m.kubeletStatus, "image"))
		}
		if am.Versions.Kubelet != nil {
			o.KubernetesVersions = addVersion(o.KubernetesVersions, *am.Versions.Kubelet)
		}
		if am.Role == server.Controlplane {
			if kv := imageVersion(imageOf(m.apiServer, m.legacy, "cluster.apiServer.image")); kv != nil {
				if o.KubernetesVersion == "" {
					o.KubernetesVersion = *kv
				}
				o.KubernetesVersions = addVersion(o.KubernetesVersions, *kv)
			}
		}
		status := server.ConditionStatusUnknown
		switch {
		case m.status == nil:
		case am.Ready:
			status = server.ConditionStatusTrue
			ready++
		default:
			status = server.ConditionStatusFalse
		}
		o.Health.Conditions = append(o.Health.Conditions, server.HealthCondition{Type: "ready", Status: status, Source: server.Talos, MachineId: ptr(m.id)})
		for _, f := range m.status.GetFields() {
			if name, ok := clearOf(f.GetValue()); ok && strings.HasPrefix(f.GetPath(), "unmetConditions[") && strings.HasSuffix(f.GetPath(), ".name") {
				c := server.HealthCondition{Type: name, Status: server.ConditionStatusFalse, Source: server.Talos, MachineId: ptr(m.id)}
				// Talos's reason names the services, and leaves the cluster
				// as a digest; the services' own states name them again.
				if name == "services" {
					c.Message = servicesNotHealthy(m.services)
				}
				o.Health.Conditions = append(o.Health.Conditions, c)
			}
		}
		o.Machines = append(o.Machines, ObservedMachine{UID: m.addr, Machine: am})
	}
	problems := 0
	for _, pr := range v.Problems {
		// What could not be read of the system components is said with
		// them, not as the cluster's health.
		// Nor what could not be read of the budgets: the upgrade targets
		// say it as their budgets check.
		// Nor what could not be read of the volumes: the volumes check.
		if componentKinds[pr.GetWhat()] || pr.GetWhat() == content.WhatSettings || pr.GetWhat() == content.KindDrainHold || pr.GetWhat() == content.KindPinnedPod {
			continue
		}
		problems++
		// The codes by which the agent says that machines are left out of
		// its list: the workers it may not list, more than it sends, or a
		// discovery that misses machines. "read-failed" is a whole list with
		// a machine that does not say what it is, as one that is switched
		// off for good; an older agent says it of a list that misses
		// machines too, and it counts as whole.
		if pr.GetWhat() == content.KindMember && pr.GetMachine() == "" && (pr.GetCode() == "permission-denied" || pr.GetCode() == "too-many" || pr.GetCode() == "members-partial") {
			o.MachinesPartial = true
		}
		c := server.HealthCondition{Type: "observed", Status: server.ConditionStatusFalse, Source: server.Talos,
			Reason: ptr(pr.GetCode()), Message: ptr(pr.GetWhat())}
		if pr.GetMachine() != "" {
			c.MachineId = ptr(MachineID(clusterID, pr.GetMachine()))
		}
		o.Health.Conditions = append(o.Health.Conditions, c)
	}
	if len(o.Health.Conditions) > maxReportConditions {
		o.Health.Conditions = o.Health.Conditions[:maxReportConditions]
		notes = append(notes, "more health conditions than a view holds; the rest is left out")
	}
	// Each etcd member's machine and health come from the control plane
	// whose etcd names that member as its own. A member that no machine,
	// or more than one, names keeps neither: unknown. Its health is false
	// when that etcd reports errors or knows no leader, or when Talos's etcd
	// service on the machine is not running and healthy; true when none of
	// that; unknown when the service was not read.
	owners := map[string][]*machine{}
	for _, m := range order {
		if id, ok := clearOf(fieldOf(m.etcdStatus, "memberId")); ok {
			owners[id] = append(owners[id], m)
		}
	}
	for id, member := range etcd {
		if len(owners[id]) != 1 {
			continue
		}
		m := owners[id][0]
		member.MachineId = ptr(m.id)
		errs, errsRead := clearOf(fieldOf(m.etcdStatus, "errors"))
		leader, leaderRead := clearOf(fieldOf(m.etcdStatus, "hasLeader"))
		state, _ := clearOf(fieldOf(m.etcdService, "state"))
		healthy, _ := clearOf(fieldOf(m.etcdService, "health.healthy"))
		unknown, _ := clearOf(fieldOf(m.etcdService, "health.unknown"))
		switch {
		case !errsRead || !leaderRead:
		case errs != "0" || leader != "true":
			member.Healthy = ptr(false)
		// A service whose health check has not answered yet says nothing.
		case m.etcdService == nil || (state == "Running" && unknown == "true"):
		default:
			member.Healthy = ptr(state == "Running" && healthy == "true")
		}
		etcd[id] = member
	}
	// By name, as talosctl lists the machines; a member shown by its id
	// sorts among them by it.
	ids := make([]string, 0, len(etcd))
	for id := range etcd {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return cmp.Or(cmp.Compare(etcd[a].Name, etcd[b].Name), cmp.Compare(a, b)) })
	if len(ids) > maxReportEtcdMembers {
		ids = ids[:maxReportEtcdMembers]
		notes = append(notes, "more etcd members than a view holds; the rest is left out")
	}
	for _, id := range ids {
		o.Health.EtcdMembers = append(o.Health.EtcdMembers, etcd[id])
	}
	o.TalosAPIAccessOff = accessRead > 0 && accessOn == 0
	switch {
	case len(order) == 0:
		o.Health.Status = server.HealthStatusUnknown
	case ready == len(order) && problems == 0:
		o.Health.Status = server.HealthStatusHealthy
	case ready == 0:
		o.Health.Status = server.HealthStatusUnhealthy
	default:
		o.Health.Status = server.HealthStatusDegraded
	}

	notes = slices.Compact(notes)

	comps := ComponentsOf(v, o.Machines)
	o.Components = &comps
	addrs := make([]string, 0, len(order))
	for _, m := range order {
		addrs = append(addrs, m.addr)
	}
	holds := HoldsOf(clusterID, v, addrs)
	o.Holds = &holds
	pinned := PinnedOf(clusterID, v, addrs)
	o.Pinned = &pinned
	set := SettingsOf(clusterID, v, o.Machines)
	o.Settings = &set
	facts := RewriteFactsOf(clusterID, v)
	o.Rewrite = &facts

	// Changes: only against a view of the same key generation, and only of
	// machines that are in both.
	if v.Compared {
	changes:
		for _, m := range order {
			// A machine whose configuration was not read in this pass says
			// nothing of what changed on it.
			was, both := before[m.addr]
			if !both || len(config[m.addr]) == 0 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return Observation{}, nil, err
			}
			old := make(map[int32]*linkv1alpha1.ObservedValue, len(was))
			for _, f := range was {
				old[f.path] = f.value
			}
			// What changed on the machine, by path; the values are put into
			// the form of the API only for the changes that are recorded.
			type changedField struct {
				path    int32
				was, is *linkv1alpha1.ObservedValue
			}
			var changed []changedField
			change := func(path int32, was, is *linkv1alpha1.ObservedValue) {
				wasKey, wasOK := valueKey(was)
				isKey, isOK := valueKey(is)
				// A withheld value on either side says nothing.
				if (was != nil && !wasOK) || (is != nil && !isOK) || (was != nil && is != nil && wasKey == isKey) {
					return
				}
				changed = append(changed, changedField{path, was, is})
			}
			for _, f := range config[m.addr] {
				change(f.path, old[f.path], f.value)
				delete(old, f.path)
			}
			for path, value := range old {
				change(path, value, nil)
			}
			slices.SortFunc(changed, func(a, b changedField) int { return cmp.Compare(p.name[a.path], p.name[b.path]) })
			for _, c := range changed {
				if len(o.Changes) == MaxReportChanges {
					notes = append(notes, "more changes than one snapshot records; the rest is left out")
					break changes
				}
				ch := server.Change{Path: p.name[c.path], ObservedAt: now, MachineId: ptr(m.id), Kind: server.Modified}
				switch {
				case c.was == nil:
					ch.Kind, ch.After = server.Added, apiValue(c.is)
				case c.is == nil:
					ch.Kind, ch.Before = server.Removed, apiValue(c.was)
				default:
					ch.Before, ch.After = apiValue(c.was), apiValue(c.is)
				}
				o.Changes = append(o.Changes, ch)
			}
		}
	}
	return o, notes, nil
}

// CheckObservation holds a report against the rules of report.go. An error
// wraps ErrReportRefused, and ErrViewTooLarge as well when the report is
// refused for its size alone. It reads no store and may take as long as
// the report is large: it is not for a transaction.
func CheckObservation(o Observation) error { return checkObservation(o) }

// WriteObservation writes what the API shows of the cluster, with q, in the
// transaction of the caller, and returns the events to announce when that
// transaction is committed. The caller has checked the observation
// (CheckObservation).
func WriteObservation(ctx context.Context, q store.Queries, clusterID string, o Observation, now time.Time) (*events.Batch, error) {
	var batch events.Batch
	if err := writeObservation(ctx, q, &batch, clusterID, o, now); err != nil {
		return nil, fmt.Errorf("the view of cluster %s: %w", clusterID, err)
	}
	return &batch, nil
}
