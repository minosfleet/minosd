package intentview

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// A cluster upgraded from Talos 1.13 keeps that contract, and its Talos knows
// the documents of 1.14: a part that holds one stands over it. A machine on
// 1.13 does not know the document.
func TestAContractIsTriedOnTheTalosTheMachinesRun(t *testing.T) {
	on := func(id, talos string) server.Machine {
		m := on1145(id, server.Worker)
		m.Versions.Talos = talos
		return m
	}
	for name, c := range map[string]struct {
		machines []server.Machine
		want     string
	}{
		"machines on 1.14":                    {[]server.Machine{on("m-1", "v1.14.5")}, ""},
		"one still on 1.13":                   {[]server.Machine{on("m-1", "v1.14.5"), on("m-2", "v1.13.12")}, "does not know the document kind KubeNodeConfig"},
		"no machine: the contract's own line": {nil, "does not know the document kind KubeNodeConfig"},
		"an older Talos than any known":       {[]server.Machine{on("m-1", "v1.12.9")}, "does not know the document kind KubeNodeConfig"},
		"a newer one than any known":          {[]server.Machine{on("m-1", "v1.99.0")}, ""},
		// The layer is for workers: what another machine runs says nothing.
		"a worker not heard of yet": {[]server.Machine{on1145("m-1", server.Controlplane), on("m-2", "")}, "does not know the document kind KubeNodeConfig"},
		"an older worker":           {[]server.Machine{on1145("m-1", server.Controlplane), on("m-2", "v1.12.9")}, "does not know the document kind KubeNodeConfig"},
	} {
		why, err := OverContract(context.Background(), "1.13", aSysctl, []SetLayer{keptLayer(t, "l-1", toWorkers, nodeDoc)}, c.machines)
		if err != nil || (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q, %v; want %q", name, why, err, c.want)
		}
	}
}

// A machine whose version is not known yet does not stand in the way of a
// part any Talos takes.
func TestAMachineNotHeardOfIsNoReasonAgainstAContract(t *testing.T) {
	machines := []server.Machine{on1145("m-1", server.Controlplane), {Id: "m-2", Role: server.Worker}}
	why, err := OverContract(context.Background(), "1.13", "", []SetLayer{keptLayer(t, "l-1", toWorkers, aSysctl)}, machines)
	if err != nil || why != "" {
		t.Errorf("%q, %v", why, err)
	}
}
