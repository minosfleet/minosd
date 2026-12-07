package attach

import (
	"fmt"
	"strings"
	"testing"
)

// upgradeBegin is what the stand upgrade saw when a machine of an upgrade
// request was first seen in a step: the machine, the node of the agent's
// pod that held the Lease at that moment ("" when no pod held it), and the
// other machines still pending then.
type upgradeBegin struct {
	machine, holder string
	pending         []string
}

// ownMachineLast checks the engine's rule that the agent's own machine goes
// last, against the machine the Lease's holder ran on at each begin (with
// two pods the Lease can move during a run, and the session that takes the
// run over puts its own machine last): no machine begins on the holder's
// node while another machine is still pending.
func ownMachineLast(begins []upgradeBegin) error {
	var broken []string
	for _, b := range begins {
		if b.holder != "" && b.holder == b.machine && len(b.pending) > 0 {
			broken = append(broken, fmt.Sprintf("%s began while the agent's holder ran on it and %s were pending", b.machine, strings.Join(b.pending, ", ")))
		}
	}
	if len(broken) > 0 {
		return fmt.Errorf("the agent's own machine did not go last: %s", strings.Join(broken, "; "))
	}
	return nil
}

// The check holds the rule at each begin, against the holder of that
// moment: a Lease that moved during the run changes which machine is own.
func TestOwnMachineLastIsJudgedAtEachBegin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		begins []upgradeBegin
		ok     bool
	}{
		{"the holder's machine last", []upgradeBegin{{"10.5.0.2", "10.5.0.3", []string{"10.5.0.3"}}, {"10.5.0.3", "10.5.0.3", nil}}, true},
		{"the holder's machine first", []upgradeBegin{{"10.5.0.3", "10.5.0.3", []string{"10.5.0.2"}}, {"10.5.0.2", "10.5.0.3", nil}}, false},
		{"the Lease moved before the second begin", []upgradeBegin{{"10.5.0.2", "10.5.0.3", []string{"10.5.0.3"}}, {"10.5.0.3", "10.5.0.2", nil}}, true},
		{"the Lease moved to the machine that then began first", []upgradeBegin{{"10.5.0.2", "10.5.0.2", []string{"10.5.0.3"}}, {"10.5.0.3", "10.5.0.3", nil}}, false},
		{"no holder seen", []upgradeBegin{{"10.5.0.2", "", []string{"10.5.0.3"}}, {"10.5.0.3", "", nil}}, true},
	} {
		if err := ownMachineLast(tc.begins); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
