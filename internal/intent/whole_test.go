package intent

import (
	"testing"
)

// reasonsOf checks a text of the whole form (or of the patches form) and
// gives each refused path's reason.
func reasonsOf(t *testing.T, text string, whole bool) map[string]Reason {
	t.Helper()
	check := CheckDetailedWith
	if whole {
		check = CheckWholeDetailedWith
	}
	_, refused := check(text, TalosRedaction)
	out := map[string]Reason{}
	for _, r := range refused {
		p := ""
		if r.Part.Path != nil {
			p = *r.Part.Path
		}
		out[p] = r.Part.Reason
	}
	return out
}

const wholeBase = `version: v1alpha1
machine:
  type: !kept
  token: !kept
  ca:
    crt: !kept
    key: !kept
  network:
    hostname: w-1
    interfaces:
      - interface: wg0
        wireguard:
          privateKey: !kept
          listenPort: 51820
  registries:
    config:
      ghcr.io:
        auth:
          username: me
          password: !kept
cluster:
  clusterName: !kept
  controlPlane:
    endpoint: !kept
  acceptedCAs: !kept
`

func TestWholeTakesKeptWhereAValueStays(t *testing.T) {
	if got := reasonsOf(t, wholeBase, true); len(got) != 0 {
		t.Fatalf("refused: %v", got)
	}
}

func TestWholeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		text   string
		whole  bool
		path   string
		reason Reason
	}{
		"a secret written":        {"version: v1alpha1\nmachine:\n  token: abc\n", true, "machine.token", ReasonRedactedPath},
		"kept where none stays":   {"version: v1alpha1\nmachine:\n  network:\n    hostname: !kept\n", true, "machine.network.hostname", ReasonKeptMisplaced},
		"kept above a secret":     {"version: v1alpha1\nmachine:\n  registries:\n    config:\n      ghcr.io:\n        auth: !kept\n", true, `machine.registries.config."ghcr.io".auth`, ReasonKeptMisplaced},
		"kept as a list element":  {"version: v1alpha1\nmachine:\n  certSANs:\n    - !kept\n", true, "machine.certSANs[0]", ReasonKeptMisplaced},
		"kept with a value":       {"version: v1alpha1\nmachine:\n  token: !kept abc\n", true, "machine.token", ReasonNotYaml},
		"identity written":        {"version: v1alpha1\nmachine:\n  type: worker\n", true, "machine.type", ReasonIdentityValue},
		"identity under a field":  {"version: v1alpha1\ncluster:\n  ca:\n    crt: AAAA\n", true, "cluster.ca.crt", ReasonIdentityValue},
		"an image upgrades own":   {"version: v1alpha1\nmachine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.37.2\n", true, "machine.kubelet.image", ReasonOwnedByUpgrades},
		"a 1.14 image":            {"apiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.37.2\n", true, "image", ReasonOwnedByUpgrades},
		"kept in the patch form":  {"version: v1alpha1\nmachine:\n  token: !kept\n", false, "machine.token", ReasonNotYaml},
	} {
		t.Run(name, func(t *testing.T) {
			got := reasonsOf(t, tc.text, tc.whole)
			if got[tc.path] != tc.reason {
				t.Errorf("got %v, want %s at %s", got, tc.reason, tc.path)
			}
		})
	}
}

func TestPatchesFormStillTakesIdentityAndImages(t *testing.T) {
	text := "version: v1alpha1\nmachine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.37.2\n"
	if got := reasonsOf(t, text, false); len(got) != 0 {
		t.Errorf("the patches form refused what it took before: %v", got)
	}
}

func TestIsIdentity(t *testing.T) {
	for doc, names := range map[string][]string{
		"v1alpha1":                {"cluster", "ca", "crt"},
		"KubeAPIServerCAConfig":   {"issuingCA"},
		"DiscoveryIdentityConfig": {"clusterID"},
	} {
		if !IsIdentity(doc, names) {
			t.Errorf("%s %v", doc, names)
		}
	}
	if IsIdentity("v1alpha1", []string{"machine", "token"}) {
		t.Error("machine.token is a secret, not the identity")
	}
}
