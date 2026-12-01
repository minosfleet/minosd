//go:build devtool

package main

import (
	"strings"
	"testing"
)

func policy(ingress string) string {
	return "apiVersion: v1\nkind: Service\nmetadata:\n  name: minosd\n---\napiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: minosd\nspec:\n  podSelector: {}\n  policyTypes:\n    - Ingress\n    - Egress\n  ingress:\n" + ingress + "  egress: []\n"
}

const (
	api  = "    - ports:\n        - protocol: TCP\n          port: http\n"
	link = "    - ports:\n        - protocol: TCP\n          port: link\n"
	ops  = "    - ports:\n        - protocol: TCP\n          port: ops\n      from:\n        - namespaceSelector:\n            matchLabels:\n              kubernetes.io/metadata.name: monitoring\n"
)

func TestWhatTheChartRendersPasses(t *testing.T) {
	for name, c := range map[string]struct {
		manifests string
		link      bool
	}{
		"the default":                 {policy(api + link), true},
		"with peers for ops":          {policy(api + link + ops), true},
		"no pod serves the link":      {policy(api + ops), false},
		"peers for the API and link":  {policy(strings.Replace(api, "port: http\n", "port: http\n      from:\n        - ipBlock:\n            cidr: 10.0.0.0/8\n", 1) + strings.Replace(link, "port: link\n", "port: link\n      from:\n        - ipBlock:\n            cidr: 198.51.100.0/24\n", 1)), true},
		"ops for pods of a namespace": {policy(api + link + strings.Replace(ops, "        - namespaceSelector:", "        - podSelector: {}\n          namespaceSelector:", 1)), true},
		"the keys in another order":   {policy(api + "    - from:\n        - podSelector: {}\n      ports:\n        - port: ops\n          protocol: TCP\n" + link), true},
		"no policy at all":            {"apiVersion: v1\nkind: Service\nmetadata:\n  name: minosd\n", true},
	} {
		if _, err := check(strings.NewReader(c.manifests), c.link); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestWhatTheChartDoesNotPromiseFails(t *testing.T) {
	anyone := "      from:\n        - ipBlock:\n            cidr: 0.0.0.0/0\n"
	for name, c := range map[string]struct {
		ingress string
		link    bool
		want    string
	}{
		"an empty rule":                            {api + link + "    - {}\n", true, "names no ports"},
		"a rule of peers without ports":            {api + link + "    - from:\n        - ipBlock:\n            cidr: 0.0.0.0/0\n", true, "names no ports"},
		"peers first, then the ops port":           {api + link + "    - from:\n        - ipBlock:\n            cidr: 0.0.0.0/0\n      ports:\n        - protocol: TCP\n          port: ops\n", true, "a peer given by ipBlock"},
		"the ops port for anyone":                  {api + link + "    - ports:\n        - protocol: TCP\n          port: ops\n", true, "to anyone"},
		"the ops port for an empty list of peers":  {api + link + "    - ports:\n        - protocol: TCP\n          port: ops\n      from: []\n", true, "not a list of peers"},
		"the ops port for an empty peer":           {api + link + "    - ports:\n        - protocol: TCP\n          port: ops\n      from:\n        - {}\n", true, "selects nothing in particular"},
		"the ops port for an address block":        {api + link + "    - ports:\n        - protocol: TCP\n          port: ops\n" + anyone, true, "a peer given by ipBlock"},
		"a selector and an address block for ops":  {api + link + strings.Replace(ops, "        - namespaceSelector:", "        - ipBlock:\n            cidr: 10.0.0.0/8\n          namespaceSelector:", 1), true, "a peer given by ipBlock"},
		"the agents' rule names the ops port":      {api + strings.Replace(link, "port: link", "port: ops", 1), true, "to anyone"},
		"two ports in the link rule":               {api + strings.Replace(link, "port: link\n", "port: link\n        - protocol: TCP\n          port: ops\n", 1), true, "opens 2 ports"},
		"a numbered port":                          {api + strings.Replace(link, "port: link", "port: 9090", 1), true, "expected TCP and one of the names"},
		"a range of ports":                         {api + strings.Replace(link, "port: link\n", "port: link\n          endPort: 9999\n", 1), true, `the key "endPort"`},
		"UDP":                                      {api + strings.Replace(link, "TCP", "UDP", 1), true, "expected TCP"},
		"no rule for the link where one serves it": {api, true, "0 for the link port; expected 1 and 1"},
		"a rule for the link where nothing serves": {api + link, false, "1 for the link port; expected 1 and 0"},
		"two rules for the link":                   {api + link + link, true, "2 for the link port"},
		"no rule for the API":                      {link, true, "0 rules for the API port"},
		"a key the chart does not write":           {api + link + "    - ports:\n        - protocol: TCP\n          port: http\n      to: []\n", true, `the key "to"`},
	} {
		_, err := check(strings.NewReader(policy(c.ingress)), c.link)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want it refused with %q", name, err, c.want)
		}
	}
	for name, manifests := range map[string]string{
		"two policies":             policy(api+link) + "---\n" + policy(api+link),
		"a policy without Ingress": strings.Replace(policy(api+link), "    - Ingress\n", "", 1),
		"no ingress list":          strings.Replace(policy(""), "  ingress:\n", "", 1),
		"not YAML":                 "kind: [NetworkPolicy\n",
	} {
		if _, err := check(strings.NewReader(manifests), true); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}
