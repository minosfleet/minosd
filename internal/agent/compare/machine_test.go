package compare

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A path only the machine holds is named where the owner allows config
// imports, and counted where they do not; no value of it leaves in either.
func TestAnExtraPathIsNamedOnlyWhereImportsAreAllowed(t *testing.T) {
	machines := lineCluster(t, "1.14", "", "machine:\n  sysctls:\n    net.core.somaxconn: MARKER-EXTRA-7c\n", "")
	p := settingsPass(machines, "v1.14.5")
	in := settingsIntent("1.14", "", nil)
	for _, named := range []bool{true, false} {
		p.NamesExtra = named
		got := p.Compare(context.Background(), in, settingsAddrs)
		if len(got) != 3 || len(got[0].Paths)+len(got[2].Paths) != 0 || got[0].Unnamed+got[2].Unnamed != 0 {
			t.Fatalf("named %v: %+v", named, got)
		}
		rep := got[1]
		if named && (len(rep.Paths) != 1 || rep.Paths[0].State != linkclient.Extra || rep.Unnamed != 0) {
			t.Errorf("imports allowed: %+v, want the path named", rep)
		}
		if !named && (len(rep.Paths) != 0 || rep.Unnamed != 1) {
			t.Errorf("imports not allowed: %+v, want the path counted", rep)
		}
		if bytes.Contains(encoded(t, rep.Paths), []byte("MARKER")) {
			t.Errorf("a value left in a report: %+v", rep)
		}
	}
}

// A machine whose token is copied into an environment is not compared: the
// copy is where Talos does not redact it.
func TestAMachineWithACopiedSecretIsNotCompared(t *testing.T) {
	machines := lineCluster(t, "1.13", "", "", "")
	p := settingsPass(machines, "v1.13.12")
	r, err := p.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := configloader.NewFromBytes(machines[1])
	if err != nil {
		t.Fatal(err)
	}
	copied := strings.Replace(string(machines[1]), "machine:\n", "machine:\n    env:\n        JOIN: "+cfg.Machine().Security().Token()+"\n", 1)
	r.(*reader).configs["10.0.0.2"] = []byte(copied)
	got := p.Compare(context.Background(), settingsIntent("1.13", "", nil), settingsAddrs)
	if len(got) != 3 || got[0].NotCompared || got[2].NotCompared {
		t.Fatalf("the other machines: %+v", got)
	}
	if !got[1].NotCompared || got[1].Why != linkclient.SecretElsewhere {
		t.Errorf("a machine with a copied secret: %+v", got[1])
	}
}
