package attach

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/minosfleet/minosd/internal/api/ids"
)

// ErrNoAgentClusterID says that the cluster holds no agent of attach's
// that names its cluster id: it was never attached with minosctl, or its
// agent is gone already.
var ErrNoAgentClusterID = errors.New("the cluster holds no Deployment " + Namespace + "/" + AgentName + " of attach's that names its cluster id")

// ErrAgentClusterIDUnread says that the cluster holds attach's Deployment of
// the agent and its cluster id cannot be read from it (other than one
// container, no id, two, or one not of the hub's form): an agent may run
// there for some record, and nothing tells which.
var ErrAgentClusterIDUnread = errors.New("the Deployment " + Namespace + "/" + AgentName + " of attach's in the cluster does not name one cluster id in one container: whose agent it is cannot be read")

// AgentClusterID returns the cluster id the agent of this cluster was
// started with: the --cluster-id argument of attach's Deployment, read by
// its kind, name and namespace. Only a Deployment that carries attach's mark,
// with one container that names one id of the hub's form, is believed; no
// such Deployment is ErrNoAgentClusterID, and attach's Deployment of any
// other shape ErrAgentClusterIDUnread. It tells clusters apart for the
// owner; it is not proof of anything, as the Deployment is an object of
// the cluster.
func (a *Access) AgentClusterID(ctx context.Context) (string, error) {
	if err := a.check(); err != nil {
		return "", err
	}
	out, err := a.kubectl(ctx, nil, "get", "deployments.v1.apps", AgentName, "--namespace", Namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return "", ErrNoAgentClusterID
	}
	var d struct {
		Kind     string     `json:"kind"`
		Metadata objectMeta `json:"metadata"`
		Spec     struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string   `json:"name"`
						Args []string `json:"args"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := decodeOne(out, &d); err != nil || d.Kind != "Deployment" || d.Metadata.Name != AgentName || d.Metadata.Namespace != Namespace {
		return "", errors.New("what kubectl printed about the agent's Deployment cannot be read")
	}
	if d.Metadata.Labels[LabelManagedBy] != ManagedBy {
		return "", ErrNoAgentClusterID
	}
	if len(d.Spec.Template.Spec.Containers) != 1 {
		return "", ErrAgentClusterIDUnread
	}
	id := ""
	for _, arg := range d.Spec.Template.Spec.Containers[0].Args {
		v, ok := strings.CutPrefix(arg, "--cluster-id=")
		if !ok {
			continue
		}
		if id != "" || !ids.Cluster(v) {
			return "", ErrAgentClusterIDUnread
		}
		id = v
	}
	if id == "" {
		return "", ErrAgentClusterIDUnread
	}
	return id, nil
}
