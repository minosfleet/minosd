package observe

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// A static pod's status keeps of each container its image, its restart
// count, a waiting reason of the closed list and whether its last exit
// failed; never a message, never another reason, never the exit code.
func TestAStaticPodStatusKeepsOnlyTheSignals(t *testing.T) {
	const status = `{
	  "phase": "Running",
	  "message": "LEAK pod message",
	  "conditions": [{"type": "Ready", "status": "False", "message": "LEAK condition"}],
	  "containerStatuses": [{
	    "name": "kube-apiserver",
	    "image": "registry.k8s.io/kube-apiserver:v1.37.3",
	    "restartCount": 3,
	    "state": {"waiting": {"reason": "CrashLoopBackOff", "message": "LEAK back-off restarting failed container"}},
	    "lastState": {"terminated": {"exitCode": 128, "reason": "StartError", "message": "LEAK exec: no such file"}}
	  }]
	}`
	s, err := decodePodStatus("kube-system/kube-apiserver-cp-1", []byte(status))
	if err != nil {
		t.Fatal(err)
	}
	want := ContainerStatus{Image: "registry.k8s.io/kube-apiserver:v1.37.3", Restarts: 3, Waiting: WaitingCrashLoop, LastFailed: true}
	if s.Ready || len(s.Containers) != 1 || s.Containers[0] != want || len(s.Images) != 1 || s.Images[0] != want.Image {
		t.Fatalf("decoded %+v", s)
	}
	if got := fmt.Sprintf("%#v", s); strings.Contains(got, "LEAK") || strings.Contains(got, "StartError") || strings.Contains(got, "128") {
		t.Errorf("the decoded status holds text of Talos: %s", got)
	}

	for reason, kept := range map[string]bool{
		"CrashLoopBackOff": true, "RunContainerError": true, "InvalidImageName": true, "ErrImageNeverPull": true,
		"ErrImagePull": false, "ImagePullBackOff": false, "ContainerCreating": false, "CreateContainerConfigError": false,
		"crashloopbackoff": false, "LEAK a reason of its own": false, "": false,
	} {
		raw := fmt.Sprintf(`{"containerStatuses":[{"image":"i","state":{"waiting":{"reason":%q}}}]}`, reason)
		s, err := decodePodStatus("p", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if kept {
			want = reason
		}
		if got := s.Containers[0].Waiting; got != want {
			t.Errorf("the reason %q: kept %q", reason, got)
		}
	}

	for name, tc := range map[string]struct {
		raw        string
		restarts   int
		lastFailed bool
	}{
		"a clean exit":            {`{"containerStatuses":[{"image":"i","restartCount":1,"lastState":{"terminated":{"exitCode":0}}}]}`, 1, false},
		"no termination":          {`{"containerStatuses":[{"image":"i","restartCount":0,"state":{"running":{}}}]}`, 0, false},
		"a negative count":        {`{"containerStatuses":[{"image":"i","restartCount":-4,"lastState":{"terminated":{"exitCode":-1}}}]}`, 0, true},
		"a failure while running": {`{"containerStatuses":[{"image":"i","restartCount":2,"state":{"running":{}},"lastState":{"terminated":{"exitCode":2}}}]}`, 2, true},
	} {
		s, err := decodePodStatus("p", []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		if c := s.Containers[0]; c.Restarts != tc.restarts || c.LastFailed != tc.lastFailed || c.Waiting != "" {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// What the engine reads of a container stays in the agent: a static pod in
// a snapshot carries Ready and its images only.
func TestASnapshotCarriesNoContainerSignal(t *testing.T) {
	c := collector(clusterOfOne(t, "10.0.0.2"), testKey(t))
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	only := regexp.MustCompile(`^(ready|imagesCut|images\[[0-9]{1,2}\])$`)
	pods := 0
	for _, o := range snap.Objects {
		if o.Kind != KindStaticPod {
			continue
		}
		pods++
		for _, f := range o.Fields {
			if !only.MatchString(f.Path) {
				t.Errorf("a static pod sends %q: %+v", f.Path, f.Value)
			}
			if strings.Contains(f.Value.Clear, WaitingCrashLoop) || f.Value.Clear == "7" {
				t.Errorf("a static pod's %s carries a container signal: %+v", f.Path, f.Value)
			}
		}
	}
	if pods == 0 {
		t.Fatal("no static pod in the snapshot")
	}
}
