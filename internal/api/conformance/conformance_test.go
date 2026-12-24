// Package conformance_test is the conformance test of the API contract. It
// drives every operation of api/openapi.yaml through the generated client
// over a real HTTP server, and checks the properties every resource must
// have: created then read gives back what was sent; the same update twice
// changes nothing the second time; deleted then read is gone; no read
// returns a field named like a secret, and no response other than the one
// that issues a secret ever contains its value. Every response is validated
// against the contract, and the run fails if an operation of the contract was
// never called.
package conformance_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	attachpkg "github.com/minosfleet/minosd/internal/attach"
)

func TestContract(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)

		t.Run("clusters", func(t *testing.T) { testClusters(t, h) })
		t.Run("join tokens", func(t *testing.T) { testJoinTokens(t, h) })
		t.Run("attach links", func(t *testing.T) { testAttachLinks(t, h) })
		t.Run("observed views", func(t *testing.T) { testObserved(t, h) })
		t.Run("operations", func(t *testing.T) { testOperations(t, h) })
		t.Run("users", func(t *testing.T) { testUsers(t, h) })
		t.Run("role bindings", func(t *testing.T) { testRoleBindings(t, h) })
		t.Run("tokens", func(t *testing.T) { testTokens(t, h) })
		t.Run("login exchange", func(t *testing.T) { testLoginExchange(t, h) })
		t.Run("audit events", func(t *testing.T) { testAudit(t, h) })
		t.Run("who am I", func(t *testing.T) { testMe(t, h) })
		t.Run("event stream", func(t *testing.T) { testEvents(t, h) })
		t.Run("paging, sorting and filtering", func(t *testing.T) { testPaging(t, h) })
		t.Run("request validation", func(t *testing.T) { testRequestValidation(t, h) })
		t.Run("no read returns an issued secret", func(t *testing.T) { testNoSecretInReads(t, h) })
		// Last: its cluster's machines would count in the fleet-wide checks above.
		t.Run("intent", func(t *testing.T) { testIntent(t, h) })
		t.Run("description", func(t *testing.T) { testDescription(t, h) })
		t.Run("described intent", func(t *testing.T) { testDescribedIntent(t, h) })
		t.Run("description export", func(t *testing.T) { testDescriptionExport(t, h) })
		t.Run("description export of settings", func(t *testing.T) { testDescriptionExportOfSettings(t, h) })
		t.Run("lead", func(t *testing.T) { testLead(t, h) })
		t.Run("intent layers", func(t *testing.T) { testIntentLayers(t, h) })
		t.Run("intent edits", func(t *testing.T) { testIntentEdits(t, h) })
		t.Run("intent validation", func(t *testing.T) { testIntentValidation(t, h) })
		t.Run("intent format", func(t *testing.T) { testIntentFormat(t, h) })
		t.Run("intent import", func(t *testing.T) { testIntentImport(t, h) })
		t.Run("checks of upgrades", func(t *testing.T) { testUpgradeChecks(t, h) })
		t.Run("config imports", func(t *testing.T) { testConfigImports(t, h) })
		t.Run("a config import as a description", func(t *testing.T) { testConfigImportDescription(t, h) })
		t.Run("apply requests", func(t *testing.T) { testApply(t, h) })
		t.Run("agent updates", func(t *testing.T) { testAgentUpdates(t, h) })
		t.Run("upgrade requests", func(t *testing.T) { testUpgrades(t, h) })
		t.Run("upgrade targets", func(t *testing.T) { testUpgradeTargets(t, h) })
		t.Run("upgrades of Kubernetes", func(t *testing.T) { testKubernetesUpgrades(t, h) })
		t.Run("upgrades in steps", func(t *testing.T) { testUpgradeSteps(t, h) })
		t.Run("history", func(t *testing.T) { testHistory(t, h) })
		t.Run("revert", func(t *testing.T) { testRevert(t, h) })
		t.Run("settings by hand", func(t *testing.T) { testSettingsByHand(t, h) })
		t.Run("notifications", func(t *testing.T) { testNotifications(t, h) })

		t.Run("every operation of the contract was called", func(t *testing.T) {
			for _, op := range h.operations() {
				if !h.d.seen[op] {
					t.Errorf("operation %s was never called; add it to the conformance test", op)
				}
			}
		})
	})
}

// ---------------------------------------------------------------------------
// Clusters

func createCluster(t *testing.T, h *harness, name string) client.Cluster {
	t.Helper()
	resp, err := h.c.CreateClusterWithResponse(context.Background(), nil, client.ClusterCreate{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create cluster "+name, resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

func testClusters(t *testing.T, h *harness) {
	ctx := context.Background()
	sent := client.ClusterCreate{
		Name:        "alpha",
		Description: ptr("first cluster"),
		Labels:      &client.Labels{"env": "test", "team": "platform"},
	}

	var created client.Cluster
	t.Run("created then read gives back what was sent", func(t *testing.T) {
		resp, err := h.c.CreateClusterWithResponse(ctx, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		created = *resp.JSON201
		wantSubset(t, "create", sent, resp.Body)
		if created.Id == "" || created.Etag == "" || created.Attachment.State != client.AttachmentStatePending || created.Observed != nil {
			t.Errorf("server-set fields: %s", resp.Body)
		}
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/clusters/"+created.Id {
			t.Errorf("Location = %q", got)
		}
		wantETag(t, "create", resp.HTTPResponse, created.Etag)
		got, err := h.c.GetClusterWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", got.StatusCode(), http.StatusOK, got.Body)
		wantSame(t, "read after create", got.Body, resp.Body)
		wantETag(t, "read", got.HTTPResponse, got.JSON200.Etag)
	})
	if created.Id == "" {
		t.Fatal("no cluster: the create case failed")
	}

	t.Run("empty values round-trip as sent", func(t *testing.T) {
		empty := client.ClusterCreate{Name: "empty", Description: ptr(""), Labels: &client.Labels{}}
		resp, err := h.c.CreateClusterWithResponse(ctx, nil, empty)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		got, err := h.c.GetClusterWithResponse(ctx, resp.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantSubset(t, "read", empty, got.Body)
	})

	t.Run("a name is unique", func(t *testing.T) {
		resp, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: "alpha"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second cluster named alpha", resp.StatusCode(), http.StatusConflict, resp.Body)
	})

	t.Run("the same create with the same Idempotency-Key gives one object", func(t *testing.T) {
		params := &client.CreateClusterParams{IdempotencyKey: ptr("create-beta")}
		body := client.ClusterCreate{Name: "beta"}
		first, err := h.c.CreateClusterWithResponse(ctx, params, body)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first create", first.StatusCode(), http.StatusCreated, first.Body)
		second, err := h.c.CreateClusterWithResponse(ctx, params, body)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second create", second.StatusCode(), http.StatusCreated, second.Body)
		if !bytes.Equal(first.Body, second.Body) {
			t.Errorf("second create returned %s, first %s", second.Body, first.Body)
		}
		list, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Name: &[]string{"beta"}})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(list.JSON200.Items); n != 1 {
			t.Errorf("%d clusters named beta after two creates with one key", n)
		}
		other, err := h.c.CreateClusterWithResponse(ctx, params, client.ClusterCreate{Name: "gamma"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same key, other body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
	})

	t.Run("the same update twice changes nothing the second time", func(t *testing.T) {
		params := &client.ReplaceClusterParams{IfMatch: quoted(created.Etag)}
		update := client.ClusterReplace{Name: "alpha", Labels: &client.Labels{"env": "prod"}}

		first, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first update", first.StatusCode(), http.StatusOK, first.Body)
		wantSubset(t, "first update", update, first.Body)
		if first.JSON200.Etag == created.Etag {
			t.Errorf("etag did not change on a real update")
		}
		if first.JSON200.Description != nil {
			t.Errorf("replace kept a description the request left out")
		}
		wantETag(t, "first update", first.HTTPResponse, first.JSON200.Etag)

		// The very same request again, with the now stale If-Match.
		second, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second update", second.StatusCode(), http.StatusOK, second.Body)
		wantSame(t, "second update", second.Body, first.Body)
		wantETag(t, "second update", second.HTTPResponse, second.JSON200.Etag)
		read, err := h.c.GetClusterWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantSame(t, "read after two updates", read.Body, first.Body)
		wantETag(t, "read after two updates", read.HTTPResponse, read.JSON200.Etag)

		stale, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, params, client.ClusterReplace{Name: "other"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "another change on a stale etag", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)

		// If-Match is compared strongly (RFC 9110, section 13.1.1): a weak
		// tag or a bare tag without quotes does not match.
		current := read.JSON200.Etag
		for _, ifMatch := range []string{`W/"` + current + `"`, current} {
			resp, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, &client.ReplaceClusterParams{IfMatch: ifMatch}, client.ClusterReplace{Name: "other"})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "If-Match "+ifMatch, resp.StatusCode(), http.StatusPreconditionFailed, resp.Body)
		}

		// A rename onto a name in use is refused.
		taken, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, &client.ReplaceClusterParams{IfMatch: quoted(current)}, client.ClusterReplace{Name: "beta"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "rename to a name in use", taken.StatusCode(), http.StatusConflict, taken.Body)

		// What a client such as a Terraform provider does: If-Match is the
		// ETag header of the last read, as it came.
		update.Labels = &client.Labels{"env": "prod", "tier": "1"}
		byHeader, err := h.c.ReplaceClusterWithResponse(ctx, created.Id, &client.ReplaceClusterParams{IfMatch: read.HTTPResponse.Header.Get("ETag")}, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace with the ETag header of a read", byHeader.StatusCode(), http.StatusOK, byHeader.Body)
		wantETag(t, "replace with the ETag header of a read", byHeader.HTTPResponse, byHeader.JSON200.Etag)
	})

	t.Run("deleted then read is gone", func(t *testing.T) {
		del, err := h.c.DeleteClusterWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetClusterWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		again, err := h.c.DeleteClusterWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})
}

// ---------------------------------------------------------------------------
// Join tokens

func testJoinTokens(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := createCluster(t, h, "joining")
	sent := client.JoinTokenCreate{ExpiresAt: later(time.Hour)}

	var issued client.JoinTokenIssued
	t.Run("created then read gives back what was sent, without the secret", func(t *testing.T) {
		resp, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		issued = *resp.JSON201
		wantSubset(t, "create", sent, resp.Body)
		if issued.Secret == "" || issued.State != client.Active || issued.ClusterId != cl.Id {
			t.Errorf("issued: %s", resp.Body)
		}
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/clusters/"+cl.Id+"/join-tokens/"+issued.Id {
			t.Errorf("Location = %q", got)
		}
		read, err := h.c.GetJoinTokenWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		want := asJSON(t, resp.Body).(map[string]any)
		delete(want, "secret")
		wantSame(t, "read after create", read.Body, want)
	})

	t.Run("a retry with the same Idempotency-Key does not show the secret again", func(t *testing.T) {
		params := &client.CreateJoinTokenParams{IdempotencyKey: ptr("join-1")}
		first, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first", first.StatusCode(), http.StatusCreated, first.Body)
		second, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replay", second.StatusCode(), http.StatusConflict, second.Body)
		if !strings.Contains(string(second.Body), first.JSON201.Id) {
			t.Errorf("the replay does not name the token created first: %s", second.Body)
		}
		other, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, params, client.JoinTokenCreate{ExpiresAt: later(2 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same key, other body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
	})

	t.Run("expiry is bounded", func(t *testing.T) {
		for _, d := range []time.Duration{-time.Minute, 25 * time.Hour} {
			resp, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(d)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprintf("expiry in %s", d), resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		}
	})

	t.Run("a join token works once", func(t *testing.T) {
		id, err := h.srv.UseJoinToken(issued.Secret)
		if err != nil || id != cl.Id {
			t.Fatalf("first use: %q, %v", id, err)
		}
		if _, err := h.srv.UseJoinToken(issued.Secret); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("second use: %v, want refused", err)
		}
		if _, err := h.srv.UseJoinToken("minosd_join_not-a-token"); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("unknown token: %v, want refused", err)
		}
		read, err := h.c.GetJoinTokenWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		if read.JSON200.State != client.Used || read.JSON200.UsedAt == nil {
			t.Errorf("after use: %s", read.Body)
		}
		got, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got.JSON200.Attachment.State != client.AttachmentStateConnected || got.JSON200.Attachment.AttachedAt == nil {
			t.Errorf("cluster after join: %s", got.Body)
		}
		list, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, &client.ListJoinTokensParams{State: &[]client.JoinTokenState{client.Used}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list used", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != issued.Id {
			t.Errorf("used tokens: %s", list.Body)
		}
	})

	t.Run("deleted then read is gone", func(t *testing.T) {
		del, err := h.c.DeleteJoinTokenWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetJoinTokenWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		again, err := h.c.DeleteJoinTokenWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})

	issue := func(t *testing.T, clusterID string) client.JoinTokenIssued {
		t.Helper()
		resp, err := h.c.CreateJoinTokenWithResponse(ctx, clusterID, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		return *resp.JSON201
	}

	t.Run("a revoked join token is refused", func(t *testing.T) {
		unused := issue(t, cl.Id)
		del, err := h.c.DeleteJoinTokenWithResponse(ctx, cl.Id, unused.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		if id, err := h.srv.UseJoinToken(unused.Secret); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("use after revocation: %q, %v, want refused", id, err)
		}
	})

	t.Run("detach revokes the join tokens of the cluster", func(t *testing.T) {
		gone := createCluster(t, h, "jt-detached")
		kept := createCluster(t, h, "jt-kept")
		first, second, other := issue(t, gone.Id), issue(t, gone.Id), issue(t, kept.Id)
		del, err := h.c.DeleteClusterWithResponse(ctx, gone.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "detach", del.StatusCode(), http.StatusNoContent, del.Body)
		for _, issued := range []client.JoinTokenIssued{first, second} {
			if id, err := h.srv.UseJoinToken(issued.Secret); !errors.Is(err, memory.ErrJoinTokenRefused) {
				t.Errorf("join token %s used after its cluster was detached: %q, %v, want refused", issued.Id, id, err)
			}
			read, err := h.c.GetJoinTokenWithResponse(ctx, gone.Id, issued.Id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "read after detach", read.StatusCode(), http.StatusNotFound, read.Body)
		}
		// A cluster of the same name is a new cluster: the old tokens do
		// not join it.
		again := createCluster(t, h, "jt-detached")
		if id, err := h.srv.UseJoinToken(first.Secret); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("join token of the detached cluster used after a cluster of its name was created: %q, %v, want refused", id, err)
		}
		got, err := h.c.GetClusterWithResponse(ctx, again.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got.JSON200.Attachment.State != client.AttachmentStatePending {
			t.Errorf("the new cluster was attached by an old token: %s", got.Body)
		}
		// The tokens of another cluster are untouched.
		if id, err := h.srv.UseJoinToken(other.Secret); err != nil || id != kept.Id {
			t.Errorf("join token of another cluster: %q, %v", id, err)
		}
	})

	t.Run("detach announces each join token it revokes", func(t *testing.T) {
		gone := createCluster(t, h, "jt-announced")
		first, second := issue(t, gone.Id), issue(t, gone.Id)
		live := openStream(t, h, &client.StreamEventsParams{Kind: &[]client.ResourceKind{client.ResourceKindJoinToken, client.ResourceKindCluster}})
		del, err := h.c.DeleteClusterWithResponse(ctx, gone.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "detach", del.StatusCode(), http.StatusNoContent, del.Body)
		events := readEvents(t, live, func(e sse) bool { return strings.Contains(e.data, `"kind":"cluster"`) })
		for _, issued := range []client.JoinTokenIssued{first, second} {
			want := fmt.Sprintf(`{"action":"deleted","clusterId":%q,"id":%q,"kind":"joinToken"}`, gone.Id, issued.Id)
			if !slices.ContainsFunc(events, func(e sse) bool { return e.data == want }) {
				t.Errorf("no event %s before the event of the cluster; got %+v", want, events)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// The observed views: machines, health, changes

// attach creates a cluster and joins its agent.
func attach(t *testing.T, h *harness, name string) client.Cluster {
	t.Helper()
	cl := createCluster(t, h, name)
	resp, err := h.c.CreateJoinTokenWithResponse(context.Background(), cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", resp.StatusCode(), http.StatusCreated, resp.Body)
	if _, err := h.srv.UseJoinToken(resp.JSON201.Secret); err != nil {
		t.Fatal(err)
	}
	return cl
}

func clearValue(text string) *server.ObservedValue {
	var v server.ObservedValue
	if err := v.FromClearValue(server.ClearValue{Kind: server.Clear, Text: text}); err != nil {
		panic(err)
	}
	return &v
}

func digestValue(b byte) *server.ObservedValue {
	var v server.ObservedValue
	hex := strings.Repeat(fmt.Sprintf("%02x", b), 32)
	if err := v.FromDigestValue(server.DigestValue{Kind: server.DigestValueKindDigest, Digest: server.Digest{Algorithm: server.HmacSha256, Hex: hex}}); err != nil {
		panic(err)
	}
	return &v
}

func observation(clusterID string, booted time.Time) memory.Observation {
	cp1, cp2, w1 := memory.MachineID(clusterID, "uuid-cp-1"), memory.MachineID(clusterID, "uuid-cp-2"), memory.MachineID(clusterID, "uuid-w-1")
	machine := func(host string, role server.MachineRole, talos string) server.Machine {
		return server.Machine{
			Hostname:  host,
			Role:      role,
			Versions:  server.MachineVersions{Talos: talos, Kernel: ptr("6.18.2-talos"), Kubelet: ptr("v1.35.1"), Extensions: []server.MachineExtension{{Name: "siderolabs/iscsi-tools", Version: "v0.2.0"}}},
			Stage:     server.MachineStageRunning,
			Ready:     true,
			Addresses: []string{"10.5.0.2"},
			BootedAt:  &booted,
			// LastSeenAt is what the agent reports; the hub keeps it.
			LastSeenAt: booted.Add(time.Hour),
		}
	}
	return memory.Observation{
		AgentVersion:      "v0.1.0",
		KubernetesVersion: "v1.35.1",
		Machines: []memory.ObservedMachine{
			{UID: "uuid-cp-1", Machine: machine("cp-1", server.Controlplane, "v1.14.5")},
			{UID: "uuid-cp-2", Machine: machine("cp-2", server.Controlplane, "v1.14.5")},
			{UID: "uuid-w-1", Machine: machine("w-1", server.Worker, "v1.13.12")},
		},
		Health: server.ClusterHealth{
			Status: server.HealthStatusDegraded,
			Conditions: []server.HealthCondition{
				{Source: server.Talos, Type: "etcd", Status: server.ConditionStatusTrue},
				{Source: server.Kubernetes, Type: "nodes-ready", Status: server.ConditionStatusFalse, Reason: ptr("NotReady"), MachineId: &w1},
			},
			EtcdMembers: []server.EtcdMember{
				{MemberId: "8e9e05c52164694d", Name: "cp-1", MachineId: &cp1, PeerUrls: []string{"https://10.5.0.2:2380"}, Healthy: ptr(true)},
				{MemberId: "91bc3c398fb3c146", Name: "cp-2", MachineId: &cp2, PeerUrls: []string{"https://10.5.0.3:2380"}, Healthy: ptr(true)},
			},
		},
		Components: &server.ClusterComponents{Kubernetes: server.KubernetesComponentsReadRead, TalosNotRead: []server.TalosComponentPart{}, Components: []server.Component{
			{Name: "kube-apiserver", Kind: server.StaticPod, Source: server.Talos, Versions: []string{"v1.35.1"}, Images: []string{"registry.k8s.io/kube-apiserver:v1.35.1"}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy},
			{Name: "etcd", Kind: server.Service, Source: server.Talos, Versions: []string{"3.6.5"}, Images: []string{}, Ready: 1, Desired: 2, State: server.HealthStatusDegraded},
			{Name: "coredns", Kind: server.Deployment, Source: server.Kubernetes, Versions: []string{"v1.12.4"}, Images: []string{"registry.k8s.io/coredns/coredns:v1.12.4"}, Ready: 2, Desired: 2, State: server.HealthStatusHealthy},
		}},
		Settings: &server.ClusterSettings{Read: server.SettingsReadReported, Machines: 2, NotRead: []string{}, Sections: []server.SettingsSection{
			{Name: "v1alpha1 machine.nodeLabels", Settings: []server.Setting{{Document: "v1alpha1", Path: "machine.nodeLabels{=team}", Kind: server.SettingKindLabel, Machines: 2, Differs: 1,
				Variants: []server.SettingVariant{{Value: ptr("payments"), Machines: 1, MachineIds: []string{}}, {Value: ptr("billing"), Machines: 1, MachineIds: []string{w1}}}}}},
			{Name: "v1alpha1 machine.kubelet", Settings: []server.Setting{{Document: "v1alpha1", Path: "machine.kubelet.extraArgs{=max-pods}", Kind: server.SettingKindText, Machines: 2,
				Variants: []server.SettingVariant{{Machines: 2, MachineIds: []string{}}}}}},
		}},
		Changes: []server.Change{
			{MachineId: &cp2, ObservedAt: booted, Path: "machine.install.image", Kind: server.Modified,
				Before: clearValue("ghcr.io/siderolabs/installer:v1.14.5"), After: clearValue("ghcr.io/siderolabs/installer:v1.14.4")},
			{MachineId: &cp2, ObservedAt: booted.Add(time.Minute), Path: "machine.files[0].content", Kind: server.Modified,
				Before: digestValue(0xab), After: digestValue(0xcd)},
			{MachineId: &cp1, ObservedAt: booted.Add(2 * time.Minute), Path: "machine.kubelet.extraArgs.node-labels", Kind: server.Added,
				After: digestValue(0x01)},
		},
	}
}

func testObserved(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "observed")
	other := attach(t, h, "observed-other")

	t.Run("before the first report, health is unknown and lists are empty", func(t *testing.T) {
		health, err := h.c.GetClusterHealthWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "health", health.StatusCode(), http.StatusOK, health.Body)
		if health.JSON200.Status != client.HealthStatusUnknown || health.JSON200.ObservedAt != nil {
			t.Errorf("health before any report: %s", health.Body)
		}
		machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(machines.JSON200.Items) != 0 {
			t.Errorf("machines before any report: %s", machines.Body)
		}
	})

	before, err := h.c.GetClusterWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	booted := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	obs := observation(cl.Id, booted)
	if err := h.srv.Observe(cl.Id, obs); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Observe(other.Id, observation(other.Id, booted)); err != nil {
		t.Fatal(err)
	}

	t.Run("the cluster shows the summary, and its etag covers only what clients write", func(t *testing.T) {
		got, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		o := got.JSON200.Observed
		if o == nil || !slices.Equal(o.TalosVersions, []string{"v1.13.12", "v1.14.5"}) || o.Machines.Total != 3 ||
			o.Machines.ControlPlane != 2 || o.Machines.Worker != 1 || o.Health != client.HealthStatusDegraded {
			t.Errorf("observed summary: %s", got.Body)
		}
		if got.JSON200.Etag != before.JSON200.Etag {
			t.Errorf("an observation changed the etag from %s to %s", before.JSON200.Etag, got.JSON200.Etag)
		}
	})

	t.Run("machines, fleet-wide and per cluster", func(t *testing.T) {
		fleet, err := h.c.ListMachinesWithResponse(ctx, &client.ListMachinesParams{ClusterId: &[]string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "fleet list", fleet.StatusCode(), http.StatusOK, fleet.Body)
		per, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cluster list", per.StatusCode(), http.StatusOK, per.Body)
		wantSame(t, "the two lists", per.JSON200.Items, fleet.JSON200.Items)
		if len(fleet.JSON200.Items) != 3 {
			t.Fatalf("machines: %s", fleet.Body)
		}
		for i, m := range fleet.JSON200.Items {
			want := obs.Machines[i].Machine
			want.Id, want.ClusterId = memory.MachineID(cl.Id, obs.Machines[i].UID), cl.Id
			wantSame(t, "machine "+m.Hostname, m, want)
			read, err := h.c.GetMachineWithResponse(ctx, m.Id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "read machine", read.StatusCode(), http.StatusOK, read.Body)
			wantSame(t, "read machine", read.Body, m)
		}
		all, err := h.c.ListMachinesWithResponse(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(all.JSON200.Items) != 6 {
			t.Errorf("fleet-wide: %d machines, want 6", len(all.JSON200.Items))
		}
		workers, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, &client.ListClusterMachinesParams{Role: &[]client.MachineRole{client.Worker}})
		if err != nil {
			t.Fatal(err)
		}
		if len(workers.JSON200.Items) != 1 || workers.JSON200.Items[0].Hostname != "w-1" {
			t.Errorf("workers: %s", workers.Body)
		}
		missing, err := h.c.GetMachineWithResponse(ctx, "mc-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "unknown machine", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})

	t.Run("health", func(t *testing.T) {
		got, err := h.c.GetClusterHealthWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "health", got.StatusCode(), http.StatusOK, got.Body)
		want := obs.Health
		want.ClusterId, want.ObservedAt = cl.Id, got.JSON200.ObservedAt
		wantSame(t, "health", got.Body, want)
		if got.JSON200.ObservedAt == nil {
			t.Errorf("no observedAt")
		}
	})

	t.Run("settings", func(t *testing.T) {
		got, err := h.c.GetClusterSettingsWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "settings", got.StatusCode(), http.StatusOK, got.Body)
		want := *obs.Settings
		want.ClusterId, want.ObservedAt = cl.Id, got.JSON200.ObservedAt
		wantSame(t, "settings", got.Body, want)
		if got.JSON200.ObservedAt == nil {
			t.Errorf("no observedAt")
		}
	})

	t.Run("components", func(t *testing.T) {
		got, err := h.c.GetClusterComponentsWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "components", got.StatusCode(), http.StatusOK, got.Body)
		want := *obs.Components
		want.ClusterId, want.ObservedAt = cl.Id, got.JSON200.ObservedAt
		wantSame(t, "components", got.Body, want)
		if got.JSON200.ObservedAt == nil {
			t.Errorf("no observedAt")
		}
	})

	t.Run("changes", func(t *testing.T) {
		got, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{ClusterId: &[]string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "changes", got.StatusCode(), http.StatusOK, got.Body)
		if len(got.JSON200.Items) != 3 {
			t.Fatalf("changes: %s", got.Body)
		}
		// Newest first by default.
		for i, c := range got.JSON200.Items {
			want := obs.Changes[len(obs.Changes)-1-i]
			want.Id, want.ClusterId = c.Id, cl.Id
			wantSame(t, "change", c, want)
			read, err := h.c.GetChangeWithResponse(ctx, c.Id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "read change", read.StatusCode(), http.StatusOK, read.Body)
			wantSame(t, "read change", read.Body, c)
		}
		window, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{
			ClusterId: &[]string{cl.Id}, Since: ptr(booted.Add(time.Minute)), Until: ptr(booted.Add(2 * time.Minute)),
			Kind: &[]client.ChangeKind{client.Modified}, PathPrefix: ptr("machine.files"), MachineId: &[]string{memory.MachineID(cl.Id, "uuid-cp-2")},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(window.JSON200.Items) != 1 || window.JSON200.Items[0].Path != "machine.files[0].content" {
			t.Errorf("changes in a window: %s", window.Body)
		}
	})

	t.Run("detach forgets what was observed", func(t *testing.T) {
		machines, err := h.c.ListClusterMachinesWithResponse(ctx, other.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		del, err := h.c.DeleteClusterWithResponse(ctx, other.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "detach", del.StatusCode(), http.StatusNoContent, del.Body)
		for _, m := range machines.JSON200.Items {
			read, err := h.c.GetMachineWithResponse(ctx, m.Id)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "machine of a detached cluster", read.StatusCode(), http.StatusNotFound, read.Body)
		}
		for _, probe := range []func() (int, []byte, error){
			func() (int, []byte, error) {
				r, err := h.c.GetClusterHealthWithResponse(ctx, other.Id)
				return code(r, err)
			},
			func() (int, []byte, error) {
				r, err := h.c.GetClusterComponentsWithResponse(ctx, other.Id)
				return code(r, err)
			},
			func() (int, []byte, error) {
				r, err := h.c.GetClusterSettingsWithResponse(ctx, other.Id)
				return code(r, err)
			},
			func() (int, []byte, error) {
				r, err := h.c.ListClusterMachinesWithResponse(ctx, other.Id, nil)
				return code(r, err)
			},
			func() (int, []byte, error) {
				r, err := h.c.ListJoinTokensWithResponse(ctx, other.Id, nil)
				return code(r, err)
			},
		} {
			status, body, err := probe()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "sub-resource of a detached cluster", status, http.StatusNotFound, body)
		}
		changes, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{ClusterId: &[]string{other.Id}})
		if err != nil {
			t.Fatal(err)
		}
		if len(changes.JSON200.Items) != 0 {
			t.Errorf("changes of a detached cluster: %s", changes.Body)
		}
	})
}

type statusCoder interface {
	StatusCode() int
}

// code returns the status and the body of a generated response, whose Body
// field holds the raw bytes.
func code[R statusCoder](r R, err error) (int, []byte, error) {
	if err != nil {
		return 0, nil, err
	}
	return r.StatusCode(), reflect.ValueOf(r).Elem().FieldByName("Body").Bytes(), nil
}

// ---------------------------------------------------------------------------
// Operations

func waitOperation(t *testing.T, h *harness, op client.Operation) client.Operation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for op.State == client.OperationStatePending || op.State == client.OperationStateRunning {
		if time.Now().After(deadline) {
			t.Fatalf("operation did not finish: %+v", op)
		}
		time.Sleep(5 * time.Millisecond)
		got, err := h.c.GetOperationWithResponse(context.Background(), op.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read operation", got.StatusCode(), http.StatusOK, got.Body)
		op = *got.JSON200
	}
	return op
}

func testOperations(t *testing.T, h *harness) {
	ctx := context.Background()
	attached := attach(t, h, "refreshed")
	pending := createCluster(t, h, "never-joined")

	t.Run("refresh is a resource with a state", func(t *testing.T) {
		resp, err := h.c.RefreshClusterWithResponse(ctx, attached.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refresh", resp.StatusCode(), http.StatusAccepted, resp.Body)
		op := *resp.JSON202
		if loc := resp.HTTPResponse.Header.Get("Location"); loc != "/api/v1alpha1/operations/"+op.Id {
			t.Errorf("Location = %q", loc)
		}
		if op.Kind != client.Refresh || op.TargetType != "clusters" || op.TargetId != attached.Id {
			t.Errorf("operation: %s", resp.Body)
		}
		if done := waitOperation(t, h, op); done.State != client.OperationStateSucceeded {
			t.Errorf("refresh of an attached cluster: %+v", done)
		}
	})

	t.Run("a refresh without an agent fails with a reason", func(t *testing.T) {
		resp, err := h.c.RefreshClusterWithResponse(ctx, pending.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refresh", resp.StatusCode(), http.StatusAccepted, resp.Body)
		done := waitOperation(t, h, *resp.JSON202)
		if done.State != client.OperationStateFailed || done.Error == nil || done.Error.Status != http.StatusConflict {
			t.Errorf("refresh of a pending cluster: %+v", done)
		}
	})

	t.Run("the same refresh with the same Idempotency-Key starts one operation", func(t *testing.T) {
		params := &client.RefreshClusterParams{IdempotencyKey: ptr("refresh-1")}
		first, err := h.c.RefreshClusterWithResponse(ctx, attached.Id, params)
		if err != nil {
			t.Fatal(err)
		}
		second, err := h.c.RefreshClusterWithResponse(ctx, attached.Id, params)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second", second.StatusCode(), http.StatusAccepted, second.Body)
		if first.JSON202.Id != second.JSON202.Id {
			t.Errorf("two operations for one key: %s, %s", first.JSON202.Id, second.JSON202.Id)
		}
		waitOperation(t, h, *first.JSON202)
	})

	t.Run("list and filter", func(t *testing.T) {
		list, err := h.c.ListOperationsWithResponse(ctx, &client.ListOperationsParams{
			TargetId: &[]string{attached.Id}, Kind: &[]client.OperationKind{client.Refresh}, State: &[]client.OperationState{client.OperationStateSucceeded},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 2 {
			t.Errorf("succeeded refreshes of %s: %s", attached.Id, list.Body)
		}
		missing, err := h.c.GetOperationWithResponse(ctx, "op-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "unknown operation", missing.StatusCode(), http.StatusNotFound, missing.Body)
		unknown, err := h.c.RefreshClusterWithResponse(ctx, "cl-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refresh of an unknown cluster", unknown.StatusCode(), http.StatusNotFound, unknown.Body)
	})
}

// ---------------------------------------------------------------------------
// Users

func createUser(t *testing.T, h *harness, subject string) client.User {
	t.Helper()
	resp, err := h.c.CreateUserWithResponse(context.Background(), nil, client.UserCreate{Issuer: "https://idp.example.test", Subject: subject})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create user", resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

func testUsers(t *testing.T, h *harness) {
	ctx := context.Background()
	sent := client.UserCreate{Issuer: "https://idp.example.test", Subject: "248289761001", DisplayName: ptr("Jane Doe")}

	var created client.User
	t.Run("created then read gives back what was sent", func(t *testing.T) {
		resp, err := h.c.CreateUserWithResponse(ctx, &client.CreateUserParams{IdempotencyKey: ptr("user-1")}, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		created = *resp.JSON201
		wantSubset(t, "create", sent, resp.Body)
		if created.Disabled {
			t.Errorf("a new user is disabled")
		}
		wantETag(t, "create", resp.HTTPResponse, created.Etag)
		replay, err := h.c.CreateUserWithResponse(ctx, &client.CreateUserParams{IdempotencyKey: ptr("user-1")}, sent)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(replay.Body, resp.Body) {
			t.Errorf("replay %s, first %s", replay.Body, resp.Body)
		}
		read, err := h.c.GetUserWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		wantSame(t, "read after create", read.Body, resp.Body)
		wantETag(t, "read", read.HTTPResponse, read.JSON200.Etag)
		dup, err := h.c.CreateUserWithResponse(ctx, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same issuer and subject", dup.StatusCode(), http.StatusConflict, dup.Body)
		other, err := h.c.CreateUserWithResponse(ctx, &client.CreateUserParams{IdempotencyKey: ptr("user-1")}, client.UserCreate{Issuer: sent.Issuer, Subject: "other"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same key, other body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
	})
	if created.Id == "" {
		t.Fatal("no user")
	}

	t.Run("the same update twice changes nothing the second time", func(t *testing.T) {
		read, err := h.c.GetUserWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		// If-Match is the ETag header of the last read, as it came.
		params := &client.ReplaceUserParams{IfMatch: wantETag(t, "read", read.HTTPResponse, read.JSON200.Etag)}
		update := client.UserReplace{DisplayName: ptr("Jane Q. Doe"), Disabled: true}
		first, err := h.c.ReplaceUserWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first", first.StatusCode(), http.StatusOK, first.Body)
		wantSubset(t, "first", update, first.Body)
		wantETag(t, "first", first.HTTPResponse, first.JSON200.Etag)
		second, err := h.c.ReplaceUserWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second", second.StatusCode(), http.StatusOK, second.Body)
		wantSame(t, "second", second.Body, first.Body)
		wantETag(t, "second", second.HTTPResponse, second.JSON200.Etag)
		stale, err := h.c.ReplaceUserWithResponse(ctx, created.Id, params, client.UserReplace{Disabled: false})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "stale", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)
		if first.JSON200.Issuer != sent.Issuer || first.JSON200.Subject != sent.Subject {
			t.Errorf("replace changed the identity: %s", first.Body)
		}
	})

	t.Run("list and filter", func(t *testing.T) {
		list, err := h.c.ListUsersWithResponse(ctx, &client.ListUsersParams{Issuer: &[]string{sent.Issuer}, Subject: &[]string{sent.Subject}, Disabled: ptr(true)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != created.Id {
			t.Errorf("users: %s", list.Body)
		}
	})

	t.Run("deleted then read is gone, with the user's role bindings", func(t *testing.T) {
		b, err := h.c.CreateRoleBindingWithResponse(ctx, nil, client.RoleBindingCreate{
			Subject: client.Subject{Kind: client.SubjectKindUser, Id: created.Id}, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "binding", b.StatusCode(), http.StatusCreated, b.Body)
		del, err := h.c.DeleteUserWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetUserWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		gone, err := h.c.GetRoleBindingWithResponse(ctx, b.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "binding of a deleted user", gone.StatusCode(), http.StatusNotFound, gone.Body)
		again, err := h.c.DeleteUserWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})
}

// ---------------------------------------------------------------------------
// Role bindings

func testRoleBindings(t *testing.T, h *harness) {
	ctx := context.Background()
	user := createUser(t, h, "binding-user")
	cl := createCluster(t, h, "bound")
	sent := client.RoleBindingCreate{
		Subject: client.Subject{Kind: client.SubjectKindGroup, Id: "platform-team"}, Role: client.Operator,
		Scope: client.ScopeClusters, ClusterIds: []string{cl.Id},
	}

	var created client.RoleBinding
	t.Run("created then read gives back what was sent", func(t *testing.T) {
		resp, err := h.c.CreateRoleBindingWithResponse(ctx, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		created = *resp.JSON201
		wantSubset(t, "create", sent, resp.Body)
		wantETag(t, "create", resp.HTTPResponse, created.Etag)
		read, err := h.c.GetRoleBindingWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		wantSame(t, "read after create", read.Body, resp.Body)
		wantETag(t, "read", read.HTTPResponse, read.JSON200.Etag)
	})
	if created.Id == "" {
		t.Fatal("no role binding")
	}

	t.Run("the scope rule is enforced", func(t *testing.T) {
		for name, body := range map[string]client.RoleBindingCreate{
			"fleet with clusters":    {Subject: sent.Subject, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{cl.Id}},
			"clusters without any":   {Subject: sent.Subject, Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{}},
			"an unknown cluster":     {Subject: sent.Subject, Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{"cl-none"}},
			"an unknown user":        {Subject: client.Subject{Kind: client.SubjectKindUser, Id: "us-none"}, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}},
			"a known user, accepted": {Subject: client.Subject{Kind: client.SubjectKindUser, Id: user.Id}, Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}},
		} {
			resp, err := h.c.CreateRoleBindingWithResponse(ctx, nil, body)
			if err != nil {
				t.Fatal(err)
			}
			want := http.StatusUnprocessableEntity
			if strings.HasSuffix(name, "accepted") {
				want = http.StatusCreated
			}
			wantStatus(t, name, resp.StatusCode(), want, resp.Body)
		}
	})

	t.Run("the same update twice changes nothing the second time", func(t *testing.T) {
		read, err := h.c.GetRoleBindingWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		// If-Match is the ETag header of the last read, as it came.
		params := &client.ReplaceRoleBindingParams{IfMatch: wantETag(t, "read", read.HTTPResponse, read.JSON200.Etag)}
		update := client.RoleBindingReplace{Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}}
		first, err := h.c.ReplaceRoleBindingWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first", first.StatusCode(), http.StatusOK, first.Body)
		wantSubset(t, "first", update, first.Body)
		wantSame(t, "subject after replace", first.JSON200.Subject, sent.Subject)
		wantETag(t, "first", first.HTTPResponse, first.JSON200.Etag)
		second, err := h.c.ReplaceRoleBindingWithResponse(ctx, created.Id, params, update)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second", second.StatusCode(), http.StatusOK, second.Body)
		wantSame(t, "second", second.Body, first.Body)
		wantETag(t, "second", second.HTTPResponse, second.JSON200.Etag)
		stale, err := h.c.ReplaceRoleBindingWithResponse(ctx, created.Id, params, client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "stale", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)
		bad, err := h.c.ReplaceRoleBindingWithResponse(ctx, created.Id, &client.ReplaceRoleBindingParams{IfMatch: "*"}, client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeClusters, ClusterIds: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace breaking the scope rule", bad.StatusCode(), http.StatusUnprocessableEntity, bad.Body)
	})

	t.Run("list and filter", func(t *testing.T) {
		list, err := h.c.ListRoleBindingsWithResponse(ctx, &client.ListRoleBindingsParams{
			SubjectKind: &[]client.SubjectKind{client.SubjectKindGroup}, SubjectId: &[]string{"platform-team"}, Role: &[]client.Role{client.Viewer}, ClusterId: &[]string{cl.Id},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != created.Id {
			t.Errorf("bindings: %s", list.Body)
		}
	})

	t.Run("deleted then read is gone", func(t *testing.T) {
		del, err := h.c.DeleteRoleBindingWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetRoleBindingWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		again, err := h.c.DeleteRoleBindingWithResponse(ctx, created.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})
}

// ---------------------------------------------------------------------------
// Tokens

func testTokens(t *testing.T, h *harness) {
	ctx := context.Background()
	sent := client.TokenCreate{Description: "terraform in CI", Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}, ExpiresAt: later(30 * 24 * time.Hour)}

	var issued client.TokenIssued
	t.Run("created then read gives back what was sent, without the secret", func(t *testing.T) {
		resp, err := h.c.CreateTokenWithResponse(ctx, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		issued = *resp.JSON201
		wantSubset(t, "create", sent, resp.Body)
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/tokens/"+issued.Id {
			t.Errorf("Location = %q", got)
		}
		read, err := h.c.GetTokenWithResponse(ctx, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		want := asJSON(t, resp.Body).(map[string]any)
		delete(want, "secret")
		wantSame(t, "read after create", read.Body, want)
	})

	t.Run("a retry with the same Idempotency-Key does not show the secret again", func(t *testing.T) {
		params := &client.CreateTokenParams{IdempotencyKey: ptr("token-1")}
		first, err := h.c.CreateTokenWithResponse(ctx, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first", first.StatusCode(), http.StatusCreated, first.Body)
		second, err := h.c.CreateTokenWithResponse(ctx, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replay", second.StatusCode(), http.StatusConflict, second.Body)
		if !strings.Contains(string(second.Body), first.JSON201.Id) {
			t.Errorf("the replay does not name the token: %s", second.Body)
		}
		other := sent
		other.Description = "other"
		third, err := h.c.CreateTokenWithResponse(ctx, params, other)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same key, other body", third.StatusCode(), http.StatusUnprocessableEntity, third.Body)
	})

	t.Run("every token expires, within a year", func(t *testing.T) {
		for _, d := range []time.Duration{-time.Hour, 367 * 24 * time.Hour} {
			body := sent
			body.ExpiresAt = later(d)
			resp, err := h.c.CreateTokenWithResponse(ctx, nil, body)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprintf("expiry in %s", d), resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		}
	})

	t.Run("list and filter", func(t *testing.T) {
		list, err := h.c.ListTokensWithResponse(ctx, &client.ListTokensParams{Role: &[]client.Role{client.Viewer}, Sort: ptr(client.TokenSortMinusExpiresAt)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) < 2 {
			t.Errorf("tokens: %s", list.Body)
		}
		none, err := h.c.ListTokensWithResponse(ctx, &client.ListTokensParams{CreatedBy: &[]string{"us-none"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(none.JSON200.Items) != 0 {
			t.Errorf("tokens of an unknown user: %s", none.Body)
		}
	})

	t.Run("deleted then read is gone", func(t *testing.T) {
		del, err := h.c.DeleteTokenWithResponse(ctx, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetTokenWithResponse(ctx, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		again, err := h.c.DeleteTokenWithResponse(ctx, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})
}

// ---------------------------------------------------------------------------
// Audit log

func testAudit(t *testing.T, h *harness) {
	ctx := context.Background()

	t.Run("the log is read-only in the contract", func(t *testing.T) {
		for path, item := range h.doc.Paths.Map() {
			if !strings.Contains(path, "/audit-events") {
				continue
			}
			for method := range item.Operations() {
				if method != http.MethodGet {
					t.Errorf("%s %s: the audit log has an operation that writes", method, path)
				}
			}
		}
	})

	t.Run("what a caller sends is recorded within bounds", func(t *testing.T) {
		// A User-Agent far over the bound of the contract, ending in a
		// character of several bytes: the entry holds its start, cut
		// between characters. The doer validates the read against the
		// contract, which bounds the field.
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.base+"/api/v1alpha1/users/us-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("User-Agent", strings.Repeat("a", 254)+strings.Repeat("\u00e9", 50_000))
		resp, err := h.d.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		wantStatus(t, "delete an unknown user", resp.StatusCode, http.StatusNotFound, nil)
		got, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{Action: &[]string{"deleteUser"}, Outcome: &[]client.AuditOutcome{client.AuditOutcomeFailed}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", got.StatusCode(), http.StatusOK, got.Body)
		// Newest first: the first entry is the one of the call above.
		if len(got.JSON200.Items) == 0 || got.JSON200.Items[0].UserAgent == nil {
			t.Fatalf("entries of the call: %s", got.Body)
		}
		if ua := *got.JSON200.Items[0].UserAgent; ua != strings.Repeat("a", 254)+"\u00e9" {
			t.Errorf("recorded User-Agent has %d bytes: %q", len(ua), ua)
		}

		// A request that matches no operation is refused and not recorded,
		// also with a credential.
		before := len(auditLog(t, h))
		for _, target := range []struct{ method, path string }{{http.MethodPost, "/nowhere"}, {http.MethodPatch, "/api/v1alpha1/clusters/cl-x"}} {
			req, err := http.NewRequestWithContext(ctx, target.method, h.base+target.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := h.raw.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
		}
		if after := len(auditLog(t, h)); after != before {
			t.Errorf("requests that match no operation added %d audit entries", after-before)
		}
	})

	t.Run("every change is recorded, and entries do not change", func(t *testing.T) {
		first, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{Action: &[]string{"createCluster"}, Sort: ptr(client.Time)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", first.StatusCode(), http.StatusOK, first.Body)
		if len(first.JSON200.Items) == 0 {
			t.Fatalf("no createCluster in the audit log")
		}
		oldest := first.JSON200.Items[0]
		if oldest.Resource == nil || oldest.Resource.Type != "clusters" || oldest.Resource.Id == nil || oldest.Status != http.StatusCreated ||
			oldest.Outcome != client.AuditOutcomeSuccess {
			t.Errorf("oldest createCluster: %+v", oldest)
		}
		// The entry names who made the call: nobody where there is no
		// sign-in, and the user of the session where there is.
		if got := oldest.Actor; got.Kind != h.actorKind || (h.actorID == "") != (got.Id == nil) || (got.Id != nil && *got.Id != h.actorID) {
			t.Errorf("oldest createCluster was made by %s %v, want %s %q", got.Kind, got.Id, h.actorKind, h.actorID)
		}

		cl := createCluster(t, h, "audited")
		start := time.Now().UTC().Truncate(time.Microsecond)
		failed, err := h.c.DeleteClusterWithResponse(ctx, "cl-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete an unknown cluster", failed.StatusCode(), http.StatusNotFound, failed.Body)

		mine, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ResourceId: &[]string{cl.Id}, ResourceType: &[]string{"clusters"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(mine.JSON200.Items) != 1 || mine.JSON200.Items[0].Action != "createCluster" {
			t.Errorf("entries for %s: %s", cl.Id, mine.Body)
		}
		// A call that found nothing is recorded without the id from its
		// path: that id is what the caller typed, not an object.
		fails, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{
			Outcome: &[]client.AuditOutcome{client.AuditOutcomeFailed}, Action: &[]string{"deleteCluster"},
			Since: ptr(start), Until: ptr(time.Now().Add(time.Hour)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(fails.JSON200.Items) != 1 || fails.JSON200.Items[0].Status != http.StatusNotFound ||
			fails.JSON200.Items[0].Resource == nil || fails.JSON200.Items[0].Resource.Type != "clusters" || fails.JSON200.Items[0].Resource.Id != nil {
			t.Errorf("failed deletes: %s", fails.Body)
		}
		typed, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ResourceId: &[]string{"cl-none"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(typed.JSON200.Items) != 0 {
			t.Errorf("an id that names nothing is in the audit log: %s", typed.Body)
		}

		read, err := h.c.GetAuditEventWithResponse(ctx, oldest.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		wantSame(t, "an entry read again after more calls", read.Body, oldest)
		missing, err := h.c.GetAuditEventWithResponse(ctx, "au-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "unknown entry", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})
}

// ---------------------------------------------------------------------------
// The event stream

type sse struct {
	id, name, data string
}

// readEvents reads events from a stream until stop says so.
func readEvents(t *testing.T, r *bufio.Reader, stop func(sse) bool) []sse {
	t.Helper()
	var out []sse
	var cur sse
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v; events so far %+v", err, out)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case line == "":
			if cur.name != "" {
				out = append(out, cur)
				if stop(cur) {
					return out
				}
			}
			cur = sse{}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		default:
			t.Errorf("not an event line: %q", line)
		}
	}
}

// validateEvent checks the data of an event against its schema in the
// contract.
func validateEvent(t *testing.T, h *harness, e sse) {
	t.Helper()
	schema := map[string]string{"resource": "ResourceEvent", "reset": "ResetEvent"}[e.name]
	ref := h.doc.Components.Schemas[schema]
	if ref == nil {
		t.Fatalf("event %q has no schema in the contract", e.name)
	}
	var v any
	if err := json.Unmarshal([]byte(e.data), &v); err != nil {
		t.Fatalf("event data is not JSON: %q", e.data)
	}
	if err := matchSchema(ref, v); err != nil {
		t.Errorf("event %s does not match %s: %v", e.data, schema, err)
	}
	// An event names an object and holds no field of it: nothing in it is
	// named like a secret, whatever the schema says.
	for _, name := range secretLikeNames(v, "", "") {
		t.Errorf("event %s has a field named like a secret: %s", e.data, name)
	}
}

func openStream(t *testing.T, h *harness, params *client.StreamEventsParams) *bufio.Reader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resp, err := h.c.StreamEvents(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(resp.Body)
	// The stream opens with a comment, so the subscription is in place
	// before the test changes anything.
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, ":") {
		t.Fatalf("first line %q, %v", line, err)
	}
	return r
}

func testEvents(t *testing.T, h *harness) {
	var seenID string
	var name = "streamed"
	t.Run("a change arrives as a resource event", func(t *testing.T) {
		r := openStream(t, h, &client.StreamEventsParams{Kind: &[]client.ResourceKind{client.ResourceKindCluster}})
		cl := createCluster(t, h, name)
		events := readEvents(t, r, func(e sse) bool { return strings.Contains(e.data, cl.Id) })
		for _, e := range events {
			validateEvent(t, h, e)
			if !strings.Contains(e.data, `"kind":"cluster"`) {
				t.Errorf("an event of another kind passed the filter: %s", e.data)
			}
		}
		last := events[len(events)-1]
		var re client.ResourceEvent
		if err := json.Unmarshal([]byte(last.data), &re); err != nil {
			t.Fatal(err)
		}
		if last.name != "resource" || re.Id != cl.Id || re.Action != client.Created || re.ClusterId == nil || *re.ClusterId != cl.Id {
			t.Errorf("event: %+v", last)
		}
		seenID = last.id
	})

	t.Run("Last-Event-ID resumes after the given event", func(t *testing.T) {
		if seenID == "" {
			t.Skip("no event seen")
		}
		next := createCluster(t, h, name+"-2")
		r := openStream(t, h, &client.StreamEventsParams{LastEventID: &seenID, Kind: &[]client.ResourceKind{client.ResourceKindCluster}})
		events := readEvents(t, r, func(e sse) bool { return strings.Contains(e.data, next.Id) })
		for _, e := range events {
			validateEvent(t, h, e)
			if e.name != "resource" {
				t.Errorf("resume sent %s", e.name)
			}
		}
	})

	t.Run("an id the hub does not have gives a reset", func(t *testing.T) {
		r := openStream(t, h, &client.StreamEventsParams{LastEventID: ptr("999999999")})
		events := readEvents(t, r, func(sse) bool { return true })
		validateEvent(t, h, events[0])
		if events[0].name != "reset" {
			t.Errorf("first event %+v, want reset", events[0])
		}
	})

	t.Run("an id from before a restart gives a reset, not a resume", func(t *testing.T) {
		clusters := &[]client.ResourceKind{client.ResourceKindCluster}
		before := newHarnessOf(t, h.kind)
		r := openStream(t, before, &client.StreamEventsParams{Kind: clusters})
		cl := createCluster(t, before, "before-restart")
		events := readEvents(t, r, func(e sse) bool { return strings.Contains(e.data, cl.Id) })
		old := events[len(events)-1].id

		// The hub after a restart: a new process that has, by now, sent more
		// events than the old one had when the client last heard from it.
		after := newHarnessOf(t, h.kind)
		createCluster(t, after, "after-restart-1")
		createCluster(t, after, "after-restart-2")
		r = openStream(t, after, &client.StreamEventsParams{LastEventID: &old, Kind: clusters})
		got := readEvents(t, r, func(sse) bool { return true })
		validateEvent(t, after, got[0])
		if got[0].name != "reset" {
			t.Errorf("resuming from %s after a restart: first event %+v, want reset", old, got[0])
		}
	})
}

// ---------------------------------------------------------------------------
// Paging, sorting and filtering

func testPaging(t *testing.T, h *harness) {
	ctx := context.Background()
	var want []string
	for i := range 5 {
		resp, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{
			Name: fmt.Sprintf("page-%d", i), Labels: &client.Labels{"suite": "paging", "odd": fmt.Sprint(i%2 == 1)},
		})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		want = append(want, resp.JSON201.Name)
	}

	pageAll := func(t *testing.T, params client.ListClustersParams) ([]string, int) {
		t.Helper()
		var got []string
		pages := 0
		for {
			resp, err := h.c.ListClustersWithResponse(ctx, &params)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "list", resp.StatusCode(), http.StatusOK, resp.Body)
			pages++
			for _, c := range resp.JSON200.Items {
				got = append(got, c.Name)
			}
			if resp.JSON200.NextCursor == nil {
				return got, pages
			}
			params.Cursor = resp.JSON200.NextCursor
		}
	}

	t.Run("pages follow the sort and the filter", func(t *testing.T) {
		sel := client.LabelSelector("suite=paging")
		got, pages := pageAll(t, client.ListClustersParams{PageSize: ptr(int32(2)), Label: &sel})
		if pages != 3 || !slices.Equal(got, want) {
			t.Errorf("%d pages %v, want 3 pages %v", pages, got, want)
		}
		got, _ = pageAll(t, client.ListClustersParams{PageSize: ptr(int32(2)), Label: &sel, Sort: ptr(client.ClusterSortMinusName)})
		reversed := slices.Clone(want)
		slices.Reverse(reversed)
		if !slices.Equal(got, reversed) {
			t.Errorf("descending: %v", got)
		}
		got, _ = pageAll(t, client.ListClustersParams{PageSize: ptr(int32(2)), Label: &sel, Sort: ptr(client.ClusterSortCreatedAt)})
		if !slices.Equal(got, want) {
			t.Errorf("by creation: %v", got)
		}
	})

	t.Run("label requirements must all hold", func(t *testing.T) {
		sel := client.LabelSelector("suite=paging,odd=true")
		got, _ := pageAll(t, client.ListClustersParams{Label: &sel})
		if !slices.Equal(got, []string{"page-1", "page-3"}) {
			t.Errorf("odd: %v", got)
		}
		exists := client.LabelSelector("odd")
		got, _ = pageAll(t, client.ListClustersParams{Label: &exists, Name: &[]string{"page-0", "page-4", "alpha"}})
		if !slices.Equal(got, []string{"page-0", "page-4"}) {
			t.Errorf("odd exists, by name: %v", got)
		}
	})

	t.Run("other filters", func(t *testing.T) {
		got, _ := pageAll(t, client.ListClustersParams{
			AttachmentState: &[]client.AttachmentState{client.AttachmentStateConnected},
			Health:          &[]client.HealthStatus{client.HealthStatusDegraded},
			TalosVersion:    &[]string{"v1.13.12"},
		})
		if !slices.Equal(got, []string{"observed"}) {
			t.Errorf("connected, degraded, on v1.13.12: %v", got)
		}
	})

	t.Run("a cursor works only with its own sort and filters", func(t *testing.T) {
		sel := client.LabelSelector("suite=paging")
		first, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{PageSize: ptr(int32(2)), Label: &sel})
		if err != nil {
			t.Fatal(err)
		}
		cursor := first.JSON200.NextCursor
		for name, params := range map[string]client.ListClustersParams{
			"another sort":   {Cursor: cursor, Label: &sel, Sort: ptr(client.ClusterSortMinusName)},
			"another filter": {Cursor: cursor},
			"not a cursor":   {Cursor: ptr("bm90LWEtY3Vyc29y"), Label: &sel},
		} {
			resp, err := h.c.ListClustersWithResponse(ctx, &params)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, name, resp.StatusCode(), http.StatusBadRequest, resp.Body)
			if resp.ApplicationproblemJSON400 == nil {
				t.Errorf("%s: no problem details", name)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Request validation

// Requests are checked against the contract before they reach a handler.
func testRequestValidation(t *testing.T, h *harness) {
	ctx := context.Background()
	cases := []struct {
		name string
		body string
		want int
	}{
		{"server-set field on create", `{"name":"a1","id":"mine"}`, http.StatusBadRequest},
		{"unknown field", `{"name":"a2","colour":"red"}`, http.StatusBadRequest},
		{"missing name", `{"description":"x"}`, http.StatusBadRequest},
		{"name not a DNS label", `{"name":"Not_A_Label"}`, http.StatusBadRequest},
		{"null description is accepted", `{"name":"a3","description":null}`, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.c.CreateClusterWithBodyWithResponse(ctx, nil, "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, tc.body, resp.StatusCode(), tc.want, resp.Body)
			if tc.want == http.StatusBadRequest && resp.ApplicationproblemJSON400 == nil {
				t.Errorf("no problem details in %s", resp.Body)
			}
		})
	}

	// Labels are bounded, so that a label that is stored can be selected and
	// no read grows without limit: at most 64, values of at most 63
	// characters (both in the schema, 400), keys as a selector names them
	// (stated in the contract and checked by the server, 422).
	t.Run("labels are bounded", func(t *testing.T) {
		tooMany := client.Labels{}
		for i := 0; i < 65; i++ {
			tooMany[fmt.Sprintf("k%d", i)] = "v"
		}
		atLimit := client.Labels{strings.Repeat("k", 253): strings.Repeat("v", 63), "example.com/role": ""}
		for i := 0; i < 62; i++ {
			atLimit[fmt.Sprintf("k%d", i)] = "v"
		}
		for name, tc := range map[string]struct {
			labels client.Labels
			want   int
		}{
			"65 labels":                   {tooMany, http.StatusBadRequest},
			"a value of 64 characters":    {client.Labels{"k": strings.Repeat("v", 64)}, http.StatusBadRequest},
			"a value with a space":        {client.Labels{"k": "a b"}, http.StatusBadRequest},
			"a key of 254 characters":     {client.Labels{strings.Repeat("k", 254): "v"}, http.StatusUnprocessableEntity},
			"a key of half a megabyte":    {client.Labels{strings.Repeat("k", 1<<19): "v"}, http.StatusUnprocessableEntity},
			"an empty key":                {client.Labels{"": "v"}, http.StatusUnprocessableEntity},
			"a key that ends with a dash": {client.Labels{"env-": "v"}, http.StatusUnprocessableEntity},
			"a key with a space":          {client.Labels{"a b": "v"}, http.StatusUnprocessableEntity},
			"64 labels at their limits":   {atLimit, http.StatusCreated},
		} {
			labels := tc.labels
			created, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: "labelled", Labels: &labels})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "create with "+name, created.StatusCode(), tc.want, created.Body)
			if tc.want == http.StatusCreated {
				sel := client.LabelSelector(strings.Repeat("k", 253) + "=" + strings.Repeat("v", 63))
				found, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Label: &sel})
				if err != nil {
					t.Fatal(err)
				}
				if found.JSON200 == nil || len(found.JSON200.Items) != 1 || found.JSON200.Items[0].Id != created.JSON201.Id {
					t.Errorf("the longest label that is accepted cannot be selected: %d %s", found.StatusCode(), found.Body)
				}
				continue
			}
			target := createCluster(t, h, "relabelled")
			replaced, err := h.c.ReplaceClusterWithResponse(ctx, target.Id, &client.ReplaceClusterParams{IfMatch: "*"}, client.ClusterReplace{Name: target.Name, Labels: &labels})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "replace with "+name, replaced.StatusCode(), tc.want, replaced.Body)
			if del, err := h.c.DeleteClusterWithResponse(ctx, target.Id); err != nil || del.StatusCode() != http.StatusNoContent {
				t.Fatalf("delete: %v", err)
			}
		}
	})

	t.Run("a digest value must be a digest", func(t *testing.T) {
		// Observed values reach the hub from the agent, not through the API;
		// the schema still refuses a digest without its 64 hex digits.
		ref := h.doc.Components.Schemas["ObservedValue"]
		for _, bad := range []string{
			`{"kind":"digest","digest":{"algorithm":"hmac-sha256","hex":"plain text"}}`,
			`{"kind":"digest","text":"plain text"}`,
			`{"kind":"clear"}`,
		} {
			var v any
			if err := json.Unmarshal([]byte(bad), &v); err != nil {
				t.Fatal(err)
			}
			if err := matchSchema(ref, v); err == nil {
				t.Errorf("ObservedValue accepts %s", bad)
			}
		}
	})

	// A refusal says where the request does not match the contract and
	// never repeats a value of the request: not of the body, not of a
	// parameter, not the name of a member the contract does not have.
	const sent = "value-of-the-request-3f9b"
	for name, call := range map[string]func() (*http.Response, error){
		"a body value of the wrong format": func() (*http.Response, error) {
			return h.c.CreateTokenWithBody(ctx, nil, "application/json", strings.NewReader(`{"description":"d","role":"admin","scope":"fleet","clusterIds":[],"expiresAt":"`+sent+`"}`))
		},
		"a body value that breaks a pattern": func() (*http.Response, error) {
			return h.c.CreateClusterWithBody(ctx, nil, "application/json", strings.NewReader(`{"name":"`+sent+`_"}`))
		},
		"a member the contract does not have": func() (*http.Response, error) {
			return h.c.CreateClusterWithBody(ctx, nil, "application/json", strings.NewReader(`{"name":"echo","`+sent+`":1}`))
		},
		"a nested body value": func() (*http.Response, error) {
			return h.c.CreateRoleBindingWithBody(ctx, nil, "application/json", strings.NewReader(`{"subject":{"kind":"`+sent+`","id":"x"},"role":"admin","scope":"fleet","clusterIds":[]}`))
		},
		"a body that is not JSON": func() (*http.Response, error) {
			return h.c.CreateClusterWithBody(ctx, nil, "application/json", strings.NewReader(`{"name":`+sent))
		},
		"a query value outside its enum": func() (*http.Response, error) {
			return h.c.ListChanges(ctx, &client.ListChangesParams{Sort: ptr(client.ChangeSort(sent))})
		},
		"a query value of the wrong type": func() (*http.Response, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/api/v1alpha1/machines?pageSize="+sent, nil)
			if err != nil {
				return nil, err
			}
			return h.d.Do(req)
		},
		"a query time that is not a time": func() (*http.Response, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+"/api/v1alpha1/audit-events?since="+sent, nil)
			if err != nil {
				return nil, err
			}
			return h.d.Do(req)
		},
	} {
		t.Run("no echo: "+name, func(t *testing.T) {
			resp, err := call()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, name, resp.StatusCode, http.StatusBadRequest, body)
			var p server.Problem
			if err := json.Unmarshal(body, &p); err != nil || p.Detail == nil || !strings.Contains(*p.Detail, "does not match the contract") {
				t.Errorf("the refusal does not say where the request fails: %s", body)
			}
			if strings.Contains(string(body), sent) {
				t.Errorf("the refusal repeats a value of the request: %s", body)
			}
		})
	}
	t.Run("a refusal names the field and the rule", func(t *testing.T) {
		resp, err := h.c.CreateTokenWithBodyWithResponse(ctx, nil, "application/json", strings.NewReader(`{"description":"d","role":"admin","scope":"fleet","clusterIds":[],"expiresAt":"tomorrow"}`))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusBadRequest, resp.Body)
		if d := resp.ApplicationproblemJSON400.Detail; d == nil || !strings.Contains(*d, "the request body") || !strings.Contains(*d, "/expiresAt") {
			t.Errorf("detail %v does not name the body and /expiresAt", resp.ApplicationproblemJSON400.Detail)
		}
	})

	// A field that is not there is named: its name is the contract's. The
	// caller's own wrong name for it is not repeated.
	for name, c := range map[string]struct{ body, want string }{
		"one missing":            {`{"description":"d","role":"admin","scope":"fleet","clusterIds":[]}`, "(required): missing expiresAt"},
		"two missing":            {`{"role":"admin","scope":"fleet","clusterIds":[]}`, "(required): missing description, expiresAt"},
		"another name in place":  {`{"description":"d","role":"admin","scope":"fleet","clusterIds":[],"expires":"2027-01-01T00:00:00Z"}`, "missing expiresAt"},
		"a name not in contract": {`{"description":"d","role":"admin","scope":"fleet","clusterIds":[],"expiresAt":"2027-01-01T00:00:00Z","expires":1}`, "a member the contract does not name"},
		"not JSON":               {`{"description":`, "is not JSON"},
	} {
		t.Run("a refusal says what is missing: "+name, func(t *testing.T) {
			resp, err := h.c.CreateTokenWithBodyWithResponse(ctx, nil, "application/json", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "create", resp.StatusCode(), http.StatusBadRequest, resp.Body)
			if d := resp.ApplicationproblemJSON400.Detail; d == nil || !strings.Contains(*d, c.want) || strings.Contains(*d, `expires"`) {
				t.Errorf("detail %s, want it to say %q", resp.Body, c.want)
			}
		})
	}

	// A body larger than the limit is refused before it is parsed, with
	// problem details the document cannot declare for every operation.
	t.Run("a body over the limit", func(t *testing.T) {
		big := `{"name":"big","description":"` + strings.Repeat("a", httpapi.MaxRequestBody) + `"}`
		for what, chunked := range map[string]bool{"with Content-Length": false, "chunked": true} {
			var body io.Reader = strings.NewReader(big)
			if chunked {
				body = io.NopCloser(body) // no length known: sent in chunks
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.base+"/api/v1alpha1/clusters", body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := h.raw.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			var p server.Problem
			if resp.StatusCode != http.StatusRequestEntityTooLarge || resp.Header.Get("Content-Type") != "application/problem+json" || json.Unmarshal(raw, &p) != nil || p.Status != http.StatusRequestEntityTooLarge {
				t.Errorf("%s: %d %s %s; want 413 problem details", what, resp.StatusCode, resp.Header.Get("Content-Type"), raw)
			}
		}
		list, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Name: &[]string{"big"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 {
			t.Errorf("the refused body created a cluster")
		}
	})

	// Requests that match no operation still get problem details: 404 for a
	// path the contract does not have, 405 with Allow for a method a path of
	// the contract does not have.
	for _, tc := range []struct {
		method, path string
		status       int
		allow        string
	}{
		{http.MethodGet, "/api/v1alpha1/nothing", http.StatusNotFound, ""},
		{http.MethodDelete, "/api/v1alpha1/machines", http.StatusMethodNotAllowed, "GET"},
		{http.MethodPatch, "/api/v1alpha1/clusters/cl-x", http.StatusMethodNotAllowed, "GET, PUT, DELETE"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, tc.method, h.base+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := h.raw.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var p server.Problem
			if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
				t.Fatalf("body is not problem details: %v", err)
			}
			if resp.StatusCode != tc.status || int(p.Status) != tc.status || resp.Header.Get("Content-Type") != "application/problem+json" {
				t.Errorf("%d %s, problem status %d; want %d application/problem+json", resp.StatusCode, resp.Header.Get("Content-Type"), p.Status, tc.status)
			}
			if got := resp.Header.Get("Allow"); got != tc.allow {
				t.Errorf("Allow %q, want %q", got, tc.allow)
			}
		})
	}

	for name, call := range map[string]func() (int, []byte, error){
		"a bad label selector": func() (int, []byte, error) {
			sel := client.LabelSelector("a=b=c")
			r, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Label: &sel})
			return code(r, err)
		},
		"page size 0": func() (int, []byte, error) {
			r, err := h.c.ListMachinesWithResponse(ctx, &client.ListMachinesParams{PageSize: ptr(int32(0))})
			return code(r, err)
		},
		"an unknown sort": func() (int, []byte, error) {
			r, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{Sort: ptr(client.ChangeSort("path"))})
			return code(r, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			status, body, err := call()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, name, status, http.StatusBadRequest, body)
		})
	}
}

// ---------------------------------------------------------------------------
// No read returns an issued secret

// testNoSecretInReads issues a join token and a token that stay valid, then
// calls every GET operation of the contract, and checks that no response of
// the whole run other than the one that issued a secret contains its value:
// not in a body, not in an event of the stream and not in a header.
// testAttachLinks: an attach link is a resource like a join token: created
// then read gives back what was created without what only the create shows,
// a retry does not show the address again, the life is bounded, deleted then
// read is gone. It has no update. The fetch is not an operation of the API;
// TestAttachLinkFetch tests it on the hub.
func testAttachLinks(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := createCluster(t, h, "linking")
	sent := client.AttachLinkCreate{ExpiresInSeconds: ptr(int32(1800))}

	var issued client.AttachLinkIssued
	t.Run("created then read gives back what was created, without the address", func(t *testing.T) {
		before := time.Now().UTC().Truncate(time.Second)
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		issued = *resp.JSON201
		if issued.State != client.AttachLinkActive || issued.ClusterId != cl.Id || issued.ClusterState != client.AttachmentStatePending ||
			!strings.Contains(issued.SecretUrl, "/attach/minosd_attach_") || issued.AgentImage == "" || len(issued.TalosPatches) != 2 ||
			issued.TalosPatches[0].Line != "1.13" || issued.TalosPatches[1].Line != "1.14" || issued.TalosVersions == nil {
			t.Errorf("issued: %s", resp.Body)
		}
		if issued.FetchTrust.Pin == nil && !issued.FetchTrust.PubliclyTrusted {
			t.Errorf("no way to trust the fetch: %s", resp.Body)
		}
		if life := issued.ExpiresAt.Sub(issued.CreatedAt); life != 30*time.Minute {
			t.Errorf("the link lives %s, want the 30 minutes asked for", life)
		}
		if issued.CreatedAt.Before(before) {
			t.Errorf("created at %s, before the request", issued.CreatedAt)
		}
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/clusters/"+cl.Id+"/attach-links/"+issued.Id {
			t.Errorf("Location = %q", got)
		}
		read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		want := asJSON(t, resp.Body).(map[string]any)
		for _, onlyOnCreate := range []string{"secretUrl", "fetchTrust", "viaAgents", "viaAgentsNotOffered", "agentImage", "talosPatches", "clusterState", "talosVersions"} {
			delete(want, onlyOnCreate)
		}
		wantSame(t, "read after create", read.Body, want)
	})

	t.Run("without a life asked for, a link lives an hour", func(t *testing.T) {
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		if life := resp.JSON201.ExpiresAt.Sub(resp.JSON201.CreatedAt); life != time.Hour {
			t.Errorf("the link lives %s, want an hour", life)
		}
	})

	t.Run("a retry with the same Idempotency-Key does not show the address again", func(t *testing.T) {
		params := &client.CreateAttachLinkParams{IdempotencyKey: ptr("link-1")}
		first, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "first", first.StatusCode(), http.StatusCreated, first.Body)
		second, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, params, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replay", second.StatusCode(), http.StatusConflict, second.Body)
		if !strings.Contains(string(second.Body), first.JSON201.Id) || strings.Contains(string(second.Body), "minosd_attach_") {
			t.Errorf("the replay does not name the link created first, or shows its address: %s", second.Body)
		}
		other, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, params, client.AttachLinkCreate{ExpiresInSeconds: ptr(int32(900))})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "same key, other body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
	})

	t.Run("the life is bounded", func(t *testing.T) {
		for _, seconds := range []int32{899, 86401, 0, -1} {
			resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{ExpiresInSeconds: ptr(seconds)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprintf("a life of %d seconds", seconds), resp.StatusCode(), http.StatusBadRequest, resp.Body)
		}
		for _, seconds := range []int32{900, 86400} {
			resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{ExpiresInSeconds: ptr(seconds)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprintf("a life of %d seconds", seconds), resp.StatusCode(), http.StatusCreated, resp.Body)
		}
	})

	t.Run("a link of a cluster that is not there is not made", func(t *testing.T) {
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, "cl-none", nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusNotFound, resp.Body)
	})

	newLink := func(t *testing.T) client.AttachLinkIssued {
		t.Helper()
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		return *resp.JSON201
	}
	stateOf := func(t *testing.T, id string) string {
		t.Helper()
		read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		if read.JSON200 == nil {
			return "gone"
		}
		return string(read.JSON200.State)
	}

	t.Run("a new link ends the links of the cluster that were not fetched", func(t *testing.T) {
		first := newLink(t)
		fetched := newLink(t)
		if got := stateOf(t, first.Id); got != "gone" {
			t.Errorf("a link not fetched, after a new one: %s", got)
		}
		u := fetched.SecretUrl
		if err := h.srv.FetchAttachLink(u[strings.LastIndex(u, "/")+1:]); err != nil {
			t.Fatal(err)
		}
		last := newLink(t)
		if got := stateOf(t, fetched.Id); got != string(client.AttachLinkUsed) {
			t.Errorf("a fetched link, after a new one: %s", got)
		}
		if got := stateOf(t, last.Id); got != string(client.AttachLinkActive) {
			t.Errorf("the new link: %s", got)
		}
	})

	t.Run("listed by state", func(t *testing.T) {
		fresh := newLink(t)
		list, err := h.c.ListAttachLinksWithResponse(ctx, cl.Id, &client.ListAttachLinksParams{State: &[]client.AttachLinkState{client.AttachLinkActive}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != fresh.Id {
			t.Errorf("active links: %s", list.Body)
		}
		used, err := h.c.ListAttachLinksWithResponse(ctx, cl.Id, &client.ListAttachLinksParams{State: &[]client.AttachLinkState{client.AttachLinkUsed}})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(used.JSON200.Items, func(l client.AttachLink) bool { return l.State != client.AttachLinkUsed }) || len(used.JSON200.Items) == 0 {
			t.Errorf("used links: %s", used.Body)
		}
		other, err := h.c.ListAttachLinksWithResponse(ctx, "cl-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list of a cluster that is not there", other.StatusCode(), http.StatusNotFound, other.Body)
	})

	t.Run("the agent's images are both given, pinned by digest, and the observe one is what a link serves", func(t *testing.T) {
		resp, err := h.c.GetAgentImagesWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
		img, manage := resp.JSON200.AgentImage, resp.JSON200.AgentManageImage
		if img == nil || manage == nil {
			t.Fatalf("images: %s", resp.Body)
		}
		if attachpkg.ValidAgentImage(*img) != nil || attachpkg.ValidAgentImage(*manage) != nil || *img == *manage {
			t.Errorf("images not pinned, or the same for both modes: %s", resp.Body)
		}
		if *img != issued.AgentImage {
			t.Errorf("the observe image %q is not the one a link serves, %q", *img, issued.AgentImage)
		}
	})

	t.Run("the hub's read names its version", func(t *testing.T) {
		resp, err := h.c.GetHubWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
		if resp.JSON200 == nil || resp.JSON200.Version == "" {
			t.Errorf("no version: %s", resp.Body)
		}
	})

	t.Run("the fields of a Talos line the hub carries, and a 404 for one it does not", func(t *testing.T) {
		resp, err := h.c.GetTalosLineFieldsWithResponse(ctx, "1.14")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
		if resp.JSON200.Line != "1.14" {
			t.Errorf("line %q", resp.JSON200.Line)
		}
		var config *client.TalosDocumentFields
		for i, d := range resp.JSON200.Documents {
			if d.Kind == "v1alpha1" {
				config = &resp.JSON200.Documents[i]
			}
		}
		if config == nil || !slices.ContainsFunc(config.Fields, func(f client.TalosField) bool { return f.Path == "machine.type" }) {
			t.Errorf("no machine.type among the fields of the machine configuration: %d documents", len(resp.JSON200.Documents))
		}
		none, err := h.c.GetTalosLineFieldsWithResponse(ctx, "1.2")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a line the hub has no schema for", none.StatusCode(), http.StatusNotFound, none.Body)
	})

	t.Run("the link CA read is one CA certificate with its fingerprint, and no key", func(t *testing.T) {
		resp, err := h.c.GetLinkCAWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
		if bytes.Contains(resp.Body, []byte("PRIVATE KEY")) {
			t.Fatalf("the link CA read holds a private key block: %d bytes", len(resp.Body))
		}
		got := []byte(resp.JSON200.Authority)
		block, rest := pem.Decode(got)
		if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
			t.Fatalf("the certificate is not exactly one CERTIFICATE block: %q", resp.JSON200.Authority)
		}
		if err := attachpkg.CheckHubCA(got); err != nil {
			t.Errorf("attach would not take the certificate: %v", err)
		}
		sum := sha256.Sum256(block.Bytes)
		if hex.EncodeToString(sum[:]) != resp.JSON200.Fingerprint {
			t.Errorf("fingerprint %s is not the SHA-256 of the certificate", resp.JSON200.Fingerprint)
		}
		if h.hub != nil {
			if !bytes.Equal(got, h.hub.linkCA.CertificatePEM()) || resp.JSON200.Fingerprint != h.hub.linkCA.Fingerprint() {
				t.Errorf("the read is not the hub's link CA (fingerprint %s, want %s)", resp.JSON200.Fingerprint, h.hub.linkCA.Fingerprint())
			}
		}
	})

	t.Run("the Talos patches are the files minosctl writes, and the create gives the same attach patch", func(t *testing.T) {
		resp, err := h.c.GetTalosAccessPatchesWithResponse(ctx)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
		lines := resp.JSON200.Lines
		if len(lines) != len(attachpkg.Lines) {
			t.Fatalf("patches of %d lines, want %d", len(lines), len(attachpkg.Lines))
		}
		for i, line := range attachpkg.Lines {
			on, _ := attachpkg.AttachPatch(line)
			off, _ := attachpkg.DetachPatch(line)
			if lines[i].Line != string(line) || lines[i].Attach != string(on) || lines[i].Detach != string(off) {
				t.Errorf("Talos %s: %+v", line, lines[i])
			}
			if issued.TalosPatches[i].Line != lines[i].Line || issued.TalosPatches[i].Patch != lines[i].Attach {
				t.Errorf("Talos %s: the create and the read give different attach patches", line)
			}
		}
	})

	t.Run("deleted then read is gone", func(t *testing.T) {
		issued := newLink(t)
		del, err := h.c.DeleteAttachLinkWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		again, err := h.c.DeleteAttachLinkWithResponse(ctx, cl.Id, issued.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "second delete", again.StatusCode(), http.StatusNotFound, again.Body)
	})

	t.Run("a link is read only under its cluster", func(t *testing.T) {
		other := createCluster(t, h, "linking-other")
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		read, err := h.c.GetAttachLinkWithResponse(ctx, other.Id, resp.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read under another cluster", read.StatusCode(), http.StatusNotFound, read.Body)
		del, err := h.c.DeleteAttachLinkWithResponse(ctx, other.Id, resp.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete under another cluster", del.StatusCode(), http.StatusNotFound, del.Body)
	})

	t.Run("detach forgets the links of the cluster", func(t *testing.T) {
		gone := createCluster(t, h, "linking-detached")
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, gone.Id, nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		del, err := h.c.DeleteClusterWithResponse(ctx, gone.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "detach", del.StatusCode(), http.StatusNoContent, del.Body)
		read, err := h.c.GetAttachLinkWithResponse(ctx, gone.Id, resp.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after detach", read.StatusCode(), http.StatusNotFound, read.Body)
	})
}

func testNoSecretInReads(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "secrets")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr(intentV1)}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create intent: %v", err)
	}
	// A description, of a cluster of its own (it writes that cluster's
	// intent), so that its read is made with text.
	described := attach(t, h, "secrets-described")
	if r, err := h.c.CreateClusterDescriptionWithResponse(ctx, described.Id, nil, aDescription("1024")); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create description: %v", err)
	}
	allowApply(t, h, cl)
	ar := newApplyRequest(t, h, cl.Id, 1)
	// An agent update, of a cluster of its own: none is made while an
	// apply request of the cluster is open.
	au := newAgentUpdate(t, h, "secrets-updated")
	// An upgrade request, of a cluster of its own for the same reason.
	up := newUpgradeRequest(t, h, "secrets-upgraded")
	checked := attach(t, h, "secrets-checked")
	allowApply(t, h, checked)
	uc := upgradeCheckOf(t, h, checked.Id)
	// A config import read, of a cluster of its own.
	ci := newConfigImport(t, h, "secrets-imported")
	// Saved whole, so that a machine's rendering of it is read too.
	ciSaved, err := h.c.SaveConfigImportWithResponse(ctx, ci.ClusterId, ci.Id, nil, client.ConfigImportSave{Form: ptr(client.IntentFormWhole)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "save the import", ciSaved.StatusCode(), http.StatusCreated, ciSaved.Body)
	ciProposal, err := h.c.GetConfigImportProposalWithResponse(ctx, ci.ClusterId, ci.Id, &client.GetConfigImportProposalParams{Form: ptr(client.IntentFormWhole)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the saved import's proposal", ciProposal.StatusCode(), http.StatusOK, ciProposal.Body)
	// The agent's comparison of the saved import on its first machine: the
	// read is the text, nothing differs. A preview of that machine is read.
	if err := h.srv.ReportIntent(ciProposal.JSON200.MachineIds[0], server.IntentReport{Comparison: server.Current, IntentVersion: ptr(ciSaved.JSON201.Version),
		TalosVersion: ptr("v1.14.5"), ReportedAt: ptr(time.Now()), Paths: []server.IntentPathResult{}}); err != nil {
		t.Fatalf("the comparison of the saved import: %v", err)
	}
	// A layer of the intent, made after the apply request at version 1.
	layer := newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("secrets")})
	// A stream that is open while the secrets are issued, so that the events
	// about them pass through it and are part of what is searched below.
	live := openStream(t, h, nil)
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)
	tk, err := h.c.CreateTokenWithResponse(ctx, nil, client.TokenCreate{Description: "kept", Role: client.Admin, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}, ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "token", tk.StatusCode(), http.StatusCreated, tk.Body)
	al, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "attach link", al.StatusCode(), http.StatusCreated, al.Body)
	alValue := al.JSON201.SecretUrl[strings.LastIndex(al.JSON201.SecretUrl, "/")+1:]
	h.d.startSweep()
	// A client mistake: the secret value in the place of the id, in calls
	// that find nothing. The value must not come back from the audit log,
	// which is read below like every other resource.
	for what, call := range map[string]func() (int, []byte, error){
		"token": func() (int, []byte, error) {
			r, err := h.c.DeleteTokenWithResponse(ctx, tk.JSON201.Secret)
			return code(r, err)
		},
		"join token": func() (int, []byte, error) {
			r, err := h.c.DeleteJoinTokenWithResponse(ctx, cl.Id, jt.JSON201.Secret)
			return code(r, err)
		},
		"join token of the cluster named by a secret": func() (int, []byte, error) {
			r, err := h.c.DeleteJoinTokenWithResponse(ctx, jt.JSON201.Secret, jt.JSON201.Id)
			return code(r, err)
		},
		"attach link": func() (int, []byte, error) {
			r, err := h.c.DeleteAttachLinkWithResponse(ctx, cl.Id, alValue)
			return code(r, err)
		},
	} {
		status, body, err := call()
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete by the secret value: "+what, status, http.StatusNotFound, body)
	}
	refresh, err := h.c.RefreshClusterWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	op := waitOperation(t, h, *refresh.JSON202)
	user := createUser(t, h, "secrets-user")
	binding, err := h.c.CreateRoleBindingWithResponse(ctx, nil, client.RoleBindingCreate{Subject: client.Subject{Kind: client.SubjectKindUser, Id: user.Id}, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}})
	if err != nil {
		t.Fatal(err)
	}

	machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{ClusterId: &[]string{cl.Id}})
	if err != nil {
		t.Fatal(err)
	}
	audit, err := h.c.ListAuditEventsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads := []func() (int, []byte, error){
		func() (int, []byte, error) { r, err := h.c.ListClustersWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetClusterWithResponse(ctx, cl.Id); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetJoinTokenWithResponse(ctx, cl.Id, jt.JSON201.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListAttachLinksWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) { r, err := h.c.GetTalosAccessPatchesWithResponse(ctx); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetAgentImagesWithResponse(ctx); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetLinkCAWithResponse(ctx); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetHubWithResponse(ctx); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.GetTalosLineFieldsWithResponse(ctx, "1.14")
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, al.JSON201.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterHealthWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterComponentsWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListClusterAccessWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterSettingsWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetUpgradeTargetsWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) { return code(machines, nil) },
		func() (int, []byte, error) { r, err := h.c.ListMachinesWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetMeWithResponse(ctx); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.GetMachineWithResponse(ctx, machines.JSON200.Items[0].Id)
			return code(r, err)
		},
		func() (int, []byte, error) { return code(changes, nil) },
		func() (int, []byte, error) {
			r, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterDescriptionWithResponse(ctx, described.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterDescriptionExportWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterLeadWithResponse(ctx, cl.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 1)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListClusterHistoryWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, layer.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetMachineIntentReportWithResponse(ctx, machines.JSON200.Items[0].Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListApplyRequestsWithResponse(ctx, cl.Id, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetApplyRequestWithResponse(ctx, cl.Id, ar.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListFleetApplyRequestsWithResponse(ctx, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListFleetUpgradeRequestsWithResponse(ctx, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListAgentUpdatesWithResponse(ctx, au.ClusterId, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetAgentUpdateWithResponse(ctx, au.ClusterId, au.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListUpgradeRequestsWithResponse(ctx, up.ClusterId, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetUpgradeRequestWithResponse(ctx, up.ClusterId, up.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListConfigImportsWithResponse(ctx, ci.ClusterId, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.ListUpgradeChecksWithResponse(ctx, uc.ClusterId, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetUpgradeCheckWithResponse(ctx, uc.ClusterId, uc.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetConfigImportWithResponse(ctx, ci.ClusterId, ci.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetConfigImportProposalWithResponse(ctx, ci.ClusterId, ci.Id, &client.GetConfigImportProposalParams{Form: ptr(client.IntentFormWhole)})
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetConfigImportDescriptionWithResponse(ctx, ci.ClusterId, ci.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.RenderClusterIntentWithResponse(ctx, ci.ClusterId, ciProposal.JSON200.MachineIds[0], nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetConfigImportPreviewWithResponse(ctx, ci.ClusterId, ci.Id, ciProposal.JSON200.MachineIds[0])
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetConfigImportDifferencesWithResponse(ctx, ci.ClusterId, ci.Id)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetChangeWithResponse(ctx, changes.JSON200.Items[0].Id)
			return code(r, err)
		},
		func() (int, []byte, error) { r, err := h.c.ListOperationsWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetOperationWithResponse(ctx, op.Id); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.ListNotificationsWithResponse(ctx, nil)
			return code(r, err)
		},
		func() (int, []byte, error) {
			r, err := h.c.GetNotificationReadMarkWithResponse(ctx)
			return code(r, err)
		},
		func() (int, []byte, error) { r, err := h.c.ListUsersWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.GetUserWithResponse(ctx, user.Id); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.ListGroupsWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) { r, err := h.c.ListRoleBindingsWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.GetRoleBindingWithResponse(ctx, binding.JSON201.Id)
			return code(r, err)
		},
		func() (int, []byte, error) { r, err := h.c.ListTokensWithResponse(ctx, nil); return code(r, err) },
		func() (int, []byte, error) {
			r, err := h.c.GetTokenWithResponse(ctx, tk.JSON201.Id)
			return code(r, err)
		},
		func() (int, []byte, error) { return code(audit, nil) },
	}
	for _, e := range audit.JSON200.Items {
		id := e.Id
		reads = append(reads, func() (int, []byte, error) { r, err := h.c.GetAuditEventWithResponse(ctx, id); return code(r, err) })
	}
	// The old import proposes nothing: its refusal is searched like an answer.
	if r, err := h.c.GetIntentImportProposalWithResponse(ctx, cl.Id); err != nil {
		t.Fatal(err)
	} else {
		wantStatus(t, "the old import", r.StatusCode(), http.StatusConflict, r.Body)
	}
	for _, read := range reads {
		status, body, err := read()
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", status, http.StatusOK, body)
	}
	// The stream replays recent events from the start of the run.
	r := openStream(t, h, &client.StreamEventsParams{LastEventID: ptr(h.srv.FirstEventID())})
	// More events than the hub keeps give a reset instead; either ends the read.
	readEvents(t, r, func(e sse) bool { return e.name == "reset" || strings.Contains(e.data, `"kind":"auditEvent"`) })

	// Read the live stream up to the event of a cluster created now: every
	// event since the secrets were issued is then recorded. The replay above
	// does not show that: it may answer with a reset, and it stops early.
	end := createCluster(t, h, "secrets-end")
	hasID := func(e sse, id string) bool { return strings.Contains(e.data, `"id":"`+id+`"`) }
	events := readEvents(t, live, func(e sse) bool { return e.name == "reset" || hasID(e, end.Id) })
	for _, e := range events {
		validateEvent(t, h, e)
	}
	for what, id := range map[string]string{"join token": jt.JSON201.Id, "token": tk.JSON201.Id, "attach link": al.JSON201.Id, "last cluster": end.Id} {
		if !slices.ContainsFunc(events, func(e sse) bool { return hasID(e, id) }) {
			t.Errorf("the live stream did not carry the event of the %s %s, so the events about the issued secrets were not searched", what, id)
		}
	}

	for _, op := range h.operations(http.MethodGet) {
		if !h.d.seenAfter[op] {
			t.Errorf("GET operation %s was not called while the secrets issued for this check were valid", op)
		}
	}

	h.d.mu.Lock()
	defer h.d.mu.Unlock()
	if len(h.d.issued) < 3 {
		t.Fatalf("only %d secrets issued", len(h.d.issued))
	}
	for _, ex := range h.d.exchanges {
		e, issuing := shownOnce[ex.operationID]
		for _, s := range h.d.issued {
			// No header carries an issued value, also not in the response
			// that issues it: the value is in the body, once.
			for name, values := range ex.header {
				if strings.Contains(name, s) || slices.ContainsFunc(values, func(v string) bool { return strings.Contains(v, s) }) {
					t.Errorf("%s (%d) returned an issued secret in the header %s", ex.operationID, ex.status, name)
				}
			}
			if !strings.Contains(ex.body.String(), s) {
				continue
			}
			// Excused: the value this very response issued, once. Another
			// issued value in it (a join token's in the answer that issues
			// a token) is a leak like any other.
			if issuing && ex.status == e.status && ex.issued == s && strings.Count(ex.body.String(), s) == 1 {
				continue
			}
			// The message shows where the value was, not the value.
			t.Errorf("%s (%d) returned an issued secret: %s", ex.operationID, ex.status, strings.ReplaceAll(ex.body.String(), s, "<the issued value>"))
		}
	}
}

// testLoginExchange: the exchange of `minosctl login` takes no credential, and
// a code it did not issue gets 400 with the one fixed detail, with or without
// a credential; a body the contract refuses gets 400 too. Codes are made only
// by a browser sign-in: the whole exchange is tested in internal/auth.
func testLoginExchange(t *testing.T, h *harness) {
	ctx := context.Background()
	for _, id := range noCredential {
		if !slices.Contains(h.operations(), id) {
			t.Errorf("noCredential names %s, which is no operation of the contract", id)
		}
	}
	body := client.LoginCodeExchange{Code: "minosd_logincode_" + strings.Repeat("A", 43), CodeVerifier: strings.Repeat("v", 43), Port: 49152}
	resp, err := h.c.ExchangeLoginCodeWithResponse(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "exchange an unknown code", resp.StatusCode(), http.StatusBadRequest, resp.Body)
	if !strings.Contains(string(resp.Body), "the login code is not valid") {
		t.Errorf("the refusal is not the fixed detail: %s", resp.Body)
	}

	// Without any credential: still the code's answer, never 401.
	closed := &contractDoer{t: t, router: h.router, http: h.closedHTTP, seen: map[string]bool{}, seenAfter: map[string]bool{}}
	c, err := client.NewClientWithResponses(h.closedBase, client.WithHTTPClient(closed))
	if err != nil {
		t.Fatal(err)
	}
	resp, err = c.ExchangeLoginCodeWithResponse(ctx, body)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "exchange without a credential", resp.StatusCode(), http.StatusBadRequest, resp.Body)

	short := body
	short.CodeVerifier = "too-short"
	resp, err = c.ExchangeLoginCodeWithResponse(ctx, short)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "exchange with a verifier the contract refuses", resp.StatusCode(), http.StatusBadRequest, resp.Body)
}
