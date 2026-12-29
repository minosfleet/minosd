package intent

import "testing"

// The agent's own documents (ContainerConfig and UserVolumeConfig named
// minosd-agent and minosd-agent-manage) and every document whose name
// starts with minosd-agent, of any kind and in any case, are never carried
// by settings: adding one, merging into one, removing one whole or removing
// a field inside one is refused with its own reason, by the hub's check and
// by the owner's offline one alike. The same kinds under other names pass,
// so that a refusal here is the name's and not the kind's.
func TestCheckSettingsRefusesTheAgentsDocuments(t *testing.T) {
	const image = "ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001"
	refused := map[string]string{
		"our container added":        "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: " + image + "\n",
		"our manage volume added":    "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent-manage\nvolumeType: directory\n",
		"merged into ours":           "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nenvironment:\n  - HUB=evil.example\n",
		"ours removed whole":         "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent-manage\n$patch: delete\n",
		"our volume removed whole":   "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent-manage\n$patch: delete\n",
		"a field removed inside":     "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: !remove\n",
		"a same-named volume":        "apiVersion: v1alpha1\nkind: ExistingVolumeConfig\nname: minosd-agent\ndiscovery:\n  volumeSelector:\n    match: volume.partition_label == \"X\"\n",
		"another kind, the prefix":   "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: minosd-agent-helper\nenvironment:\n  - A=b\n",
		"the prefix in capitals":     "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: MINOSD-AGENT\nvolumeType: directory\n",
		"beside settings of v1alpha": "machine:\n  sysctls:\n    vm.x: \"1\"\n---\napiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent-extra\nvolumeType: directory\n",
	}
	passed := map[string]string{
		"an owner's container":      "apiVersion: v1alpha1\nkind: ContainerConfig\nname: web\nimage: ghcr.io/example/web@sha256:0000000000000000000000000000000000000000000000000000000000000002\n",
		"an owner's volume":         "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: data\nvolumeType: directory\n",
		"an owner's container gone": "apiVersion: v1alpha1\nkind: ContainerConfig\nname: web\n$patch: delete\n",
		"the name inside":           "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: my-minosd-agent\nvolumeType: directory\n",
	}
	for name, text := range refused {
		judged, why := CheckSettings(text, TalosRedaction)
		if why != SettingsAgentDocument || judged != "" {
			t.Errorf("%s: CheckSettings = %q, %q; want nothing kept and %q", name, judged, why, SettingsAgentDocument)
		}
		if why := CheckSettingsOffline(text, TalosRedaction); why != SettingsAgentDocument {
			t.Errorf("%s: CheckSettingsOffline = %q, want %q", name, why, SettingsAgentDocument)
		}
	}
	for name, text := range passed {
		if _, why := CheckSettings(text, TalosRedaction); why != "" {
			t.Errorf("%s: CheckSettings = %q, want it taken", name, why)
		}
		if why := CheckSettingsOffline(text, TalosRedaction); why != "" {
			t.Errorf("%s: CheckSettingsOffline = %q, want it taken", name, why)
		}
	}
}
