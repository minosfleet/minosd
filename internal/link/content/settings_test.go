package content

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/settingrule"
)

func clearV(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

func digestV() *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: bytes.Repeat([]byte{7}, 32)}}
}

func withheldV(w linkv1alpha1.Withheld) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: w}}
}

func settingsObject(kind string, fields ...*linkv1alpha1.ObservedField) []*linkv1alpha1.ObservedObject {
	return []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: kind, Fields: fields}}
}

func sf(path, setting string, v *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedField {
	return &linkv1alpha1.ObservedField{Path: path, Setting: setting, Value: v}
}

// TestTheHubTakesWellFormedSettings: every kind in its form.
func TestTheHubTakesWellFormedSettings(t *testing.T) {
	objects := settingsObject("settings/v1alpha1",
		sf("cluster.apiServer.extraArgs{=feature-gates}", "text", digestV()),
		sf("machine.features.kubePrism.enabled", "bool", clearV("true")),
		sf("machine.features.kubePrism.port", "number", clearV("7445")),
		sf("machine.kubelet.extraArgs{#0123456789abcdef0123456789abcdef}", "text", digestV()),
		sf("machine.nodeLabels{=team}", "label", clearV("payments")),
		sf("machine.nodeTaints{=dedicated}", "taint", clearV("gpu:NoSchedule")),
		sf("machine.registries.config{=registry.example.com:5000}.auth.password", "secret", withheldV(linkv1alpha1.Withheld_WITHHELD_SECRET)),
		sf("machine.time.bootTimeout", "duration", clearV("2m30s")),
		sf("machine.time.servers", "list", digestV()),
	)
	objects = append(objects, settingsObject("settings/KubeNodeConfig", sf("labels{=zone}", "label", clearV("a")), sf("taints{=gpu}", "taint", clearV(":NoExecute")))...)
	// A machine with nothing set says so with an empty object.
	objects = append(objects, &linkv1alpha1.ObservedObject{Machine: "10.0.0.2", Kind: "settings/v1alpha1"})
	if err := Check(objects, []*linkv1alpha1.Problem{{Machine: "10.0.0.1", What: WhatSettings, Code: "too-many"}}); err != nil {
		t.Fatal(err)
	}
}

// TestTheHubRefusesSettingsOutOfForm: each rule of checkSettings, broken
// once, refused for that rule.
func TestTheHubRefusesSettingsOutOfForm(t *testing.T) {
	many := make([]*linkv1alpha1.ObservedField, MaxSettingsFields+1)
	for i := range many {
		many[i] = sf(fmt.Sprintf("machine.sysctls{=k%05d}", i), "text", digestV())
	}
	v1 := func(fields ...*linkv1alpha1.ObservedField) []*linkv1alpha1.ObservedObject {
		return settingsObject("settings/v1alpha1", fields...)
	}
	cases := []struct {
		name    string
		objects []*linkv1alpha1.ObservedObject
		rule    string
	}{
		{"an unknown kind of setting", v1(sf("machine.nodeLabels{=team}", "word", clearV("payments"))), "a kind of setting the hub does not know"},
		{"no kind of setting", v1(sf("machine.nodeLabels{=team}", "", clearV("payments"))), "a kind of setting the hub does not know"},
		{"free text in clear", v1(sf("machine.kubelet.extraArgs{=max-pods}", "text", clearV("110"))), "a kind that is never in clear"},
		{"a list in clear", v1(sf("machine.time.servers", "list", clearV("10.0.0.53"))), "a kind that is never in clear"},
		{"a label out of form", v1(sf("machine.nodeLabels{=team}", "label", clearV("pay ments!"))), "not in the form of its kind"},
		{"a number out of form", v1(sf("machine.features.kubePrism.port", "number", clearV("0x1d1d"))), "not in the form of its kind"},
		{"a bool out of form", v1(sf("machine.features.kubePrism.enabled", "bool", clearV("yes"))), "not in the form of its kind"},
		{"a duration out of form", v1(sf("machine.time.bootTimeout", "duration", clearV("soon"))), "not in the form of its kind"},
		{"an address out of form", v1(sf("machine.time.bootTimeout", "address", clearV("010.0.0.1"))), "not in the form of its kind"},
		{"an enum of two words", v1(sf("machine.features.nodeAddressSortAlgorithm", "enum", clearV("two words"))), "not in the form of its kind"},
		{"a label value under extra arguments", v1(sf("machine.kubelet.extraArgs{=node-labels}", "label", clearV("payments"))), "outside the node's labels and taints"},
		{"a label value at an image", v1(sf("machine.kubelet.image", "label", clearV("payments"))), "outside the node's labels and taints"},
		{"a taint value under the labels", v1(sf("machine.nodeLabels{=team}", "taint", clearV("gpu:NoSchedule"))), "outside the node's labels and taints"},
		{"a label value under the annotations", settingsObject("settings/KubeNodeConfig", sf("annotations{=a}", "label", clearV("x"))), "outside the node's labels and taints"},
		{"a bool under sysctls", v1(sf("machine.sysctls{=a}", "bool", clearV("true"))), "under extra arguments, sysctls"},
		{"a number under sysfs", v1(sf("machine.sysfs{=a}", "number", clearV("1"))), "under extra arguments, sysctls"},
		{"an enum under the annotations", v1(sf("machine.nodeAnnotations{=a}", "enum", clearV("x"))), "under extra arguments, sysctls"},
		{"an enum at a field named for a secret", v1(sf("machine.registries.config{=r.io}.auth.password", "enum", clearV("hunter2"))), "whose name says it is a secret"},
		{"a secret as a digest", v1(sf("machine.time.bootTimeout", "secret", digestV())), "a digest of a kind that is not one"},
		{"a digest of a clear kind", v1(sf("machine.nodeLabels{=team}", "label", digestV())), "a digest of a kind that is not one"},
		{"key material in clear", v1(sf("machine.features.nodeAddressSortAlgorithm", "enum", clearV("LS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0t"))), "the form of key material"},
		{"key material in a path", v1(sf("machine.sysctls{=LS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0t}", "text", digestV())), "a path that has the form of key material"},
		{"a path not settable", v1(sf("cluster.secret", "text", digestV())), "may not change on any line"},
		{"a denied argument", v1(sf("cluster.apiServer.extraArgs{=etcd-servers}", "text", digestV())), "may not change on any line"},
		{"an argument that locks out", v1(sf("cluster.apiServer.extraArgs{=bind-address}", "text", digestV())), "may not change on any line"},
		{"the environment", v1(sf("machine.env{=TOKEN}", "text", digestV())), "may not change on any line"},
		{"a path out of form", v1(sf("machine.nodeLabels[0]", "text", digestV())), "not in the form of a setting"},
		{"a key out of form", v1(sf("machine.nodeLabels{=a b}", "label", clearV("x"))), "not in the form of a setting"},
		{"a document without settings", settingsObject("settings/HostnameConfig", sf("hostname", "text", digestV())), "settings of a document the hub does not know"},
		{"a name on settings", []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "settings/v1alpha1", Name: clearV("x")}}, "a name on a kind that has none"},
		{"unsorted fields", v1(sf("machine.nodeLabels{=b}", "label", clearV("x")), sf("machine.nodeLabels{=a}", "label", clearV("x"))), "not sorted by path"},
		{"more settings than an agent sends", v1(many...), "more than 1024 settings"},
		{"a kind of setting on a config", []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "talos/version", Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Setting: "bool", Value: clearV("v1.14.5")}}}}, "a kind of setting outside the settings"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Check(c.objects, nil)
			switch {
			case err == nil:
				t.Fatal("taken")
			case !strings.Contains(err.Error(), c.rule):
				t.Fatalf("refused for another rule: %v; want %q", err, c.rule)
			case strings.Contains(err.Error(), "payments") || strings.Contains(err.Error(), "hunter2"):
				t.Fatalf("the refusal quotes a value: %v", err)
			}
		})
	}
}

// TestSettingPaths: the grammar of a setting's path.
func TestSettingPaths(t *testing.T) {
	good := map[string]string{
		"machine.nodeLabels{=team}":                           "machine nodeLabels team",
		"machine.registries.config{=r.io:5000}.auth.username": "machine registries config r.io:5000 auth username",
		"labels{#0123456789abcdef0123456789abcdef}":           "labels #0123456789abcdef0123456789abcdef",
	}
	for p, want := range good {
		names, ok := SettingPath(p)
		if !ok || strings.Join(names, " ") != want {
			t.Errorf("%s: %v %v, want %s", p, names, ok, want)
		}
	}
	for _, p := range []string{"", "{=a}", "machine..x", "machine.x{=}", "machine.x{=a", "machine.x[0]", "machine.x{#00}", "machine.x{=a}y", ".machine"} {
		if _, ok := SettingPath(p); ok {
			t.Errorf("%q: taken", p)
		}
	}
}

// TestTheTwoRulesOfKeyMaterialAgree: the agent's rule (settingrule) knows
// every form of key material this package knows.
func TestTheTwoRulesOfKeyMaterialAgree(t *testing.T) {
	for _, form := range keyMaterial {
		if !settingrule.HasKeyMaterial("x" + string(form) + "y") {
			t.Errorf("settingrule does not know %q", form)
		}
	}
}

// The name rule the settings are held to beside the list: a field named
// for a secret, also under a map key.
func TestASettingNamedForASecretIsKnown(t *testing.T) {
	for _, p := range []string{"machine.registries.config{=r.io}.auth.password", "machine.network.wireguard.privateKey", "cluster.token"} {
		if !namesSecret(p) {
			t.Errorf("%s is not named for a secret", p)
		}
	}
	if namesSecret("machine.registries.config{=r.io}.auth.username") {
		t.Error("a user name is named for a secret")
	}
}

// An agent of an earlier release reports as settings the fields that this
// release's engine no longer changes (a registry's configuration, pods, log
// destinations, the kubelet's extra and credential provider configuration);
// the hub takes them, so that a released agent's snapshot is not refused.
func TestTheHubTakesWhatEarlierAgentsReportAsSettings(t *testing.T) {
	v1 := func(fields ...*linkv1alpha1.ObservedField) []*linkv1alpha1.ObservedObject {
		return settingsObject("settings/v1alpha1", fields...)
	}
	for name, f := range map[string]*linkv1alpha1.ObservedField{
		"a registry's user name":     sf("machine.registries.config{=r.io:5000}.auth.username", "text", digestV()),
		"a registry's password":      sf("machine.registries.config{=r.io:5000}.auth.password", "secret", withheldV(linkv1alpha1.Withheld_WITHHELD_SECRET)),
		"a registry's TLS":           sf("machine.registries.config{=r.io:5000}.tls.insecureSkipVerify", "bool", clearV("true")),
		"pods":                       sf("machine.pods", "list", digestV()),
		"log destinations":           sf("machine.logging.destinations", "list", digestV()),
		"the kubelet's extra config": sf("machine.kubelet.extraConfig{=maxPods}", "text", digestV()),
		"a credential provider":      sf("machine.kubelet.credentialProviderConfig{=kind}", "text", digestV()),
	} {
		t.Run(name, func(t *testing.T) {
			if err := Check(v1(f), nil); err != nil {
				t.Errorf("an earlier agent's setting is refused: %v", err)
			}
		})
	}
	// What no agent ever reported stays refused.
	if err := Check(v1(sf("machine.env{=TOKEN}", "text", digestV())), nil); err == nil {
		t.Error("the environment is taken as a setting")
	}
}
