package apiserver

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/history"
)

// Who reads an intent's text. The hub keeps what the owner writes in
// free-form fields as written (files, environments, manifests), so the text
// of an intent, of its layers and of its kept versions, every digest of it
// (the intent's, a version's, the one a machine's report names: an unkeyed
// hash lets a reader who knows the rest of a text confirm a guessed value)
// and the values of the history are given only to operators and admins of
// the cluster. A viewer reads the same objects without them: the paths, the
// states and the refused parts stay. A call with no principal reads no text.

// readsText reports whether the caller may read the text of a cluster's
// intent.
func readsText(ctx context.Context, clusterID string) bool {
	p := auth.From(ctx)
	return p != nil && p.RoleOn(clusterID) >= auth.Operator
}

// withoutText takes the text and its digest out of an intent's read.
func withoutText(v *server.ClusterIntent) { v.Patches, v.Digest = nil, nil }

// layerWithoutText takes the text out of a layer's read.
func layerWithoutText(v *server.IntentLayer) { v.Patches = nil }

// versionWithoutText takes the texts and the digest out of a kept version.
func versionWithoutText(v *server.ClusterIntentVersion) {
	v.Patches, v.Digest = nil, nil
	if v.Layers != nil {
		for i := range *v.Layers {
			(*v.Layers)[i].Patches = nil
		}
	}
}

// historyWithoutValues takes the values out of the entries of saved
// versions.
func historyWithoutValues(items []server.HistoryEntry) error {
	for i := range items {
		var err error
		if items[i], err = history.WithoutValues(items[i]); err != nil {
			return err
		}
	}
	return nil
}
