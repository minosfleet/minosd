package describe

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// A machine of a 1.14 contract is held to the rules of Talos 1.14: a path
// of an extension's file that 1.14 takes (relative, so not in the form
// 1.15 asks) passes, and a rule 1.14 keeps too still refuses.
func TestAConfigurationOfTheContract114IsHeldToItsRules(t *testing.T) {
	in, err := generate.NewInput("c", "https://10.0.0.1:6443", "1.34.0",
		generate.WithVersionContract(config.TalosVersion1_14), generate.WithSecretsBundle(bundle(t)))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(machine.TypeWorker)
	if err != nil {
		t.Fatal(err)
	}
	base, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	ext := func(mountPath string) []byte {
		return append(append([]byte{}, base...), []byte("---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\nconfigFiles:\n  - content: x\n    mountPath: "+mountPath+"\n")...)
	}
	if err := validConfig("1.14", ext("etc/nut/a.conf")); err != nil {
		t.Errorf("Talos 1.14 takes the path; refused: %v", err)
	}
	if err := validConfig("1.15", ext("etc/nut/a.conf")); err == nil || !strings.Contains(err.Error(), "is invalid for extension") {
		t.Errorf("Talos 1.15 refuses the path; got %v", err)
	}
	if err := validConfig("1.14", ext("")); err == nil || !strings.Contains(err.Error(), "extension mount path is required") {
		t.Errorf("both lines refuse an empty path; got %v", err)
	}
}
