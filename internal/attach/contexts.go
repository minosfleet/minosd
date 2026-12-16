package attach

import (
	"context"
	"fmt"
	"os"
	"sort"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"k8s.io/client-go/tools/clientcmd"
)

// The contexts of the owner's files, for the attach line's wizard to list:
// names and addresses, nothing of a credential.

// KubeContext is one context of a kubeconfig file.
type KubeContext struct {
	Name   string
	Server string // the API server's address, "" when the context names no cluster of the file
}

// TalosContext is one context of a talosconfig file.
type TalosContext struct {
	Name      string
	Endpoints []string
}

// KubeContexts lists the contexts of one kubeconfig file, by name. Only
// that file is read.
func KubeContexts(kubeconfig string) ([]KubeContext, error) {
	loaded, err := (&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig}).Load()
	if err != nil {
		return nil, fmt.Errorf("the kubeconfig %s cannot be read", kubeconfig)
	}
	var out []KubeContext
	for name, c := range loaded.Contexts {
		k := KubeContext{Name: name}
		if c != nil {
			if cl, ok := loaded.Clusters[c.Cluster]; ok && cl != nil {
				k.Server = cl.Server
			}
		}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// TalosContexts lists the contexts of one talosconfig file, by name.
func TalosContexts(talosconfig string) ([]TalosContext, error) {
	raw, err := os.ReadFile(talosconfig)
	if err != nil {
		return nil, fmt.Errorf("the talosconfig %s cannot be read", talosconfig)
	}
	cfg, err := clientconfig.FromBytes(raw)
	clear(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not a talosconfig", talosconfig)
	}
	var out []TalosContext
	for name, c := range cfg.Contexts {
		t := TalosContext{Name: name}
		if c != nil {
			t.Endpoints = append(t.Endpoints, c.Endpoints...)
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Overview reads what the wizard shows of the cluster before it asks
// whether it is the one: the machines and the control plane's line. It is
// the read attach makes first; nothing changes.
func (a *Access) Overview(ctx context.Context) (*Facts, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	return a.readFacts(ctx)
}
