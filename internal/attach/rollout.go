package attach

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// rolloutWait bounds how long a switch of the mode waits for the agent's
// Deployment to roll out; Access.RolloutWait replaces it when set.
const rolloutWait = 5 * time.Minute

// rolloutPoll is how often the wait reads the Deployment and its pods.
var rolloutPoll = 2 * time.Second

// revisionAnnotation is where the Deployment controller writes the
// revision of a Deployment and of each of its ReplicaSets: the ReplicaSet
// of the current template carries the Deployment's own.
const revisionAnnotation = "deployment.kubernetes.io/revision"

// agentSelector selects the agent's ReplicaSets and pods, as the
// Deployment's selector does.
const agentSelector = "app.kubernetes.io/name=" + AgentName

// rollout is what a switch of the mode reads to know that every pod of
// the agent runs the Deployment's current template.
type rollout struct {
	generation, observed       int64
	want                       int64 // spec.replicas
	replicas, updated, ready   int64 // status: all pods, of the current template, available of those
	current                    string
	old                        []string // pods of another ReplicaSet of the Deployment, by name
	noCurrent, revisionUnknown bool
}

// done reports whether the rollout is over: the controller has seen the
// Deployment's last change, every replica runs the current template and is
// available, and no pod of an older ReplicaSet is left, not even one that
// is stopping (it may still hold the agent's Lease).
func (r *rollout) done() bool {
	// A Deployment that names no revision finds no current ReplicaSet:
	// noCurrent holds it too.
	return !r.noCurrent && r.observed >= r.generation &&
		r.updated == r.want && r.replicas == r.updated && r.ready == r.updated && len(r.old) == 0
}

// left says what keeps the rollout from being over.
func (r *rollout) left() string {
	var parts []string
	switch {
	case r.revisionUnknown:
		parts = append(parts, "the Deployment names no revision of its template")
	case r.observed < r.generation:
		parts = append(parts, "the Deployment controller has not yet seen the Deployment's last change")
	case r.noCurrent:
		parts = append(parts, "no ReplicaSet of the Deployment's current template is there yet")
	}
	if r.updated != r.want {
		parts = append(parts, fmt.Sprintf("%d of %d pods run the current template", r.updated, r.want))
	}
	if r.ready != r.updated {
		parts = append(parts, fmt.Sprintf("%d of those are available", r.ready))
	}
	if len(r.old) > 0 {
		parts = append(parts, "pods of an older template are left: "+strings.Join(r.old, ", "))
	} else if r.replicas > r.updated {
		parts = append(parts, fmt.Sprintf("%d pods of an older template are left", r.replicas-r.updated))
	}
	if len(parts) == 0 {
		return "nothing the wait could name"
	}
	return strings.Join(parts, "; ")
}

// readRollout reads the agent's Deployment and its ReplicaSets and pods.
func (a *Access) readRollout(ctx context.Context) (*rollout, error) {
	out, err := a.kubectl(ctx, nil, "get", "deployments.v1.apps", AgentName, "--namespace", Namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, fmt.Errorf("the agent's Deployment %s/%s is not in the cluster", Namespace, AgentName)
	}
	var d struct {
		Kind     string `json:"kind"`
		Metadata struct {
			Name        string            `json:"name"`
			Generation  int64             `json:"generation"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int64 `json:"replicas"`
		} `json:"spec"`
		Status struct {
			ObservedGeneration int64 `json:"observedGeneration"`
			Replicas           int64 `json:"replicas"`
			UpdatedReplicas    int64 `json:"updatedReplicas"`
			AvailableReplicas  int64 `json:"availableReplicas"`
		} `json:"status"`
	}
	if err := decodeOne(out, &d); err != nil || d.Kind != "Deployment" || d.Metadata.Name != AgentName {
		return nil, errAnswer("the agent's Deployment")
	}
	r := &rollout{generation: d.Metadata.Generation, observed: d.Status.ObservedGeneration, want: 1,
		replicas: d.Status.Replicas, updated: d.Status.UpdatedReplicas, ready: d.Status.AvailableReplicas}
	if d.Spec.Replicas != nil {
		r.want = *d.Spec.Replicas
	}
	revision := d.Metadata.Annotations[revisionAnnotation]
	if revision == "" {
		r.revisionUnknown = true
	}

	out, err = a.kubectl(ctx, nil, "get", "replicasets.v1.apps,pods.v1.", "--namespace", Namespace, "--selector", agentSelector, "-o", "json")
	if err != nil {
		return nil, err
	}
	var l struct {
		Items []struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name            string            `json:"name"`
				Annotations     map[string]string `json:"annotations"`
				OwnerReferences []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &l); err != nil {
		return nil, errAnswer("the agent's ReplicaSets and pods")
	}
	ours := map[string]bool{} // the Deployment's ReplicaSets
	for _, it := range l.Items {
		if it.Kind != "ReplicaSet" {
			continue
		}
		for _, o := range it.Metadata.OwnerReferences {
			if o.Kind == "Deployment" && o.Name == AgentName {
				ours[it.Metadata.Name] = true
				if revision != "" && it.Metadata.Annotations[revisionAnnotation] == revision {
					r.current = it.Metadata.Name
				}
			}
		}
	}
	r.noCurrent = r.current == ""
	for _, it := range l.Items {
		if it.Kind != "Pod" {
			continue
		}
		// A pod that has ended runs no code of any mode: one of an older
		// template stays Completed after a clean shutdown of its node
		// (a reboot, an upgrade) until it is deleted, and is not left.
		// A pod being deleted still runs until it is gone, and is.
		if it.Status.Phase == "Succeeded" || it.Status.Phase == "Failed" {
			continue
		}
		for _, o := range it.Metadata.OwnerReferences {
			if o.Kind == "ReplicaSet" && ours[o.Name] && o.Name != r.current {
				r.old = append(r.old, it.Metadata.Name)
			}
		}
	}
	sort.Strings(r.old)
	return r, nil
}

// waitRollout waits, within its bound, until every pod of the agent runs
// the Deployment's current template (the mode just written) and no pod of
// an older one is left. When the bound passes it fails, naming what is left
// and the commands to look and to finish; what says what was done and what
// stays.
func (a *Access) waitRollout(ctx context.Context, mode, what string, w io.Writer) error {
	bound := rolloutBound(a.RolloutWait)
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	var last *rollout
	var lastErr error
	for {
		r, err := a.readRollout(ctx)
		switch {
		case err == nil && r.done():
			fmt.Fprintf(w, "every pod of the agent runs the %s mode's template (%d of %d available), and no pod of an older template is left\n", mode, r.ready, r.want)
			return nil
		case err == nil:
			last, lastErr = r, nil
		case ctx.Err() == nil:
			lastErr = err
		}
		t := time.NewTimer(rolloutPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			state := "it could not be read"
			switch {
			case lastErr != nil:
				state = "the last read failed: " + lastErr.Error()
			case last != nil:
				state = last.left()
			}
			return fmt.Errorf("the agent's pods do not all run the %s mode's template after %s: %s. %s. Look with %s; wait for the rest with %s",
				mode, bound, state, what,
				a.command("--namespace", Namespace, "get", "pods", "--selector", agentSelector, "-o", "wide"),
				a.command("--namespace", Namespace, "rollout", "status", "deployment/"+AgentName, "--timeout=10m"))
		case <-t.C:
		}
	}
}

// rolloutBound is the wait's bound: set, or five minutes.
func rolloutBound(set time.Duration) time.Duration {
	if set > 0 {
		return set
	}
	return rolloutWait
}
