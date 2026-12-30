package main

import (
	"os"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

// agentPlatforms are the architectures of Linux the agent's images are
// built for: the static checks of the command load and build it for each.
var agentPlatforms = []string{"amd64", "arm64"}

func TestTheCommandsChecksCoverEveryPlatformOfTheImages(t *testing.T) {
	for _, f := range []string{"../../build/image/.ko.yaml", "../../build/image/manage/.ko.yaml"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			DefaultPlatforms []string `yaml:"defaultPlatforms"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, p := range doc.DefaultPlatforms {
			want = append(want, p)
		}
		var got []string
		for _, a := range agentPlatforms {
			got = append(got, "linux/"+a)
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s builds for %v; the checks load %v", f, want, got)
		}
	}
}
