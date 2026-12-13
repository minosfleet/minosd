package attach

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// fastRollout makes the rollout wait read every millisecond for the test.
func fastRollout(t *testing.T) {
	t.Helper()
	was := rolloutPoll
	rolloutPoll = time.Millisecond
	t.Cleanup(func() { rolloutPoll = was })
}

// A switch of the mode is done only when every pod of the agent runs the
// template it wrote: it reads until no pod of an older ReplicaSet is left,
// and says so only then.
func TestTheSwitchWaitsForTheRollout(t *testing.T) {
	fastRollout(t)
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	f, a, _, _ := attached(t, "v1.14.5")
	a.Confirm = func(*ChangePlan) error { return nil }
	for _, tc := range []struct {
		mode   string
		manage bool
		image  string
	}{{"manage", true, manageImage}, {"observe", false, testImage}} {
		f.oldPods, f.rolloutReads = 3, 0
		var out bytes.Buffer
		if err := a.SwitchMode(context.Background(), tc.manage, "c-7f3a9d2e", tc.image, &out); err != nil {
			t.Fatalf("%s: %v\n%s", tc.mode, err, out.String())
		}
		if f.rolloutReads != 4 {
			t.Errorf("%s: the rollout was read %d times, want 4 (three with a pod of the older template left)", tc.mode, f.rolloutReads)
		}
		if want := "every pod of the agent runs the " + tc.mode + " mode's template (2 of 2 available)"; !strings.Contains(out.String(), want) {
			t.Errorf("%s: the switch does not say %q:\n%s", tc.mode, want, out.String())
		}
	}
}

// A rollout that does not end within the bound fails the switch loudly:
// the error names what is left, what was done and the commands to look and
// to finish, for each way a rollout can be short of done.
func TestASwitchWhoseRolloutDoesNotEndFails(t *testing.T) {
	fastRollout(t)
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for _, tc := range []struct {
		name     string
		oldPods  int
		status   map[string]any
		revision string
		hidePods bool
		want     string
	}{
		{"a pod of the older template stays", -1, nil, "", false, "pods of an older template are left: minosd-agent-0ld5-abcde"},
		{"the controller has not seen the change", 0, map[string]any{"observedGeneration": 0}, "", false, "the Deployment controller has not yet seen the Deployment's last change"},
		{"one pod of the new template", 0, map[string]any{"updatedReplicas": 1, "availableReplicas": 1}, "", false, "1 of 2 pods run the current template"},
		// One pod of the template not made yet: every pod there is new.
		{"a pod not made yet", 0, map[string]any{"replicas": 1, "updatedReplicas": 1, "availableReplicas": 1}, "", false, "1 of 2 pods run the current template"},
		{"a new pod not available", 0, map[string]any{"availableReplicas": 1}, "", false, "1 of those are available"},
		{"an older pod counted", 0, map[string]any{"replicas": 3}, "", false, "1 pods of an older template are left"},
		{"no ReplicaSet of the new template", 0, nil, "7", false, "no ReplicaSet of the Deployment's current template is there yet"},
		// The status and the pods say nothing is left; only the missing
		// ReplicaSet of the current template does.
		{"no ReplicaSet of the new template and no pod listed", 0, nil, "7", true, "no ReplicaSet of the Deployment's current template is there yet"},
	} {
		for _, manage := range []bool{true, false} {
			f, a, _, _ := attached(t, "v1.14.5")
			a.Confirm = func(*ChangePlan) error { return nil }
			kubectl := "kubectl --kubeconfig " + a.Kubeconfig + " --context " + a.KubeContext + " --namespace minosd-system "
			commands := []string{
				kubectl + "get pods --selector app.kubernetes.io/name=minosd-agent -o wide",
				kubectl + "rollout status deployment/minosd-agent --timeout=10m",
			}
			image, mode, done := testImage, "observe", "manage mode's rights are deleted"
			if manage {
				image, mode, done = manageImage, "manage", "rights are granted"
			} else if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			f.oldPods, f.rolloutReads, f.deploymentStatus, f.rsRevision, f.hidePods = tc.oldPods, 0, tc.status, tc.revision, tc.hidePods
			a.RolloutWait = 30 * time.Millisecond
			var out bytes.Buffer
			err := a.SwitchMode(context.Background(), manage, "c-7f3a9d2e", image, &out)
			if err == nil {
				t.Errorf("%s, %s: the switch ended well:\n%s", tc.name, mode, out.String())
				continue
			}
			msg := err.Error()
			for _, s := range append([]string{"do not all run the " + mode + " mode's template after 30ms", tc.want, done}, commands...) {
				if !strings.Contains(msg, s) {
					t.Errorf("%s, %s: the error does not say %q: %s", tc.name, mode, s, msg)
				}
			}
			if strings.Contains(out.String(), "every pod of the agent runs") {
				t.Errorf("%s, %s: the switch said the rollout is done:\n%s", tc.name, mode, out.String())
			}
			if f.rolloutReads < 2 {
				t.Errorf("%s, %s: the rollout was read %d times within the bound", tc.name, mode, f.rolloutReads)
			}
		}
	}
}

// A pod of an older template that has ended (Completed after its node
// shut down cleanly, or Failed) runs nothing and does not hold the switch;
// one that runs, or is being deleted, does. Seen in a hand test: after a
// Talos upgrade the agent's old pods stayed Completed and every later
// manage on waited its whole bound, then said it had failed.
func TestAnEndedPodOfAnOlderTemplateIsNotLeft(t *testing.T) {
	fastRollout(t)
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for _, tc := range []struct {
		phase string
		left  bool
	}{{"Succeeded", false}, {"Failed", false}, {"Running", true}, {"", true}} {
		f, a, _, _ := attached(t, "v1.14.5")
		a.Confirm = func(*ChangePlan) error { return nil }
		a.RolloutWait = 30 * time.Millisecond
		f.oldPods, f.oldPodPhase = -1, tc.phase
		var out bytes.Buffer
		err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &out)
		switch {
		case tc.left && err == nil:
			t.Errorf("an older pod in phase %q (being deleted: %t) did not hold the switch:\n%s", tc.phase, tc.phase == "", out.String())
		case tc.left && !strings.Contains(err.Error(), "minosd-agent-0ld5-abcde"):
			t.Errorf("phase %q: the error does not name the pod left: %v", tc.phase, err)
		case !tc.left && err != nil:
			t.Errorf("an older pod in phase %s held the switch: %v\n%s", tc.phase, err, out.String())
		}
	}
}
