package upgrade

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// A fake machine configuration is "field=value" lines, sorted: the five
// image fields and a stand-in for everything else.

func encodeCfg(m map[string]string) []byte {
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		lines = append(lines, k+"="+m[k])
	}
	return []byte(strings.Join(lines, "\n"))
}

func decodeCfg(raw []byte) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			out[k] = v
		}
	}
	return out
}

// kfake is a machine's configuration and what it does with it.
type kfake struct {
	active, stored map[string]string // stored nil: none since the boot
	version        uint64
	// A try pending: the configuration before it and when Talos takes it
	// back.
	prev       map[string]string
	rollbackAt time.Time
	heartbeat  time.Time
	// The Node keeps saying nodeVersion whatever the kubelet runs.
	staleNode   bool
	nodeVersion string
	// The kubelet's Ready never gets a new heartbeat.
	noHeartbeat bool
	// The Node of a kubelet that runs notReadyOn says Ready false, with
	// its version and a new heartbeat.
	notReadyOn string
	// What the machine does.
	applyRefused bool // Talos refuses every try
	locked       int  // this many applies answer locked
	tryLost      bool // the try takes and its answer is lost
	confirmLost  bool // the confirmation keeps and its answer is lost
	// An apply without try is refused; with endsTimer, as on Talos 1.13
	// and 1.14.0, the refusal also ends a pending try's timer.
	keepRefused bool
	endsTimer   bool
	// stuck are fields whose pod does not move to what the configuration
	// names.
	stuck map[string]bool
}

// run makes the machine run what its active configuration names.
func (k *kfake) run(m *fm, now time.Time) {
	if !k.stuck["apiServer"] && k.active["apiServer"] != "" {
		m.apiserver = k.active["apiServer"]
	}
	if !k.stuck["controllerManager"] && k.active["controllerManager"] != "" {
		m.cm = k.active["controllerManager"]
	}
	if !k.stuck["scheduler"] && k.active["scheduler"] != "" {
		m.sched = k.active["scheduler"]
	}
	if !k.stuck["kubelet"] && m.kubelet != k.active["kubelet"] {
		m.kubelet = k.active["kubelet"]
		if !k.noHeartbeat {
			// A kubelet that starts says a heartbeat newer than any
			// before, also when two start at one instant of the fake
			// clock (a rollback, then a try).
			if k.heartbeat.Before(now) {
				k.heartbeat = now
			}
			k.heartbeat = k.heartbeat.Add(time.Second)
		}
	}
}

// tick takes a pending try back when its window ended.
func (k *kfake) tick(m *fm, now time.Time) {
	if k.prev != nil && !now.Before(k.rollbackAt) {
		k.active, k.prev = k.prev, nil
		k.version++
		k.run(m, now)
	}
}

// newKubeCluster is a cluster running Kubernetes k8s on Talos 1.14.6.
func newKubeCluster(cps, workers int, k8s string) *cluster {
	c := newCluster(cps, workers)
	for _, m := range c.machines {
		m.version = "v1.14.6"
		cfg := map[string]string{"kubelet": "ghcr.io/siderolabs/kubelet:" + k8s, "other": "x"}
		if m.cp {
			cfg["apiServer"] = "registry.k8s.io/kube-apiserver:" + k8s
			cfg["controllerManager"] = "registry.k8s.io/kube-controller-manager:" + k8s
			cfg["scheduler"] = "registry.k8s.io/kube-scheduler:" + k8s
			cfg["kubeProxy"] = "registry.k8s.io/kube-proxy:" + k8s
		}
		m.kc = &kfake{active: cfg, stored: maps.Clone(cfg), version: 2}
		m.kc.run(m, c.clock)
		m.kc.heartbeat = c.clock.Add(-time.Minute)
	}
	return c
}

// fc is the fake Configs.
type fc struct{ c *cluster }

func (f fc) Close() error { return nil }

func (f fc) Active(_ context.Context, node string) ([]byte, error) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	m := f.c.m(node)
	m.kc.tick(m, f.c.clock)
	return encodeCfg(m.kc.active), nil
}

func (f fc) Stored(_ context.Context, node string) ([]byte, bool, error) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	m := f.c.m(node)
	m.kc.tick(m, f.c.clock)
	if m.kc.stored == nil {
		return nil, false, nil
	}
	return encodeCfg(m.kc.stored), true, nil
}

func (f fc) ActiveVersion(_ context.Context, node string) (uint64, error) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	m := f.c.m(node)
	m.kc.tick(m, f.c.clock)
	return m.kc.version, nil
}

func (f fc) Apply(_ context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	m := f.c.m(node)
	k := m.kc
	k.tick(m, f.c.clock)
	sent := decodeCfg(cfg)
	if try {
		changed := ""
		for _, key := range slices.Sorted(maps.Keys(sent)) {
			if sent[key] != k.active[key] {
				changed = key
			}
		}
		f.c.write("try %s %s %s", node, changed, sent[changed])
	} else {
		f.c.write("keep %s", node)
	}
	if k.locked > 0 {
		k.locked--
		return ErrConfigLocked
	}
	if try {
		if k.applyRefused {
			return errFake
		}
		k.prev, k.active, k.rollbackAt = k.active, sent, f.c.clock.Add(window)
		k.version++
		k.run(m, f.c.clock)
		if k.tryLost {
			return errFake
		}
		return nil
	}
	if k.keepRefused {
		if k.endsTimer {
			k.prev = nil
		}
		return errFake
	}
	k.active, k.stored, k.prev = sent, maps.Clone(sent), nil
	k.version++
	k.run(m, f.c.clock)
	if k.confirmLost {
		return errFake
	}
	return nil
}

// fi is the fake Images.
type fi struct{}

func (fi) Image(raw []byte, field string) (string, error) { return decodeCfg(raw)[field], nil }

func (fi) Build(raw []byte, field, image string) ([]byte, error) {
	d := decodeCfg(raw)
	if d["noBuild"] == field {
		return nil, errFake
	}
	d[field] = image
	return encodeCfg(d), nil
}

func (fi) Same(a, b []byte) bool { return string(a) == string(b) }

func (fi) ProxyOn(raw []byte) (bool, error) { return decodeCfg(raw)["proxyDisabled"] == "", nil }

// kubeEngine is an engine on the fake cluster with its Configs and
// Images.
func kubeEngine(t *testing.T, c *cluster, own string, edit ...func(*Config)) *Engine {
	t.Helper()
	return engine(t, c, own, append([]func(*Config){func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return fc{c}, nil }
		cfg.Images = fi{}
		cfg.Manifests = fms{c}
		cfg.KubeImages = fki{c}
	}}, edit...)...)
}

// fki is the fake ImageChecker: it records each image checked and answers
// the cluster's word for it.
type fki struct{ c *cluster }

func (f fki) Check(ctx context.Context, image string) (string, Reason) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.images = append(f.c.images, image)
	bound := time.Duration(0)
	if dl, ok := ctx.Deadline(); ok {
		bound = time.Until(dl)
	}
	f.c.imageBounds = append(f.c.imageBounds, bound)
	if f.c.imageDown > 0 {
		f.c.imageDown--
		return "", ReasonImageRegistry
	}
	if w := f.c.imageWords[image]; w != "" {
		return "", w
	}
	return "sha256:" + strings.Repeat("a", 64), ""
}

func kreq(to string) Request {
	return Request{Kind: KindKubernetes, ToVersion: to}
}

// tries are the fields tried, "<addr> <field>", in order.
func (c *cluster) tries() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, w := range c.writes {
		if f := strings.Fields(w); len(f) >= 3 && f[0] == "try" {
			out = append(out, f[1]+" "+f[2])
		}
	}
	return out
}

// fms is the fake Manifests: it records each pre-check and sync, and
// answers the cluster's words.
type fms struct{ c *cluster }

func (f fms) Check(ctx context.Context, p PreCheck) ([]Finding, Reason) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.checks = append(f.c.checks, fmt.Sprintf("%s->%s %d+%d", p.From, p.To, len(p.ControlPlanes), len(p.Workers)))
	f.c.checkBound = 0
	if dl, ok := ctx.Deadline(); ok {
		f.c.checkBound = time.Until(dl)
	}
	f.c.checkLeave = p.Leave
	return f.c.findings, f.c.checkWord
}

func (f fms) Preview(_ context.Context, target string, cps []string) ([]ManifestDiff, bool) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.previews = append(f.c.previews, fmt.Sprintf("%s %d", target, len(cps)))
	return []ManifestDiff{{Action: ManifestChange, Group: "apps", Kind: "DaemonSet", Namespace: "kube-system", Name: "kube-proxy"}}, true
}

func (f fms) Sync(ctx context.Context, node, target string, cps []string, nodes int, proxies []string) Reason {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	f.c.syncs = append(f.c.syncs, node+" "+target)
	f.c.syncProxies = append(f.c.syncProxies, proxies)
	// As the syncer: the kube-proxy the control plane renders, its
	// configuration's field, must be one the run checked.
	if m := f.c.m(node); m != nil && m.kc != nil {
		if p := m.kc.active["kubeProxy"]; p != "" && !slices.Contains(proxies, p) {
			return ReasonImageRepository
		}
	}
	f.c.syncCPs = append(f.c.syncCPs, len(cps))
	f.c.syncNodes = append(f.c.syncNodes, nodes)
	if dl, ok := ctx.Deadline(); ok {
		f.c.syncBound = time.Until(dl)
	}
	if w, ok := f.c.syncWords[node]; ok {
		return w
	}
	if ctx.Err() != nil {
		return ReasonManifestsNotApplied
	}
	return f.c.syncWord
}
