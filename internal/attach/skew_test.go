package attach

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/semver"
)

// The orders a Kubernetes upgrade must never break, read by the scenario
// suite's Kubernetes step (standscenkube_test.go) from the cluster every few
// seconds. Kept outside the stand tag so that CI holds the rule itself.

// skewReading is one look at the cluster's Kubernetes versions.
type skewReading struct {
	at        time.Time
	kubelets  map[string]string // node -> kubelet version
	apiserver map[string]string // control plane -> image tag
	others    map[string]string // "kube-scheduler/<node>" -> image tag
}

// skewBroken says what a reading breaks, "" when nothing. Unread values
// are skipped: a pod being replaced has no image for a moment.
func skewBroken(r skewReading) string {
	oldest := ""
	for _, v := range r.apiserver {
		if semver.IsValid(v) && (oldest == "" || semver.Compare(v, oldest) < 0) {
			oldest = v
		}
	}
	if oldest == "" {
		return ""
	}
	var broken []string
	for n, v := range r.kubelets {
		if semver.IsValid(v) && semver.Compare(v, oldest) > 0 {
			broken = append(broken, fmt.Sprintf("the kubelet of %s is %s, newer than an API server on %s", n, v, oldest))
		}
	}
	for c, v := range r.others {
		if semver.IsValid(v) && semver.Compare(v, oldest) > 0 {
			broken = append(broken, fmt.Sprintf("%s runs %s while an API server is still on %s", c, v, oldest))
		}
	}
	sort.Strings(broken)
	return strings.Join(broken, "; ")
}

func TestSkewBroken(t *testing.T) {
	ok := skewReading{
		kubelets:  map[string]string{"cp1": "v1.36.3", "w1": "v1.36.3"},
		apiserver: map[string]string{"cp1": "v1.37.3", "cp2": "v1.36.3"},
		others:    map[string]string{"kube-scheduler/cp1": "v1.36.3"},
	}
	if b := skewBroken(ok); b != "" {
		t.Errorf("an API server ahead of the rest: %s", b)
	}
	kubelet := ok
	kubelet.kubelets = map[string]string{"cp1": "v1.37.3"}
	if b := skewBroken(kubelet); !strings.Contains(b, "kubelet of cp1") {
		t.Errorf("a kubelet ahead of an API server: %q", b)
	}
	scheduler := ok
	scheduler.others = map[string]string{"kube-scheduler/cp1": "v1.37.3"}
	if b := skewBroken(scheduler); !strings.Contains(b, "kube-scheduler/cp1") {
		t.Errorf("a scheduler ahead of an API server: %q", b)
	}
	unread := ok
	unread.others = map[string]string{"kube-scheduler/cp1": "unread"}
	if b := skewBroken(unread); b != "" {
		t.Errorf("an unread image: %q", b)
	}
}
