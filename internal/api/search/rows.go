package search

import (
	"github.com/minosfleet/minosd/internal/api/server"
)

// The texts each list searches: what its row shows, in the words of the
// contract's description of q for that list. A name that the row shows
// beside an id (a cluster's, a user's) is passed in by the caller, who has
// read it; "" when it has none.

// Cluster is the text of a row of listClusters.
func Cluster(c server.Cluster) []string {
	t := []string{c.Name, string(c.Attachment.State), string(c.Attachment.Mode)}
	if c.Description != nil {
		t = append(t, *c.Description)
	}
	if c.Labels != nil {
		for k, v := range *c.Labels {
			t = append(t, k+"="+v)
		}
	}
	if c.Observed == nil {
		return append(t, string(server.HealthStatusUnknown))
	}
	t = append(t, string(c.Observed.Health))
	t = append(t, c.Observed.TalosVersions...)
	if c.Observed.KubernetesVersion != nil {
		t = append(t, *c.Observed.KubernetesVersion)
	}
	return t
}

// Machine is the text of a row of the machine lists; cluster is the name of
// the machine's cluster.
func Machine(m server.Machine, cluster string) []string {
	t := []string{m.Hostname, string(m.Role), string(m.Stage), m.Versions.Talos, cluster}
	if m.Role == server.Controlplane {
		t = append(t, "control plane")
	}
	if m.Ready {
		t = append(t, "ready")
	} else {
		t = append(t, "not ready")
	}
	if m.Versions.Kubelet != nil {
		t = append(t, *m.Versions.Kubelet)
	}
	return append(t, m.Addresses...)
}

// Change is the text of a row of listChanges; cluster is the name of the
// change's cluster.
func Change(c server.Change, cluster string) []string {
	return []string{c.Path, string(c.Kind), cluster}
}

// User is the text of a row of listUsers.
func User(u server.User) []string {
	t := []string{u.Issuer, u.Subject}
	if u.DisplayName != nil {
		t = append(t, *u.DisplayName)
	}
	if u.Email != nil {
		t = append(t, *u.Email)
	}
	if u.Disabled {
		return append(t, "disabled")
	}
	return append(t, "active")
}

// Group is the text of a row of listGroups.
func Group(g server.Group) []string { return []string{g.Name} }

// RoleBinding is the text of a row of listRoleBindings. subject holds the
// names of a user subject (display name and e-mail address), clusters the
// names of the clusters it lists.
func RoleBinding(b server.RoleBinding, subject, clusters []string) []string {
	t := []string{b.Subject.Id, string(b.Subject.Kind), string(b.Role), string(b.Scope)}
	t = append(t, subject...)
	return append(t, clusters...)
}

// AuditEvent is the text of a row of listAuditEvents; actor holds the names
// of a user actor (display name and e-mail address).
func AuditEvent(e server.AuditEvent, actor []string) []string {
	t := append([]string{e.Action, string(e.Actor.Kind), string(e.Outcome)}, actor...)
	for _, p := range []*string{e.Actor.Id, e.Actor.Name, e.Reason} {
		if p != nil {
			t = append(t, *p)
		}
	}
	if e.Resource != nil {
		t = append(t, e.Resource.Type)
		if e.Resource.Id != nil {
			t = append(t, *e.Resource.Id)
		}
	}
	return t
}
