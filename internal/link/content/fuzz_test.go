package content

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// FuzzSnapshotChunk gives the hub's decoder of a snapshot chunk any bytes,
// as an enrolled agent could send them. It holds that a chunk is refused
// with ErrRefused or read whole within its bounds, and that a chunk the
// hub takes carries no text in clear that is a PEM block, or its base64, or stands at a
// path named for a secret.
func FuzzSnapshotChunk(f *testing.F) {
	key := "{#" + strings.Repeat("0a", 16) + "}"
	for _, m := range []*linkv1alpha1.SnapshotChunkRequest{
		{},
		{Objects: []*linkv1alpha1.ObservedObject{object(KindVersion, "arch", clear("arm64"), "os", clear("linux"), "tag", clear("v1.14.5"))}},
		{Objects: []*linkv1alpha1.ObservedObject{object(KindMember, "addresses[0]", clear("10.0.0.1"), "hostname", digest(32))}},
		{Objects: []*linkv1alpha1.ObservedObject{object(ConfigKindPrefix+"v1alpha1", "cluster.network.podSubnets[0]", clear("10.244.0.0/16"),
			"machine.nodeLabels"+key, digest(32), "machine.token", withheld(linkv1alpha1.Withheld_WITHHELD_SECRET))}},
		{Objects: []*linkv1alpha1.ObservedObject{object(ConfigKindPrefix+"v1alpha1", "machine.sysctls{=net.core.somaxconn}", digest(32))}},
		{Objects: []*linkv1alpha1.ObservedObject{namedConfig("RegistryMirrorConfig", clear("docker.io"), "name", clear("docker.io"))}},
		{Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: SettingsKindPrefix + "v1alpha1", Fields: []*linkv1alpha1.ObservedField{{Path: "machine.sysctls{=vm.x}", Setting: "text", Value: digest(32)}}}}},
		// Not taken: the start of a PEM block's base64 is a word, which is
		// all the form of this path asks for.
		{Objects: []*linkv1alpha1.ObservedObject{object(KindVersion, "arch", clear("LS0tLS1CRUdJTi"))}},
		{Objects: []*linkv1alpha1.ObservedObject{object(ConfigKindPrefix+"v1alpha1", "machine.token", clear("abcdef"))}},
		{Problems: []*linkv1alpha1.Problem{{What: KindMember, Code: "no-usable-address"}, {Machine: "10.0.0.1", What: WhatConfig, Code: "too-large"}}},
	} {
		b, err := proto.Marshal(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var m linkv1alpha1.SnapshotChunkRequest
		if err := Decode(b, &m); err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("a refusal of another kind: %v", err)
			}
			return
		}
		if len(m.GetObjects()) > MaxChunkObjects || len(m.GetProblems()) > MaxChunkProblems {
			t.Fatalf("read past the bounds: %d objects, %d problems", len(m.GetObjects()), len(m.GetProblems()))
		}
		err := Check(m.GetObjects(), m.GetProblems())
		if err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("a refusal of another kind: %v", err)
			}
			return
		}
		fields := 0
		for _, o := range m.GetObjects() {
			fields += len(o.GetFields())
			values := []*linkv1alpha1.ObservedValue{o.GetName()}
			for _, field := range o.GetFields() {
				values = append(values, field.GetValue())
				_, inClear := field.GetValue().GetForm().(*linkv1alpha1.ObservedValue_Clear)
				last := strings.ToLower(field.GetPath()[strings.LastIndexByte(field.GetPath(), '.')+1:])
				if inClear && !strings.HasPrefix(o.GetKind(), SettingsKindPrefix) && (last == "token" || last == "secret" || last == "password" || last == "key") {
					t.Fatalf("taken in clear at %q", field.GetPath())
				}
				if strings.Contains(field.GetPath(), "-----BEGIN") {
					t.Fatal("a path that is a PEM block is taken")
				}
			}
			for _, v := range values {
				if s := v.GetClear(); len(s) > allowlist.MaxClear || strings.Contains(s, "-----BEGIN") || strings.Contains(s, "LS0tLS1CRUdJTi") {
					t.Fatalf("a text of %d bytes in clear is taken, or a PEM block, or its base64", len(s))
				}
			}
		}
		if fields > MaxChunkFields {
			t.Fatalf("%d fields are taken", fields)
		}
		// What the hub took reads the same from its own encoding.
		again, err := proto.Marshal(&m)
		if err != nil {
			t.Fatal(err)
		}
		var n linkv1alpha1.SnapshotChunkRequest
		if err := Decode(again, &n); err != nil {
			t.Fatalf("a taken chunk encoded again: %v", err)
		}
		if !proto.Equal(&m, &n) {
			t.Fatal("a taken chunk reads differently from its own encoding")
		}
	})
}
