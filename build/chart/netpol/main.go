//go:build devtool

// Command netpol holds the NetworkPolicy that the chart renders to what the
// chart promises about it. make chart-check runs it for every values file:
//
//	helm template ... | go run -tags devtool ./build/chart/netpol -link=true
//
// It reads rendered manifests on standard input, as YAML, and fails unless
// the one NetworkPolicy among them (none is fine: the policy can be switched
// off) has exactly these ingress rules:
//
//   - every rule names its ports: one port, TCP, by the name of a container
//     port of the hub. A rule without ports opens every port.
//   - one rule for the API port, "http", from anyone or from the peers given;
//   - with -link=true one rule for the port of the agent link, "link", and
//     with -link=false none; the link port is in no other rule;
//   - the port of health and metrics, "ops", only in rules that name peers,
//     each of them a pod selector, a namespace selector or both: never an
//     address block, and never anyone.
//
// It reads the policy as data, not as lines of text: a rule written as
// "- {}" or with its keys in another order is the same rule.
//
// It is a development command: it builds only under the tag devtool, so
// that ship-check sees no command but the shipped ones.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

func main() {
	link := flag.Bool("link", false, "whether a pod of the release serves the agent link")
	flag.Parse()
	summary, err := check(os.Stdin, *link)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(summary)
}

// check reads the manifests and returns what it found, or why the policy is
// not what the chart promises.
func check(manifests io.Reader, link bool) (string, error) {
	var policies []map[string]any
	dec := yaml.NewDecoder(manifests)
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the manifests are not YAML: %w", err)
		}
		if doc["kind"] == "NetworkPolicy" {
			policies = append(policies, doc)
		}
	}
	switch len(policies) {
	case 0:
		return "no NetworkPolicy", nil
	case 1:
	default:
		return "", fmt.Errorf("%d NetworkPolicies, expected one", len(policies))
	}
	spec, ok := policies[0]["spec"].(map[string]any)
	if !ok {
		return "", errors.New("the policy has no spec")
	}
	types, _ := spec["policyTypes"].([]any)
	if !slices.Contains(types, any("Ingress")) {
		return "", errors.New("the policy does not list Ingress in policyTypes: it would restrict no ingress")
	}
	rules, ok := spec["ingress"].([]any)
	if !ok {
		return "", errors.New("the policy has no list of ingress rules")
	}
	count := map[string]int{}
	for i, r := range rules {
		port, err := checkRule(r)
		if err != nil {
			return "", fmt.Errorf("ingress rule %d: %w", i+1, err)
		}
		count[port]++
	}
	wantLink := 0
	if link {
		wantLink = 1
	}
	if count["http"] != 1 || count["link"] != wantLink {
		return "", fmt.Errorf("%d rules for the API port and %d for the link port; expected 1 and %d", count["http"], count["link"], wantLink)
	}
	return fmt.Sprintf("NetworkPolicy ingress: API 1, link %d, ops (selected peers only) %d", count["link"], count["ops"]), nil
}

// checkRule returns the one port a rule opens.
func checkRule(r any) (string, error) {
	rule, ok := r.(map[string]any)
	if !ok {
		return "", errors.New("not a mapping")
	}
	for key := range rule {
		if key != "ports" && key != "from" {
			return "", fmt.Errorf("the key %q is none the chart writes", key)
		}
	}
	ports, _ := rule["ports"].([]any)
	if len(ports) == 0 {
		return "", errors.New("it names no ports, so it opens every port of the pod")
	}
	if len(ports) != 1 {
		return "", fmt.Errorf("it opens %d ports; each rule of the chart opens one", len(ports))
	}
	port, ok := ports[0].(map[string]any)
	if !ok {
		return "", errors.New("its port is not a mapping")
	}
	for key := range port {
		if key != "port" && key != "protocol" {
			return "", fmt.Errorf("its port has the key %q, which the chart does not write", key)
		}
	}
	name, _ := port["port"].(string)
	if port["protocol"] != "TCP" || !slices.Contains([]string{"http", "link", "ops"}, name) {
		return "", fmt.Errorf("its port is %v/%v; expected TCP and one of the names http, link and ops", port["protocol"], port["port"])
	}
	from, hasFrom := rule["from"]
	peers, isList := from.([]any)
	if hasFrom && (!isList || len(peers) == 0) {
		// An empty or missing "from" means anyone; the chart leaves the
		// key out for that, and an empty one is not what it writes.
		return "", errors.New(`its "from" is not a list of peers`)
	}
	if name != "ops" {
		return name, nil
	}
	if len(peers) == 0 {
		return "", errors.New("it opens the ops port, which has no authentication, to anyone")
	}
	for _, p := range peers {
		peer, ok := p.(map[string]any)
		if !ok || len(peer) == 0 {
			return "", errors.New("it opens the ops port to a peer that selects nothing in particular")
		}
		var other []string
		for key := range peer {
			if key != "podSelector" && key != "namespaceSelector" {
				other = append(other, key)
			}
		}
		if len(other) > 0 {
			slices.Sort(other)
			return "", fmt.Errorf("it opens the ops port to a peer given by %s; expected pod and namespace selectors only", strings.Join(other, ", "))
		}
	}
	return name, nil
}
