package apiserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A condition is dated by the report that first gave it in its status: a
// status kept keeps its time, a status that changed takes the report's, and
// a condition of the first report is dated by it.
func TestOverviewAConditionKeepsTheTimeItsStatusBegan(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	ctx := context.Background()
	cond := func(typ string, status server.ConditionStatus) server.HealthCondition {
		return server.HealthCondition{Source: server.Talos, Type: typ, Status: status, MachineId: ptr("m-1")}
	}
	report := func(conds ...server.HealthCondition) map[string]time.Time {
		t.Helper()
		c.t = c.t.Add(time.Minute)
		if err := s.Observe(ctx, "cl-1", Observation{Health: server.ClusterHealth{Status: server.HealthStatusHealthy, Conditions: conds}}); err != nil {
			t.Fatal(err)
		}
		var h server.ClusterHealth
		err := s.store.Read(ctx, func(q store.Queries) error {
			doc, err := q.GetClusterHealth(ctx, "cl-1")
			if err != nil {
				return err
			}
			return json.Unmarshal([]byte(doc.Doc), &h)
		})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Time{}
		for _, x := range h.Conditions {
			if x.Since == nil {
				t.Fatalf("%s has no time", x.Type)
			}
			out[x.Type] = *x.Since
		}
		return out
	}
	first := c.t.Add(time.Minute)
	got := report(cond("ready", server.ConditionStatusTrue), cond("time", server.ConditionStatusTrue))
	if !got["ready"].Equal(first) || !got["time"].Equal(first) {
		t.Fatalf("first report: %v, want both at %v", got, first)
	}
	second := c.t.Add(time.Minute)
	got = report(cond("ready", server.ConditionStatusTrue), cond("time", server.ConditionStatusFalse), cond("services", server.ConditionStatusFalse))
	if !got["ready"].Equal(first) {
		t.Errorf("a status kept: %v, want %v", got["ready"], first)
	}
	if !got["time"].Equal(second) || !got["services"].Equal(second) {
		t.Errorf("a status changed and a new condition: %v, want %v", got, second)
	}
	got = report(cond("ready", server.ConditionStatusTrue), cond("time", server.ConditionStatusFalse), cond("services", server.ConditionStatusFalse))
	if !got["time"].Equal(second) || !got["services"].Equal(second) {
		t.Errorf("a third report: %v, want both still at %v", got, second)
	}
}

// Talos's "services" condition names the services that are not running and
// healthy, from their own states: not one finished, skipped or of an
// unknown health, nor one whose name came as a digest.
func TestOverviewTheServicesConditionNamesTheServices(t *testing.T) {
	const m = "10.0.0.1"
	svc := func(id, state, healthy, unknown string) *linkv1alpha1.ObservedObject {
		return obj(m, content.KindService, id, "state", state, "health.healthy", healthy, "health.unknown", unknown)
	}
	hidden := svc("", "Failed", "false", "false")
	hidden.Name = wireDigest("x")
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		obj(m, content.KindMember, "", "controlPlane", "true"),
		obj(m, content.KindMachineStatus, "", "stage", "running", "ready", "false", "unmetConditions[0].name", "services", "unmetConditions[1].name", "time"),
		svc("containerd", "Running", "false", "false"),
		svc("cri", "Failed", "false", "false"),
		svc("apid", "Running", "true", "false"),
		svc("udevd", "Running", "false", "true"),
		svc("machined", "Finished", "false", "false"),
		svc("ext-x", "Skipped", "false", "false"),
		hidden,
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	messages := map[string]string{}
	for _, c := range o.Health.Conditions {
		if c.Message != nil {
			messages[c.Type] = *c.Message
		} else {
			messages[c.Type] = ""
		}
	}
	if got, want := messages["services"], "not running and healthy: containerd, cri"; got != want {
		t.Errorf("services: %q, want %q", got, want)
	}
	if got := messages["time"]; got != "" {
		t.Errorf("time: %q, want no message", got)
	}
	if err := CheckObservation(o); err != nil {
		t.Errorf("the report: %v", err)
	}
}

// A component's version is its image's tag, or the version that tag begins
// with: cilium-envoy's tags carry a build number and a commit after it.
func TestOverviewAComponentVersionIsTheVersionItsTagBeginsWith(t *testing.T) {
	for image, want := range map[string]string{
		"quay.io/cilium/cilium:v1.20.5@sha256:" + sha64:                                                           "v1.20.5",
		"quay.io/cilium/cilium-envoy:v1.35.9-1767794330-db497dd19e346b39d81d7b5c0dedf6c812bcc5c9":                 "v1.35.9",
		"quay.io/cilium/cilium-envoy:v1.35.9-1767794330-db497dd19e346b39d81d7b5c0dedf6c812bcc5c9@sha256:" + sha64: "v1.35.9",
		"registry.k8s.io/coredns/coredns:v1.12.0-rc.1-extra":                                                      "v1.12.0-rc.1",
		"registry.k8s.io/pause:3.10":                                                                              "3.10",
		"registry.k8s.io/x:latest":                                                                                "",
		"registry.k8s.io/x:-v1.2":                                                                                 "",
	} {
		got := componentVersion(wireClear(image))
		switch {
		case want == "" && got != nil:
			t.Errorf("%s: %q, want none", image, *got)
		case want != "" && (got == nil || *got != want):
			t.Errorf("%s: %v, want %q", image, got, want)
		}
	}
	if imageVersion(wireClear("quay.io/cilium/cilium-envoy:v1.35.9-1767794330-db497dd")) != nil {
		t.Error("a version the hub acts on is read whole")
	}
}

const sha64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
