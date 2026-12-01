package observe

import (
	"errors"
	"time"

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
