package compare

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	cfgdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The leak probe, on what goes on the wire: every value the redaction
// changes on the machine, and a marker planted in every string the owner
// set by hand, is searched in the encoded reports of many intents,
// including ones that touch the places of those values. None may be there.
func TestNoValueOfTheMachineLeavesInAReport(t *testing.T) {
	own := `machine:
  nodeLabels:
    minosd.io/probe: MARKER-LABEL-7f3a
  kubelet:
    extraArgs:
      node-ip: MARKER-ARG-1c9e
  certSANs:
    - marker-san-5d2b.example
  sysctls:
    kernel.domainname: MARKER-SYSCTL-88aa
`
	markers := []string{"MARKER-LABEL-7f3a", "MARKER-ARG-1c9e", "marker-san-5d2b", "MARKER-SYSCTL-88aa"}
	all := []string{
		"machine:\n  certSANs:\n    - other.example\n",
		"machine:\n  sysctls:\n    kernel.domainname: other\n",
		"machine:\n  sysctls: !remove\n",
		"cluster:\n  network:\n    dnsDomain: other.local\n",
	}
	of := map[string][]string{
		"1.13": {"machine:\n  nodeLabels:\n    minosd.io/probe: other\n", "machine:\n  kubelet:\n    extraArgs:\n      node-ip: 10.0.0.1\n"},
		"1.14": {"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/probe: other\n",
			"apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  node-ip: 10.0.0.2\n"},
	}
	for _, line := range []string{"1.13", "1.14"} {
		patch := ownFor(line, own)
		machines := lineCluster(t, line, patch, patch, patch)
		var secrets []secret
		for _, m := range machines {
			secrets = append(secrets, secretValues(t, m)...)
			for _, marker := range markers {
				if !bytes.Contains(m, []byte(marker)) {
					t.Fatalf("%s: the marker %s was not planted", line, marker)
				}
			}
		}
		if len(secrets) < 5 {
			t.Fatalf("%s: only %d values are redacted; the probe would prove little", line, len(secrets))
		}
		p := settingsPass(machines, lineTags[line])
		for _, text := range append(append([]string{""}, all...), of[line]...) {
			got := p.Compare(context.Background(), settingsIntent(line, text, nil), settingsAddrs)
			if len(got) != len(machines) {
				t.Fatalf("%s: %q: %d reports", line, text, len(got))
			}
			for _, rep := range got {
				if rep.NotCompared || len(rep.Paths) == 0 {
					t.Errorf("%s: %q: %s says nothing: %+v", line, text, rep.Machine, rep)
				}
				wire := encoded(t, rep.Paths)
				for _, s := range secrets {
					if bytes.Contains(wire, []byte(s.value)) {
						t.Errorf("%s: the value at %s left in a report of %q", line, s.path, text)
					}
				}
				for _, m := range markers {
					if bytes.Contains(wire, []byte(m)) {
						t.Errorf("%s: the marker %s left in a report of %q", line, m, text)
					}
				}
			}
		}
	}
}

// ownFor is the owner's hand-set values for a line: on 1.14 the kubelet's
// arguments and the labels live in their own documents.
func ownFor(line, own string) string {
	if line == "1.13" {
		return own
	}
	return strings.Replace(strings.Replace(own, "  nodeLabels:\n    minosd.io/probe: MARKER-LABEL-7f3a\n", "", 1),
		"  kubelet:\n    extraArgs:\n      node-ip: MARKER-ARG-1c9e\n", "", 1) +
		"---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/probe: MARKER-LABEL-7f3a\n" +
		"---\napiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  node-ip: MARKER-ARG-1c9e\n"
}

// encoded is what the link would carry for the results.
func encoded(t *testing.T, got []linkclient.PathResult) []byte {
	t.Helper()
	req := &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: "10.0.0.1", IntentVersion: 1,
		IntentDigest: "sha256:" + strings.Repeat("0", 64), TalosVersion: "v1.14.5"}
	for _, p := range got {
		req.Paths = append(req.Paths, &linkv1alpha1.IntentPathResult{Document: p.Document, Path: p.Path,
			State: linkv1alpha1.IntentPathState(p.State), Message: p.Message})
	}
	b, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, []byte(fmt.Sprintf("%+v", got))...)
}

type secret struct{ path, value string }

// secretValues are the leaves of a configuration whose value the
// machinery's redaction changes, paired leaf by leaf (values of eight
// bytes or more, as in the trial).
func secretValues(t *testing.T, raw []byte) []secret {
	t.Helper()
	cfg, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	red := cfg.RedactSecrets("REDACTED")
	od, rd := cfg.Documents(), red.Documents()
	if len(od) != len(rd) {
		t.Fatal("the redaction changed the number of documents")
	}
	var out []secret
	for i := range od {
		a, b := encodeAny(t, od[i]), encodeAny(t, rd[i])
		pair(a, b, od[i].Kind(), &out)
	}
	return out
}

func encodeAny(t *testing.T, d cfgdoc.Document) any {
	t.Helper()
	b, err := encoder.NewEncoder(d, encoder.WithComments(encoder.CommentsDisabled)).Encode()
	if err != nil {
		t.Fatal(err)
	}
	var m any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func pair(a, b any, path string, out *[]secret) {
	switch at := a.(type) {
	case map[string]any:
		bt, _ := b.(map[string]any)
		for k := range at {
			pair(at[k], bt[k], path+"."+k, out)
		}
	case []any:
		bt, _ := b.([]any)
		for i := range at {
			if i < len(bt) {
				pair(at[i], bt[i], fmt.Sprintf("%s[%d]", path, i), out)
			}
		}
	case string:
		if bs, _ := b.(string); bs != at && len(at) >= 8 {
			*out = append(*out, secret{path, at})
		}
	}
}
