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
		"a secret written":       {"version: v1alpha1\nmachine:\n  token: abc\n", true, "machine.token", ReasonRedactedPath},
		"kept where none stays":  {"version: v1alpha1\nmachine:\n  network:\n    hostname: !kept\n", true, "machine.network.hostname", ReasonKeptMisplaced},
		"kept above a secret":    {"version: v1alpha1\nmachine:\n  registries:\n    config:\n      ghcr.io:\n        auth: !kept\n", true, `machine.registries.config."ghcr.io".auth`, ReasonKeptMisplaced},
		"kept as a list element": {"version: v1alpha1\nmachine:\n  certSANs:\n    - !kept\n", true, "machine.certSANs[0]", ReasonKeptMisplaced},
		"kept with a value":      {"version: v1alpha1\nmachine:\n  token: !kept abc\n", true, "machine.token", ReasonNotYaml},
		"identity written":       {"version: v1alpha1\nmachine:\n  type: worker\n", true, "machine.type", ReasonIdentityValue},
		"identity under a field": {"version: v1alpha1\ncluster:\n  ca:\n    crt: AAAA\n", true, "cluster.ca.crt", ReasonIdentityValue},
		"an image upgrades own":  {"version: v1alpha1\nmachine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.37.2\n", true, "machine.kubelet.image", ReasonOwnedByUpgrades},
		"a 1.14 image":           {"apiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.37.2\n", true, "image", ReasonOwnedByUpgrades},
		"kept in the patch form": {"version: v1alpha1\nmachine:\n  token: !kept\n", false, "machine.token", ReasonNotYaml},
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

// A layer of the whole form removes a field or a named document a broader
// part sets, with Talos's own directive; the path it removes is named.
func TestAWholeLayerRemoves(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		path Path
	}{
		"a field":    {"version: v1alpha1\nmachine:\n  network:\n    kubespan:\n      $patch: delete\n", Path{Document: "v1alpha1", Path: "machine.network.kubespan"}},
		"a 1.14 key": {"apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  rotate-server-certificates:\n    $patch: delete\n", Path{Document: "KubeletConfig", Path: "extraArgs.rotate-server-certificates"}},
	} {
		t.Run(name, func(t *testing.T) {
			paths, refused := CheckWholeLayerDetailedWith(tc.text, TalosRedaction)
			if refused != nil || len(paths) != 1 || paths[0] != tc.path {
				t.Errorf("paths %v, refused %v; want %v", paths, refused, tc.path)
			}
		})
	}
	doc := "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\n$patch: delete\n"
	if paths, refused := CheckWholeLayerDetailedWith(doc, TalosRedaction); refused != nil || len(paths) != 0 {
		t.Errorf("a document's removal: paths %v, refused %v", paths, refused)
	}
}

// What a layer may not remove, and that the text of the intent removes
// nothing (a line left out of it is removed).
func TestWholeRemovalRefusals(t *testing.T) {
	layer := func(text string) []Refusal { _, r := CheckWholeLayerDetailedWith(text, TalosRedaction); return r }
	base := func(text string) []Refusal { _, r := CheckWholeDetailedWith(text, TalosRedaction); return r }
	for name, tc := range map[string]struct {
		refused []Refusal
		path    string
	}{
		"a field in the text":            {base("version: v1alpha1\nmachine:\n  network:\n    kubespan:\n      $patch: delete\n"), "machine.network.kubespan.$patch"},
		"a document in the text":         {base("apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\n$patch: delete\n"), "$patch"},
		"the identity":                   {layer("version: v1alpha1\ncluster:\n  clusterName:\n    $patch: delete\n"), "cluster.clusterName.$patch"},
		"a field holding the identity":   {layer("version: v1alpha1\ncluster:\n  $patch: delete\n"), "cluster.$patch"},
		"a field holding an image":       {layer("version: v1alpha1\nmachine:\n  install:\n    $patch: delete\n"), "machine.install.$patch"},
		"an image itself":                {layer("apiVersion: v1alpha1\nkind: KubeletConfig\nimage:\n  $patch: delete\n"), "image.$patch"},
		"in a list element":              {layer("version: v1alpha1\nmachine:\n  certSANs:\n    - a:\n        $patch: delete\n"), "machine.certSANs[0].a.$patch"},
		"the machine configuration":      {layer("version: v1alpha1\n$patch: delete\n"), "$patch"},
		"a document's removal with more": {layer("apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\nenvironment: [A=1]\n$patch: delete\n"), "$patch"},
		"another directive":              {layer("version: v1alpha1\nmachine:\n  network:\n    kubespan:\n      $patch: replace\n"), "machine.network.kubespan.$patch"},
	} {
		t.Run(name, func(t *testing.T) {
			if len(tc.refused) == 0 {
				t.Fatal("taken")
			}
			r := tc.refused[0]
			if r.Part.Reason != ReasonPatchDirective || r.Part.Path == nil || *r.Part.Path != tc.path {
				t.Errorf("got %+v (path %v), want patchDirective at %s", r.Part, deref(r.Part.Path), tc.path)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestWholeLayerKeepsWhatItMayNotTouch: a layer of the whole form reaches
// no secret, identity, image or header by a document's removal, a field's
// removal or a value above them, and a text names its machine
// configuration's version, as the rendering reads it.
func TestWholeLayerKeepsWhatItMayNotTouch(t *testing.T) {
	layer := func(text string) []Refusal { _, r := CheckWholeLayerDetailedWith(text, TalosRedaction); return r }
	base := func(text string) []Refusal { _, r := CheckWholeDetailedWith(text, TalosRedaction); return r }
	const pem = `"\x2d----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIOg=\n-----END EC PRIVATE KEY-----\n"`
	for name, tc := range map[string]struct {
		refused []Refusal
		reason  Reason
	}{
		"a key in a removal's apiVersion":          {layer("apiVersion: " + pem + "\nkind: ExtensionServiceConfig\nname: a\n$patch: delete\n"), ReasonPatchDirective},
		"a key in a removal's name":                {layer("apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: " + pem + "\n$patch: delete\n"), ReasonKeyMaterial},
		"a removal without apiVersion":             {layer("kind: ExtensionServiceConfig\nname: a\n$patch: delete\n"), ReasonPatchDirective},
		"the machine configuration by kind":        {layer("apiVersion: v1alpha1\nkind: v1alpha1\n$patch: delete\n"), ReasonPatchDirective},
		"a kind with the identity":                 {layer("apiVersion: v1alpha1\nkind: KubeClusterConfig\n$patch: delete\n"), ReasonPatchDirective},
		"a kind with a CA":                         {layer("apiVersion: v1alpha1\nkind: KubeAPIServerCAConfig\n$patch: delete\n"), ReasonPatchDirective},
		"a kind with an image":                     {layer("apiVersion: v1alpha1\nkind: KubeletConfig\n$patch: delete\n"), ReasonPatchDirective},
		"a kind with a secret":                     {layer("apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: ghcr.io\n$patch: delete\n"), ReasonPatchDirective},
		"a kind Talos does not know":               {layer("apiVersion: v1alpha1\nkind: NoSuchConfig\nname: a\n$patch: delete\n"), ReasonNotConfigDocument},
		"a secret field":                           {layer("version: v1alpha1\nmachine:\n  token:\n    $patch: delete\n"), ReasonPatchDirective},
		"a field above secrets":                    {layer("version: v1alpha1\nmachine:\n  registries:\n    $patch: delete\n"), ReasonPatchDirective},
		"a header key":                             {layer("apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname:\n  $patch: delete\n"), ReasonPatchDirective},
		"the machine configuration's kind removed": {layer("version: v1alpha1\nkind:\n  $patch: delete\nmachine:\n  sysctls:\n    a: b\n"), ReasonPatchDirective},
		"a NUL in a key":                           {layer("version: v1alpha1\nmachine:\n  registries:\n    config:\n      \"ghcr.io\\0auth\\0password\": {}\n"), ReasonNotYaml},
		"a NUL in a name":                          {layer("apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: \"ghcr.io\\0password\"\nusername: x\n"), ReasonNotYaml},
		"a control character in a kind":            {layer("apiVersion: v1alpha1\nkind: \"Extension\\x01Config\"\nname: a\nenvironment: [A=1]\n"), ReasonNotYaml},
		"a tab in a key":                           {layer("version: v1alpha1\nmachine:\n  sysctls:\n    \"a\\tb\": \"1\"\n"), ReasonNotYaml},
		"a named document's version":               {layer("apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: a\nversion:\n  $patch: delete\n"), ReasonPatchDirective},
		"a text without its version":               {base("machine:\n  network:\n    hostname: x\n"), ReasonNotConfigDocument},
		"a layer without its version":              {layer("machine:\n  network:\n    hostname: x\n"), ReasonNotConfigDocument},
	} {
		t.Run(name, func(t *testing.T) {
			if len(tc.refused) == 0 {
				t.Fatal("taken")
			}
			if r := tc.refused[0]; r.Part.Reason != tc.reason {
				t.Errorf("got %+v (path %v), want %s", r.Part, deref(r.Part.Path), tc.reason)
			}
		})
	}
	// Taken: a removal of a document of a known kind with nothing
	// protected, named or not, and an empty value; in the text an empty
	// map above secrets is the machine's own.
	for _, text := range []string{
		"apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\n$patch: delete\n",
		"apiVersion: v1alpha1\nkind: KubeSpanConfig\n$patch: delete\n",
		"version: v1alpha1\nmachine:\n  sysctls: {}\n",
		// An empty value above what the machine keeps leaves it (the
		// rendering keeps it): what a proposal's layer holds.
		"version: v1alpha1\ncluster: {}\n",
		"version: v1alpha1\nmachine:\n",
		"version: v1alpha1\nmachine:\n  network: {}\n",
		"version: v1alpha1\nmachine:\n  registries: {}\n",
	} {
		if r := layer(text); len(r) != 0 {
			t.Errorf("%q refused: %+v", text, r[0].Part)
		}
	}
	if r := base("version: v1alpha1\nmachine:\n  registries: {}\n"); len(r) != 0 {
		t.Errorf("the text's empty registries refused: %+v", r[0].Part)
	}
}
