package observe

import (
	"context"
	"errors"
	"net/netip"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// KubeTimeout is the longest a request for the digest key Secret may take.
const KubeTimeout = 30 * time.Second

// InClusterSecrets returns the client for the Secrets of one namespace, with
// the service account of the pod this process runs in. The agent's Role
// lets that account get and update one Secret by name, and nothing else.
func InClusterSecrets(namespace string) (SecretClient, error) {
	if namespace == "" {
		return nil, errors.New("observe: no namespace for the digest key Secret")
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("observe: this process does not run in a pod with a service account")
	}
	// The key store asks for one small object: an API server that does not
	// answer must not hold a pass for ever.
	cfg.Timeout = KubeTimeout
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("observe: no Kubernetes client can be made from the pod's service account")
	}
	return cs.CoreV1().Secrets(namespace), nil
}

// InClusterNodes returns the lister of the cluster's Nodes, with the
// service account of the pod this process runs in. The observe agent's
// ClusterRole lets that account list Nodes and nothing else of them; of
// each Node the name and the InternalIP addresses are kept.
func InClusterNodes() (NodeLister, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("observe: this process does not run in a pod with a service account")
	}
	cfg.Timeout = KubeTimeout
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("observe: no Kubernetes client can be made from the pod's service account")
	}
	return NodesOf(cs), nil
}

// NodesOf is the lister of the Nodes cs reads.
func NodesOf(cs kubernetes.Interface) NodeLister { return kubeNodes{cs: cs} }

// kubeNodes lists Nodes through client-go.
type kubeNodes struct {
	cs kubernetes.Interface
}

func (k kubeNodes) ListNodes(ctx context.Context) ([]KubeNode, error) {
	return listKubeNodes(ctx, k.cs)
}

// listKubeNodes reads the Nodes, at most DefaultMaxMachines+1 of them (one
// more than the agent reads, so that a longer list is told), from the API
// server's cache.
func listKubeNodes(ctx context.Context, cs kubernetes.Interface) ([]KubeNode, error) {
	list, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0", Limit: DefaultMaxMachines + 1})
	if err != nil {
		return nil, err
	}
	out := make([]KubeNode, 0, len(list.Items))
	for _, n := range list.Items {
		k := KubeNode{Name: n.Name}
		for _, a := range n.Status.Addresses {
			if a.Type != corev1.NodeInternalIP {
				continue
			}
			if ip, err := netip.ParseAddr(a.Address); err == nil {
				k.InternalIPs = append(k.InternalIPs, ip)
			}
		}
		out = append(out, k)
	}
	return out, nil
}
