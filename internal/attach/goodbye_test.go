package attach

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
)

// TestDetachLetsTheAgentSayGoodbye: the agent says
// goodbye to the hub when, told to end, it reads its own Deployment and
// finds it being deleted. Detach makes that possible and waits for none of
// it: the Deployment is the first thing it deletes, in the foreground, so
// that it is still there, marked as being deleted, while its pod ends; and
// the agent's pod is gone before the Role that lets the agent read the
// Deployment is deleted.
func TestDetachLetsTheAgentSayGoodbye(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.mutations = nil
	f.podsAtRoleDelete = -1
	pods := 0
	for _, e := range f.entries {
		if e.Kind == "Pod" {
			pods++
		}
	}
	if pods == 0 {
		t.Fatal("the stand has no pod of the agent: the test would prove nothing")
	}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := a.Detach(context.Background(), plan, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(f.mutations) == 0 || f.mutations[0] != "delete Deployment/"+AgentName {
		t.Errorf("the first change of detach is %q, want the delete of the agent's Deployment; all:\n%s", first(f.mutations), strings.Join(f.mutations, "\n"))
	}
	if !slices.Contains(f.foreground, "Deployment/"+AgentName) {
		t.Errorf("the agent's Deployment was not deleted in the foreground (foreground deletes: %v)", f.foreground)
	}
	if f.podsAtRoleDelete != 0 {
		t.Errorf("when the agent's Role was deleted, %d pods were still in the namespace (-1: the Role was never deleted)", f.podsAtRoleDelete)
	}
}

func first(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
