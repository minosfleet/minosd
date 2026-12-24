package apply

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/livelist"
)

// What the machine holds and the intent does not say goes back to Talos's
// base, and nothing else changes; every gate holds for it as for a value
// set: a field the manage mode never changes, and one that locks the hub
// out.
func TestAValueTheIntentDoesNotSayGoesBackToTheBase(t *testing.T) {
	two := map[string]string{
		"1.13": labels["1.13"] + "    minosd.io/stays: \"1\"\n",
		"1.14": labels["1.14"] + "  minosd.io/stays: \"1\"\n",
	}
	for _, line := range []string{"1.13", "1.14"} {
		stays := strings.ReplaceAll(labels[line], "apply-test", "stays")
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			raw := node(t, line, mt, two[line])
			out, why := buildText(t, line, raw, tags[line], stays, nil)
			if why != "" {
				t.Fatalf("%s %s: refused: %s", line, mt, why)
			}
			if ch := changedKeys(t, raw, out); len(ch) != 1 || !strings.HasSuffix(ch[0], "minosd.io/apply-test") {
				t.Errorf("%s %s: the result changes %q, want the one label", line, mt, ch)
			}
			if strings.Contains(string(out), "minosd.io/apply-test") {
				t.Errorf("%s %s: the label is still there", line, mt)
			}
			if _, why := buildText(t, line, out, tags[line], stays, nil); why != ReasonNoChange {
				t.Errorf("%s %s: built again gives %q, want %q", line, mt, why, ReasonNoChange)
			}
		}
		for _, c := range []struct {
			own  string
			want Reason
		}{
			{"machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: true\n      allowedRoles: [os:reader]\n      allowedKubernetesNamespaces: [minosd-system]\n", ReasonNotLive},
			{"cluster:\n  apiServer:\n    extraArgs:\n      bind-address: 0.0.0.0\n", ReasonLocksOut},
		} {
			if line == "1.14" && c.want == ReasonLocksOut {
				c.own = "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nextraArgs:\n  bind-address: 0.0.0.0\n"
			}
			if _, why := buildText(t, line, node(t, line, machine.TypeControlPlane, c.own), tags[line], labels[line], livelist.Words); why != c.want {
				t.Errorf("%s: a machine's own value taken back builds %q, want %q:\n%s", line, why, c.want, c.own)
			}
		}
	}
}

// The text's own removal of the control plane's taint on Talos 1.14 (a
// single control plane that takes workloads) is built as the delete of
// that taint alone, and is met on a worker, which has none.
func TestATextRemovesTheControlPlaneTaint(t *testing.T) {
	const text = "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  node-role.kubernetes.io/control-plane: !remove\n"
	if _, why := buildText(t, "1.14", node(t, "1.14", machine.TypeWorker, ""), tags["1.14"], text, nil); why != ReasonNoChange {
		t.Errorf("a worker: %q", why)
	}
	raw := node(t, "1.14", machine.TypeControlPlane, "")
	out, why := buildText(t, "1.14", raw, tags["1.14"], text, nil)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if ch := changedKeys(t, raw, out); len(ch) != 1 || !strings.HasSuffix(ch[0], "node-role.kubernetes.io/control-plane") || !strings.Contains(ch[0], "taints") {
		t.Errorf("the result changes %q, want the one taint", ch)
	}
	if _, why := buildText(t, "1.14", out, tags["1.14"], text, nil); why != ReasonNoChange {
		t.Errorf("built again: %q", why)
	}
}
