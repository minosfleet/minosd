package main

import (
	"strings"
	"testing"
)

// "manage -h" lists the rights of the manage mode's ClusterRole; the one
// that passes by disruption budgets is in the list. The text shown before
// the yes is held to the role itself in internal/attach.
func TestManageHelpNamesTheDeleteOfPods(t *testing.T) {
	code, stdout, stderr := minosctl("manage", "on", "-h")
	if help := strings.Join(strings.Fields(stdout+stderr), " "); code != 0 || !strings.Contains(help, "list, evict and delete Pods (a delete passes by disruption budgets") {
		t.Errorf("exit %d; the help does not say that the agent may delete Pods past their budgets:\n%s", code, help)
	}
}

// "describe delete -h" sends nobody to minosctl intent to edit the intent it
// leaves: that command saves nothing.
func TestDescribeDeleteHelpNamesWhereAnIntentIsSaved(t *testing.T) {
	code, stdout, stderr := minosctl("describe", "delete", "-h")
	if help := stdout + stderr; code != 0 || !strings.Contains(help, "through the API") || strings.Contains(help, "minosctl intent") {
		t.Errorf("exit %d:\n%s", code, help)
	}
}
