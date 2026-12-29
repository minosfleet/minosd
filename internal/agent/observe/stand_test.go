//go:build stand

package observe

// The stand test: the agent's reads and its pipeline against real Talos
// machines, from the host. Run by "make stand-test"; not part of "make
// check", because it needs the two local stands and changes them for its
// length: one configuration document per machine (and, on the v1.13 stand,
// one node annotation), applied without a reboot and removed again, and one
// namespace for the digest key Secret.
//
// It prints no credential and no value read from a machine: counts, kinds
// and paths only.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

type stand struct {
	name string
	line string
	// legacyAnnotation: also plant a node annotation through the legacy
	// document, the form a cluster created on this line has.
	legacyAnnotation bool
}

var stands = []stand{
	{name: "minosd-stand1", line: "1.13", legacyAnnotation: true},
	{name: "minosd-stand2", line: "1.14"},
}

const (
	standNamespace = "minosd-m4a-stand-test"
	standSecret    = "minosd-agent-digest-key"
	// The address of the planted host entry: from the range reserved for
	// benchmarks, routed nowhere.
	standHostIP = "198.18.77.77"
)

func TestStand(t *testing.T) {
	root := os.Getenv("MINOSD_STAND_DIR")
	if root == "" {
		t.Fatal("MINOSD_STAND_DIR is not set; run make stand-test")
	}
	for _, s := range stands {
		t.Run(s.name, func(t *testing.T) { runStand(t, root, s) })
	}
}

func runStand(t *testing.T, root string, s stand) {
	// The test changes machines. It does so only on a stand of this project,
	// and names the context in both files on every call: nothing is left to
	// whatever context a file calls current.
	if !strings.HasPrefix(s.name, "minosd") {
		t.Fatalf("%q is not a stand of this project; the test touches nothing else", s.name)
	}
	talosContext, kubeContext := s.name, "admin@"+s.name
	dir := filepath.Join(root, s.name)
	talosconfig := filepath.Join(dir, "talosconfig")
	kubeconfig := filepath.Join(dir, "kubeconfig")
	talosctl := os.Getenv(envTalosctl + strings.ReplaceAll(s.line, ".", "_"))
	if talosctl == "" {
		t.Fatalf("no talosctl of Talos %s; run make stand-test", s.line)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	// The digest key, in a Secret on the stand, through the real API server.
	secrets := standSecrets(t, ctx, kubeconfig, kubeContext)
	store := &SecretKeyStore{Client: secrets, Name: standSecret}
	key, err := store.Key(ctx)
	if err != nil {
		t.Fatalf("the digest key: %v", err)
	}
	again, err := (&SecretKeyStore{Client: secrets, Name: standSecret}).Key(ctx)
	if err != nil || again.Gen() != key.Gen() || again.key != key.key {
		t.Fatalf("a second agent does not get the same key (%v)", err)
	}
	// An update that names a stale version is refused by the API server:
	// this is what makes two agents agree on one key.
	stale, err := secrets.Get(ctx, standSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stale.ResourceVersion = "1"
	if _, err := secrets.Update(ctx, stale, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("an update with a stale version was not refused as a conflict: %v", reason(err))
	}
	t.Logf("digest key generation %s is in Secret %s/%s and is read back the same", key.Gen(), standNamespace, standSecret)

	// The stand's own talosconfig file, and the stand's context in it by
	// name.
	open := func(ctx context.Context) (TalosReader, error) {
		return OpenTalos(ctx, talosconfig, talosContext, nil, nil)
	}
	c := &Collector{Open: open, Keys: store}

	tmp := t.TempDir()
	apply := func(node, file string) error {
		cmd := exec.Command(talosctl, "--talosconfig", talosconfig, "--context", talosContext, "-n", node,
			"patch", "machineconfig", "--mode=no-reboot", "--patch", "@"+file)
		cmd.Env = append(os.Environ(), "HOME="+tmp)
		out, err := cmd.CombinedOutput()
		if err != nil {
			// talosctl prints what it applied or why not; neither holds a
			// secret, but a patch preview could: only its size is shown.
			return fmt.Errorf("talosctl patch on %s: %v (%d bytes of output)", node, err, len(out))
		}
		if !bytes.Contains(out, []byte("without a reboot")) {
			return fmt.Errorf("talosctl patch on %s did not say that it applied without a reboot", node)
		}
		return nil
	}
	unpatchHost := fmt.Sprintf("apiVersion: v1alpha1\nkind: StaticHostConfig\nname: %s\n$patch: delete\n", standHostIP)
	unpatchHostFile := filepath.Join(tmp, "remove-host.yaml")
	if err := os.WriteFile(unpatchHostFile, []byte(unpatchHost), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. As the stand is. A run that was killed between planting and
	// removing leaves the test's host entry behind: it is the test's own,
	// known by its address, and is removed before anything is compared.
	before, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	leftover := false
	for _, o := range before.Objects {
		if o.Kind == ConfigKindPrefix+"StaticHostConfig" && o.Name.Clear == standHostIP {
			leftover = true
			t.Logf("machine %s has the host entry of an earlier run of this test; removing it", o.Machine)
			if err := apply(o.Machine, unpatchHostFile); err != nil {
				t.Fatal(err)
			}
		}
	}
	if leftover {
		if before, err = c.Collect(ctx); err != nil {
			t.Fatalf("collect: %v", err)
		}
	}
	nodes := checkStandSnapshot(t, ctx, open, s, before, key, nil)
	if len(nodes) < 2 {
		t.Fatalf("the snapshot holds %d machines, the stand has two", len(nodes))
	}
	for _, o := range before.Objects {
		if o.Kind == ConfigKindPrefix+"StaticHostConfig" && o.Name.Clear == standHostIP {
			t.Fatalf("machine %s still has the test's host entry", o.Machine)
		}
	}

	// 2. Markers, planted through the owner's own tool.
	m := &markers{form: freeText}
	alias1, alias2 := m.next(), m.next()
	patch := fmt.Sprintf("apiVersion: v1alpha1\nkind: StaticHostConfig\nname: %s\nhostnames:\n  - %s\n  - %s\n", standHostIP, alias1, alias2)
	unpatch := unpatchHost
	annotated := s.legacyAnnotation && !hasPathPrefix(before, "machine.nodeAnnotations")
	if annotated {
		patch += fmt.Sprintf("---\nmachine:\n  nodeAnnotations:\n    minosd.test/%s: %s\n", m.next(), m.next())
		unpatch += "---\nmachine:\n  nodeAnnotations:\n    $patch: delete\n"
	}
	patchFile, unpatchFile := filepath.Join(tmp, "plant.yaml"), filepath.Join(tmp, "remove.yaml")
	if err := os.WriteFile(patchFile, []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unpatchFile, []byte(unpatch), 0o600); err != nil {
		t.Fatal(err)
	}
	removed := false
	remove := func() {
		if removed {
			return
		}
		removed = true
		for _, n := range nodes {
			if err := apply(n, unpatchFile); err != nil {
				t.Errorf("REMOVING THE MARKERS FAILED, the stand still has them: %v", err)
			}
		}
	}
	t.Cleanup(remove)
	for _, n := range nodes {
		if err := apply(n, patchFile); err != nil {
			t.Fatal(err)
		}
	}

	// 3. With the markers on the machines.
	with, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("collect with markers: %v", err)
	}
	checkStandSnapshot(t, ctx, open, s, with, key, m.all)
	// The markers were read and went through the pipeline: their digests,
	// computed here with the same key, are in the snapshot.
	for _, n := range nodes {
		found := map[[32]byte]bool{}
		for _, o := range with.Objects {
			if o.Machine != n || o.Kind != ConfigKindPrefix+"StaticHostConfig" || o.Name.Clear != standHostIP {
				continue
			}
			for _, f := range o.Fields {
				if f.Value.Kind == KindDigest {
					found[f.Value.Digest] = true
				}
			}
		}
		for _, alias := range []string{alias1, alias2} {
			if !found[key.Digest(ConfigKindPrefix+"StaticHostConfig", "hostnames[]", []byte("s:"+alias)).Digest] {
				t.Errorf("machine %s: the digest of a planted marker is not in the snapshot: the marker was not read", n)
			}
		}
		if annotated && countPathPrefix(with, n, "machine.nodeAnnotations") != 1 {
			t.Errorf("machine %s: the planted annotation is not in the snapshot", n)
		}
	}

	// 4. Removed again, and the machines are as they were.
	remove()
	after, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("collect after removal: %v", err)
	}
	checkStandSnapshot(t, ctx, open, s, after, key, m.all)
	for _, o := range after.Objects {
		if o.Kind == ConfigKindPrefix+"StaticHostConfig" && o.Name.Clear == standHostIP {
			t.Errorf("machine %s still has the test's host entry", o.Machine)
		}
	}
	if annotated && hasPathPrefix(after, "machine.nodeAnnotations") {
		t.Error("a machine still has the test's annotation")
	}
	b, a := configJSON(t, before), configJSON(t, after)
	if !bytes.Equal(b, a) {
		t.Errorf("the configuration objects differ from before the test (%d and %d bytes); if nobody else changed the stand, the test left something", len(b), len(a))
	}
}

// checkStandSnapshot holds a snapshot of a stand to the checks of the marker
// test, with the configuration of each machine read once more to find what
// the machinery redacts. It returns the addresses of the machines.
func checkStandSnapshot(t *testing.T, ctx context.Context, open func(context.Context) (TalosReader, error), s stand, snap Snapshot, key *Key, needles []string) []string {
	t.Helper()
	out, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	report(t, searchOutput(out, needles, "marker"))
	if rePEM.Match(out) {
		t.Error("LEAK (pem): a PEM block is in the snapshot")
	}
	for _, p := range snap.Problems {
		t.Errorf("problem: machine %s, %s: %s", p.Machine, p.What, p.Code)
	}
	if snap.KeyGen != key.Gen() {
		t.Errorf("the snapshot names key generation %s", snap.KeyGen)
	}
	list, err := allowlist.Load(s.line)
	if err != nil {
		t.Fatal(err)
	}

	byMachine := map[string][]Object{}
	var nodes []string
	for _, o := range snap.Objects {
		if _, ok := byMachine[o.Machine]; !ok {
			nodes = append(nodes, o.Machine)
		}
		byMachine[o.Machine] = append(byMachine[o.Machine], o)
	}
	r, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, n := range nodes {
		var config []Object
		kindsSeen := map[string]int{}
		for _, o := range byMachine[n] {
			if strings.HasPrefix(o.Kind, ConfigKindPrefix) {
				config = append(config, o)
				kindsSeen["config"]++
				continue
			}
			kindsSeen[o.Kind]++
			for _, f := range o.Fields {
				switch {
				case o.Kind == KindVersion && f.Path == "tag":
					if f.Value.Kind != KindClear || !strings.HasPrefix(f.Value.Clear, "v"+s.line+".") {
						t.Errorf("machine %s: the version is not one of Talos %s", n, s.line)
					}
				case o.Kind == KindMachineStatus && f.Path == "ready":
					if f.Value.Clear != "true" {
						t.Errorf("machine %s is not ready", n)
					}
				}
			}
		}
		for _, k := range []string{KindMember, KindVersion, KindMachineStatus, KindService, "config"} {
			if kindsSeen[k] == 0 {
				t.Errorf("machine %s: nothing of %s in the snapshot", n, k)
			}
		}
		raw, err := configText(r.MachineConfig(ctx, n))
		if err != nil {
			t.Fatalf("machine %s: the configuration cannot be read", n)
		}
		report(t, checkOutput(t, raw, config, needles))
		if bad := clearOutsideList(list, config); len(bad) > 0 {
			t.Errorf("machine %s: %d fields are in clear outside the list, for example %v", n, len(bad), bad[:min(len(bad), 8)])
		}
		clearN, digestN, withheldN := 0, 0, 0
		for _, o := range config {
			for _, f := range o.Fields {
				switch f.Value.Kind {
				case KindClear:
					clearN++
				case KindDigest:
					digestN++
				case KindWithheld:
					withheldN++
				}
			}
		}
		t.Logf("machine %s: %d configuration documents; %d values in clear, %d as digests, %d withheld; %d services",
			n, len(config), clearN, digestN, withheldN, kindsSeen[KindService])
		if clearN == 0 || digestN == 0 {
			t.Errorf("machine %s: %d clear values and %d digests: the pipeline did not run as meant", n, clearN, digestN)
		}
	}
	return nodes
}

func hasPathPrefix(s Snapshot, prefix string) bool {
	for _, o := range s.Objects {
		if countPathPrefix(s, o.Machine, prefix) > 0 {
			return true
		}
	}
	return false
}

func countPathPrefix(s Snapshot, machine, prefix string) int {
	n := 0
	for _, o := range s.Objects {
		if o.Machine != machine || !strings.HasPrefix(o.Kind, ConfigKindPrefix) {
			continue
		}
		for _, f := range o.Fields {
			if strings.HasPrefix(f.Path, prefix) {
				n++
			}
		}
	}
	return n
}

func configJSON(t *testing.T, s Snapshot) []byte {
	t.Helper()
	var objs []Object
	for _, o := range s.Objects {
		if strings.HasPrefix(o.Kind, ConfigKindPrefix) {
			objs = append(objs, o)
		}
	}
	b, err := json.Marshal(objs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// standSecrets makes the test's namespace and an empty Secret on the stand,
// as an attach manifest would, and returns the client for its Secrets. The
// kubeconfig file and the context are named in full: nothing is read from
// the user's own kubeconfig.
func standSecrets(t *testing.T, ctx context.Context, kubeconfig, kubeContext string) SecretClient {
	t.Helper()
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext},
	).ClientConfig()
	if err != nil {
		t.Fatal("the stand's kubeconfig cannot be used")
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal("no Kubernetes client for the stand")
	}
	// The namespace is the test's own, by its name. One that an earlier run
	// left, or that is still being deleted, is removed first; and this run
	// waits until its own is gone, so that the next can start at once.
	dropNamespace := func(ctx context.Context) error {
		err := cs.CoreV1().Namespaces().Delete(ctx, standNamespace, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete namespace %s: %s", standNamespace, reason(err))
		}
		for {
			_, err := cs.CoreV1().Namespaces().Get(ctx, standNamespace, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("namespace %s is still there", standNamespace)
			case <-time.After(time.Second):
			}
		}
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, standNamespace, metav1.GetOptions{}); err == nil {
		t.Logf("namespace %s of an earlier run of this test is there; removing it", standNamespace)
		if err := dropNamespace(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: standNamespace}}
	if _, err := cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create namespace %s: %s", standNamespace, reason(err))
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := dropNamespace(c); err != nil {
			t.Error(err)
		}
	})
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: standSecret, Namespace: standNamespace}}
	if _, err := cs.CoreV1().Secrets(standNamespace).Create(ctx, sec, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the empty Secret: %s", reason(err))
	}
	return cs.CoreV1().Secrets(standNamespace)
}

// configText is the text of a split read: the owner's part, which on a
// stand without the agent's documents is the machine's configuration as
// Talos gives it.
func configText(m agentdocs.Machine, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return m.Bytes()
}
