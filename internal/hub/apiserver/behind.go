package apiserver

import (
	"context"
	"slices"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// behindOf compares a cluster's observed versions with the hub's last
// finished upgrade of each kind: the newest request that ended done over
// every machine. A kind is behind when a version seen is older than that
// request's version and the view was observed after the request ended, so a
// view read before the upgrade finished never counts. Nil when nothing is
// behind. The requests are as ListUpgradeRequests gives them.
func behindOf(o *server.ClusterObserved, requests []store.UpgradeRequest) []server.ClusterBehind {
	if o == nil {
		return nil
	}
	seen := map[server.UpgradeKind][]string{
		server.UpgradeKindTalos:      o.TalosVersions,
		server.UpgradeKindKubernetes: versionsOf(o.KubernetesVersions),
	}
	var out []server.ClusterBehind
	for _, kind := range []server.UpgradeKind{server.UpgradeKindTalos, server.UpgradeKindKubernetes} {
		last := lastDone(requests, string(kind))
		if last == nil || !semver.IsValid(last.ToVersion) {
			continue
		}
		ended := store.Time(last.EndedAt.Int64)
		if !o.ObservedAt.After(ended) {
			continue
		}
		var older []string
		for _, v := range seen[kind] {
			if semver.IsValid(v) && semver.Compare(v, last.ToVersion) < 0 {
				older = append(older, v)
			}
		}
		if len(older) == 0 {
			continue
		}
		slices.SortFunc(older, semver.Compare)
		out = append(out, server.ClusterBehind{
			Kind:        kind,
			Expected:    last.ToVersion,
			Older:       older,
			RequestId:   last.ID,
			EndedAt:     ended,
			RequestedBy: server.Actor{Kind: server.ActorKind(last.RequestedByKind), Id: store.StringPtr(last.RequestedByID)},
		})
	}
	return out
}

// readSince keeps, of what behindOf found, what was read after the upgrade
// ended. A view gives a machine that did not answer the Talos version it was
// last seen with. Seen before the upgrade ended, that version says nothing
// of what came after; seen since, it goes on saying that the cluster went
// back while the machine does not answer. The Kubernetes versions of a view
// are only those of machines read for it.
func readSince(behind []server.ClusterBehind, machines []server.Machine) []server.ClusterBehind {
	var out []server.ClusterBehind
	for _, b := range behind {
		if b.Kind == server.UpgradeKindTalos {
			b.Older = slices.DeleteFunc(b.Older, func(v string) bool {
				return !slices.ContainsFunc(machines, func(m server.Machine) bool {
					return m.Versions.Talos == v && m.LastSeenAt.After(b.EndedAt)
				})
			})
			if len(b.Older) == 0 {
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

// lastDone is the request of the kind that ended done over every machine
// most recently, or nil.
func lastDone(requests []store.UpgradeRequest, kind string) *store.UpgradeRequest {
	var last *store.UpgradeRequest
	for i := range requests {
		r := &requests[i]
		if r.Kind != kind || r.State != string(server.UpgradeDone) || r.ChosenMachines.Valid || !r.EndedAt.Valid {
			continue
		}
		if last == nil || r.EndedAt.Int64 > last.EndedAt.Int64 || (r.EndedAt.Int64 == last.EndedAt.Int64 && r.ID > last.ID) {
			last = r
		}
	}
	return last
}

func versionsOf(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// withBehind sets each cluster's observed behind from the hub's upgrade
// requests and its machines, the upgrades its description asks for, and
// whether its agent's form has to move. A cluster whose requests or machines cannot be
// read is left without it, and the failure is logged: the read of the
// clusters does not fail for it.
func (s *Server) withBehind(ctx context.Context, clusters []server.Cluster) {
	err := s.store.Read(ctx, func(q store.Queries) error {
		for i := range clusters {
			if err := setLead(ctx, q, &clusters[i]); err != nil {
				return err
			}
			o := clusters[i].Observed
			if o == nil {
				continue
			}
			// An agent in a Deployment on a cluster upgraded to the line of
			// the agent Talos runs, outside minosd, is said: its owner
			// detaches and attaches again.
			deployment, err := deploymentForm(ctx, q, clusters[i].Id)
			if err != nil {
				s.log.WarnContext(ctx, "the bindings of a cluster could not be read", "cluster", clusters[i].Id, "error", err.Error())
			} else if upgradetargets.RunsContainerLine(o.TalosVersions, !deployment) {
				o.AgentFormMove = ptr(true)
			}
			requests, err := q.ListUpgradeRequests(ctx, clusters[i].Id)
			if err != nil {
				s.log.WarnContext(ctx, "the upgrade requests of a cluster could not be read", "cluster", clusters[i].Id, "error", err.Error())
				continue
			}
			asked, err := requestedUpgrades(ctx, q, clusters[i].Id, o, requests)
			if err != nil {
				s.log.WarnContext(ctx, "the description of a cluster could not be read", "cluster", clusters[i].Id, "error", err.Error())
			} else if len(asked) > 0 {
				o.RequestedUpgrades = &asked
			}
			b := behindOf(o, requests)
			if len(b) == 0 {
				continue
			}
			machines, err := clusterMachines(ctx, q, clusters[i].Id)
			if err != nil {
				s.log.WarnContext(ctx, "the machines of a cluster could not be read", "cluster", clusters[i].Id, "error", err.Error())
				continue
			}
			b = readSince(b, machines)
			for j := range b {
				if err := nameActors(ctx, q, &b[j].RequestedBy); err != nil {
					return err
				}
			}
			if len(b) > 0 {
				o.Behind = &b
			}
		}
		return nil
	})
	if err != nil {
		s.log.WarnContext(ctx, "the clusters' last upgrades could not be read", "error", err.Error())
	}
}
