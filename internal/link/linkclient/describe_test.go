package linkclient

import (
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/describe"
	linkv1 "github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The largest intent a description renders to is one the agent reads: the
// most layers, each with the longest id, key and resolved address a match
// layer can carry, and the text the bound leaves them.
func TestTheAgentReadsTheLargestRenderedIntent(t *testing.T) {
	n := describe.MaxIntentLayers
	text := (describe.MaxIntentAnswer - n*describe.IntentLayerFrame) / n
	digest := "sha256:" + strings.Repeat("f", 64)
	layers := make([]*linkv1.IntentLayer, n)
	for i := range layers {
		layers[i] = &linkv1.IntentLayer{
			Id:       strings.Repeat("l", 64),
			Rank:     3,
			Position: math.MinInt32,
			Target: &linkv1.IntentLayer_Match{Match: &linkv1.IntentLayerMatch{
				Hostname: strings.Repeat("h", 253),
				Resolved: strings.Repeat("a", 45),
			}},
			Patches: strings.Repeat("x", text),
			Digest:  digest,
		}
	}
	answer := &linkv1.IntentResponse{Reply: &linkv1.IntentResponse_Intent{Intent: &linkv1.ClusterIntent{
		Version: math.MaxUint64,
		Digest:  digest,
		Layers:  layers,
	}}}
	if got := proto.Size(answer); got > maxIntentAnswerBytes {
		t.Errorf("the largest rendered intent is %d bytes on the link; the agent reads %d", got, maxIntentAnswerBytes)
	}
	one := proto.Size(layers[0]) - text
	if one > describe.IntentLayerFrame {
		t.Errorf("a layer takes %d bytes besides its text; the bound allows %d", one, describe.IntentLayerFrame)
	}
}
