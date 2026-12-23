package link

import (
	"context"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/store"
)

// agentIn is an agent of the record in the Kubernetes cluster that said
// names now; nil for an agent that does not say it.
func (s *stand) agentIn(clusterID string, said *[]string) *linkclient.Client {
	s.t.Helper()
	cfg := linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: clusterID, Store: &linkclient.MemoryStore{}}
	if said != nil {
		cfg.KubernetesCA = func() []string { return *said }
	}
	c, err := linkclient.New(cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(c.Close)
	return c
}

func (s *stand) kubeCA(clusterID string) (ca string) {
	s.t.Helper()
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		c, err := q.GetCluster(context.Background(), clusterID)
		ca = c.AgentKubeCa
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return ca
}

// A record is of one Kubernetes cluster: an agent of another, with a join
// token that counts, is refused, the token is not spent and the agent the
// record has stays. A CA rotated under a running agent is followed, and an
// agent that does not say its cluster is taken as before.
func TestAnAgentOfAnotherClusterDoesNotTakeARecord(t *testing.T) {
	ctx := context.Background()
	s := newStand(t)
	s.cluster("cl-1")
	ca := func(name string) []string {
		return clusterca.Digests(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)}))
	}
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	enrol := func(c *linkclient.Client) (token, error) {
		tk := s.joinToken("cl-1", time.Hour)
		return tk, c.Enrol(ctx, tk.file)
	}

	mine := ca("a")
	first := s.agentIn("cl-1", &mine)
	if _, err := enrol(first); err != nil {
		t.Fatal(err)
	}
	if got := s.kubeCA("cl-1"); got != mine[0] {
		t.Fatalf("the record is of %q, want %q", got, mine[0])
	}

	theirs := ca("b")
	other := s.agentIn("cl-1", &theirs)
	tk, err := enrol(other)
	if !errors.Is(err, linkclient.ErrOtherCluster) {
		t.Fatalf("an agent of another cluster: %v, want ErrOtherCluster", err)
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("its token is %q, want active", got)
	}
	if got := s.kubeCA("cl-1"); got != mine[0] {
		t.Errorf("the record is of %q after the refusal", got)
	}
	if s.count(RefusedOtherCluster) != 1 {
		t.Errorf("%d refusals were counted", s.count(RefusedOtherCluster))
	}
	if _, err := first.Hello(ctx, hello); err != nil {
		t.Errorf("the record's own agent after the refusal: %v", err)
	}

	// The same token, brought to the right cluster, counts.
	if err := s.agentIn("cl-1", &mine).Enrol(ctx, tk.file); err != nil {
		t.Errorf("the token in the right cluster: %v", err)
	}

	// The owner rotates the CA under a running agent.
	now := ca("a")
	running := s.agentIn("cl-1", &now)
	if _, err := enrol(running); err != nil {
		t.Fatal(err)
	}
	now = ca("c")
	if _, err := running.Hello(ctx, hello); err != nil {
		t.Fatal(err)
	}
	if _, err := enrol(s.agentIn("cl-1", &now)); err != nil {
		t.Errorf("after the rotation, attached again: %v", err)
	}
	if _, err := enrol(s.agentIn("cl-1", &mine)); !errors.Is(err, linkclient.ErrOtherCluster) {
		t.Errorf("a cluster with the CA of before the rotation: %v", err)
	}

	// An agent before this field says nothing, and forgets nothing.
	if _, err := enrol(s.agentIn("cl-1", nil)); err != nil {
		t.Errorf("an agent that does not say its cluster: %v", err)
	}
	if got := s.kubeCA("cl-1"); got != now[0] {
		t.Errorf("the record is of %q after an agent that says nothing, want %q", got, now[0])
	}
}
