//go:build devserver

package main

// What the agent link and the clock would do to the invented fleet, on
// request, so that every state of the console's add and remove wizards can
// be shown and tested in a browser. These paths are the development
// server's own, outside /api: no client of the contract calls them, and the
// hub has none of them. They answer POST only, behind the same guard as
// everything else here (guard.go).
//
//	POST /dev/attach/{value}            something fetches an attach link (value: the last part of its address)
//	POST /dev/clusters/{id}/enrol       the agent joins with a new join token and reports a small cluster
//	POST /dev/clusters/{id}/goodbye     the agent says goodbye: detached
//	POST /dev/clusters/{id}/silence     the agent stops reporting: disconnected
//	POST /dev/clusters/{id}/expire-links  the cluster's unused attach links expire now
//	POST /dev/clusters/{id}/mode/{mode}   the agent says it observes or manages (observe, manage)
//	POST /dev/clusters/{id}/apply/{step}  the agent reports a step of the newest unfinished apply
//	POST /dev/clusters/{id}/compared      the agent compares the machines whose report is of an earlier version
//	                                      request (take, run, stop, done, fail, refuse, unsure, lost, nottaken)
//	POST /dev/clusters/{id}/runs-upgrades   the agent says, in a new session, that it runs upgrade requests,
//	                                        of Kubernetes too and in steps
//	POST /dev/clusters/{id}/upgrade/{step}  the agent reports a step of the newest unfinished upgrade
//	                                        request (take, run, pause, step, done, rollback, stop)

import (
	"context"
	"net/http"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

func devHandler(srv *memory.Server) http.Handler {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, err error) {
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("POST /dev/attach/{value}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.FetchAttachLink(r.PathValue("value")))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/enrol", func(w http.ResponseWriter, r *http.Request) {
		answer(w, enrol(srv, r.PathValue("id"), time.Now().UTC()))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/goodbye", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.SetAttachmentState(r.PathValue("id"), server.AttachmentStateDetached))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/silence", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.SetAttachmentState(r.PathValue("id"), server.AttachmentStateDisconnected))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/expire-links", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.ExpireAttachLinks(r.PathValue("id")))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/mode/{mode}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("mode") {
		case "manage", "observe":
			answer(w, srv.SetAgentMode(r.PathValue("id"), r.PathValue("mode") == "manage", true))
		default:
			http.Error(w, "mode is observe or manage", http.StatusNotFound)
		}
	})
	mux.HandleFunc("POST /dev/clusters/{id}/apply/{step}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, reportApply(srv, r.PathValue("id"), r.PathValue("step"), time.Now().UTC()))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/compared", func(w http.ResponseWriter, r *http.Request) {
		answer(w, compareAll(r.Context(), srv, r.PathValue("id"), time.Now().UTC()))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/runs-upgrades", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.SetAgentUpgradesSteps(r.PathValue("id")))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/answers-checks", func(w http.ResponseWriter, r *http.Request) {
		answer(w, srv.SetAgentUpgradesChecks(r.PathValue("id")))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/check/{what}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, answerCheck(srv, r.PathValue("id"), r.PathValue("what")))
	})
	mux.HandleFunc("POST /dev/clusters/{id}/upgrade/{step}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, reportUpgrade(srv, r.PathValue("id"), r.PathValue("step"), time.Now().UTC()))
	})
	return mux
}

// enrol joins an agent to a cluster as a fetched link's join token would,
// and reports three control planes.
func enrol(srv *memory.Server, clusterID string, now time.Time) error {
	resp, err := srv.CreateJoinToken(context.Background(), server.CreateJoinTokenRequestObject{
		ClusterId: clusterID,
		Body:      &server.CreateJoinTokenJSONRequestBody{ExpiresAt: now.Add(time.Hour)},
	})
	if err != nil {
		return err
	}
	issued, ok := resp.(server.CreateJoinToken201JSONResponse)
	if !ok {
		return errNoCluster
	}
	if _, err := srv.UseJoinToken(issued.Body.Secret); err != nil {
		return err
	}
	c := demoCluster{name: "joined", size: 3, talos: "v1.14.5", kube: "v1.36.2", health: server.HealthStatusHealthy}
	return srv.Observe(clusterID, observation(clusterID, c, 0, now))
}

type devError string

func (e devError) Error() string { return string(e) }

const errNoCluster = devError("no such cluster")
