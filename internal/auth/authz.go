package auth

import (
	"context"
	"net/http"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// where says on what a rule needs its role.
type where int

const (
	// onCluster: on the cluster named in the path.
	onCluster where = iota + 1
	// onFleet: on every cluster, also those attached later.
	onFleet
	// anywhere: on at least one cluster. The handler then shows only what
	// the caller's grants cover.
	anywhere
	// ofCaller: the call is about the caller alone and needs no role, so
	// that a person granted nothing yet can see that they are signed in
	// and hold nothing. Only a rule whose role is NoRole may use it.
	ofCaller
)

// rule is what one operation of the API needs.
type rule struct {
	role  Role
	where where
	// param is the path parameter that names the cluster, for onCluster.
	param string
	// personOnly: only a person who signed in may call this: a browser
	// session or the token of a `minosctl login`, never a token of the
	// kind api, whatever it is granted.
	personOnly bool

	// open: the operation takes no credential (NO_CREDENTIAL of the
	// contract's lint); it checks what it is given itself.
	open bool
}

// rules is the whole permission table: every operation of the contract is
// here, and an operation that is not is refused. A test fails when the
// table and the contract differ.
//
// Viewer reads. Operator also attaches (creating a cluster needs the role on
// the whole fleet, because the new cluster is in no grant yet), detaches,
// refreshes, manages join tokens and attach links, writes the intent and
// asks for applies, agent updates and upgrades. Admin of the whole
// fleet manages users, role bindings and reads the audit log. Anyone with a grant may call the
// token operations; which tokens they act on is decided by the handler: a
// person their own, a token itself only, an admin of the fleet all. Only a
// person, in a browser session, creates one, so that a leaked token cannot
// make itself successors. Anyone whose credential was accepted may ask who
// they are.
var rules = map[string]rule{
	"listClusters": {role: Viewer, where: anywhere},
	// With labels, also admin on the fleet (the handler).
	"createCluster": {role: Operator, where: onFleet},
	"getCluster":    {role: Viewer, where: onCluster, param: "id"},
	// A replace that changes the labels also needs admin on the fleet, which
	// the handler decides: labels decide what a role binding of scope labels
	// covers.
	"replaceCluster": {role: Operator, where: onCluster, param: "id"},
	"deleteCluster":  {role: Operator, where: onCluster, param: "id"},
	"refreshCluster": {role: Operator, where: onCluster, param: "clusterId"},

	"createJoinToken": {role: Operator, where: onCluster, param: "clusterId"},
	"listJoinTokens":  {role: Viewer, where: onCluster, param: "clusterId"},
	"getJoinToken":    {role: Viewer, where: onCluster, param: "clusterId"},
	"deleteJoinToken": {role: Operator, where: onCluster, param: "clusterId"},

	// An attach link issues a join token when it is fetched: managed by
	// whoever may manage join tokens.
	"createAttachLink": {role: Operator, where: onCluster, param: "clusterId"},
	"listAttachLinks":  {role: Viewer, where: onCluster, param: "clusterId"},
	"getAttachLink":    {role: Viewer, where: onCluster, param: "clusterId"},
	"deleteAttachLink": {role: Operator, where: onCluster, param: "clusterId"},
	// The Talos patches of attach and detach are the same for every
	// cluster and hold no secret: read by anyone with a grant.
	"getTalosAccessPatches": {role: Viewer, where: anywhere},
	"getAgentImages":        {role: Viewer, where: anywhere},
	// The link CA certificate is public; read by anyone with a grant, as
	// whoever attaches holds one.
	"getLinkCA": {role: Viewer, where: anywhere},

	"getClusterHealth":     {role: Viewer, where: onCluster, param: "clusterId"},
	"getClusterComponents": {role: Viewer, where: onCluster, param: "clusterId"},
	"getClusterSettings":   {role: Viewer, where: onCluster, param: "clusterId"},
	"listClusterMachines":  {role: Viewer, where: onCluster, param: "clusterId"},

	// A cluster's intent: read by its viewers, written by its operators,
	// like the cluster itself. While the agent only reports against it,
	// an intent changes nothing in a cluster. A machine's report is read
	// like the machine: the handler shows only machines of clusters the
	// caller may read.
	// A cluster's description is the owner's files, kept and read back:
	// written like the intent, read like it (a viewer without the text).
	"createClusterDescription": {role: Operator, where: onCluster, param: "clusterId"},
	"getClusterDescription":    {role: Viewer, where: onCluster, param: "clusterId"},
	// The export reads the intent: a viewer gets its paths only.
	"getClusterDescriptionExport": {role: Viewer, where: onCluster, param: "clusterId"},
	// Who leads the configuration: read by viewers; changed by operators,
	// who may write the description themselves, and only by a person, so
	// that no token moves the lead or deletes a writer's token.
	"getClusterLead":            {role: Viewer, where: onCluster, param: "clusterId"},
	"replaceClusterLead":        {role: Operator, where: onCluster, param: "clusterId", personOnly: true},
	"replaceClusterDescription": {role: Operator, where: onCluster, param: "clusterId"},
	"deleteClusterDescription":  {role: Operator, where: onCluster, param: "clusterId"},

	"createClusterIntent":  {role: Operator, where: onCluster, param: "clusterId"},
	"getClusterIntent":     {role: Viewer, where: onCluster, param: "clusterId"},
	"replaceClusterIntent": {role: Operator, where: onCluster, param: "clusterId"},
	"editClusterIntent":    {role: Operator, where: onCluster, param: "clusterId"},
	"deleteClusterIntent":  {role: Operator, where: onCluster, param: "clusterId"},
	"listIntentPaths":      {role: Viewer, where: onCluster, param: "clusterId"},
	// A validation of a text stores nothing and changes nothing: read
	// like the intent.
	"validateIntentText": {role: Viewer, where: onCluster, param: "clusterId"},
	// A format of a text stores nothing and changes nothing either.
	"formatIntentText": {role: Viewer, where: onCluster, param: "clusterId"},
	// An import proposal stores nothing, and holds values of the
	// cluster's configuration in clear, as the intent's text does: read by
	// those who read the text.
	"getIntentImportProposal": {role: Operator, where: onCluster, param: "clusterId"},
	"renderClusterIntent":     {role: Operator, where: onCluster, param: "clusterId"},
	// A config import reads the machines' configurations in clear, Talos's
	// secrets excepted, and its save makes a version of the intent: every
	// operation of it is an operator's.
	"createConfigImport":         {role: Operator, where: onCluster, param: "clusterId"},
	"listConfigImports":          {role: Operator, where: onCluster, param: "clusterId"},
	"getConfigImport":            {role: Operator, where: onCluster, param: "clusterId"},
	"deleteConfigImport":         {role: Operator, where: onCluster, param: "clusterId"},
	"getConfigImportProposal":    {role: Operator, where: onCluster, param: "clusterId"},
	"getConfigImportDescription": {role: Operator, where: onCluster, param: "clusterId"},
	"getConfigImportPreview":     {role: Operator, where: onCluster, param: "clusterId"},
	"getConfigImportDifferences": {role: Operator, where: onCluster, param: "clusterId"},
	"planConfigImportResolution": {role: Operator, where: onCluster, param: "clusterId"},
	"resolveConfigImport":        {role: Operator, where: onCluster, param: "clusterId"},
	"saveConfigImport":           {role: Operator, where: onCluster, param: "clusterId"},
	// The revert of an apply makes a version of the intent: like a save.
	"revertClusterIntent": {role: Operator, where: onCluster, param: "clusterId"},
	// The intent's targeted layers are read and written like the intent.
	"listIntentLayers":   {role: Viewer, where: onCluster, param: "clusterId"},
	"createIntentLayer":  {role: Operator, where: onCluster, param: "clusterId"},
	"getIntentLayer":     {role: Viewer, where: onCluster, param: "clusterId"},
	"replaceIntentLayer": {role: Operator, where: onCluster, param: "clusterId"},
	"editIntentLayer":    {role: Operator, where: onCluster, param: "clusterId"},
	"deleteIntentLayer":  {role: Operator, where: onCluster, param: "clusterId"},
	// The kept versions of the intent are read like the intent.
	"listClusterIntentVersions": {role: Viewer, where: onCluster, param: "clusterId"},
	"getClusterIntentVersion":   {role: Viewer, where: onCluster, param: "clusterId"},
	"listClusterHistory":        {role: Viewer, where: onCluster, param: "clusterId"},
	"listIntentReports":         {role: Viewer, where: onCluster, param: "clusterId"},
	"getMachineIntentReport":    {role: Viewer, where: anywhere},

	// Apply requests: viewers read them, operators make and cancel them,
	// like the intent.
	"createApplyRequest": {role: Operator, where: onCluster, param: "clusterId"},
	"listApplyRequests":  {role: Viewer, where: onCluster, param: "clusterId"},
	"getApplyRequest":    {role: Viewer, where: onCluster, param: "clusterId"},
	"cancelApplyRequest": {role: Operator, where: onCluster, param: "clusterId"},
	// The requests of the whole fleet: the handler shows only those of the
	// clusters the caller may read, as the list of clusters does.
	"listFleetApplyRequests":   {role: Viewer, where: anywhere},
	"listFleetUpgradeRequests": {role: Viewer, where: anywhere},

	// Agent updates: asked for by whoever may ask for an apply request of
	// the cluster, read by its viewers.
	"createAgentUpdate": {role: Operator, where: onCluster, param: "clusterId"},
	"listAgentUpdates":  {role: Viewer, where: onCluster, param: "clusterId"},
	"getAgentUpdate":    {role: Viewer, where: onCluster, param: "clusterId"},

	// Upgrade requests: made, canceled, paused and resumed by whoever may
	// ask for an apply request of the cluster, read by its viewers.
	"createUpgradeRequest": {role: Operator, where: onCluster, param: "clusterId"},
	// A check changes nothing, and asks as much of the cluster as a
	// request's start: whoever may make the request asks, whoever reads
	// requests reads.
	"createUpgradeCheck":   {role: Operator, where: onCluster, param: "clusterId"},
	"listUpgradeChecks":    {role: Viewer, where: onCluster, param: "clusterId"},
	"getUpgradeCheck":      {role: Viewer, where: onCluster, param: "clusterId"},
	"deleteUpgradeCheck":   {role: Operator, where: onCluster, param: "clusterId"},
	"listUpgradeRequests":  {role: Viewer, where: onCluster, param: "clusterId"},
	"getUpgradeRequest":    {role: Viewer, where: onCluster, param: "clusterId"},
	"cancelUpgradeRequest": {role: Operator, where: onCluster, param: "clusterId"},
	"resumeUpgradeRequest": {role: Operator, where: onCluster, param: "clusterId"},
	"pauseUpgradeRequest":  {role: Operator, where: onCluster, param: "clusterId"},
	// Deleting pods past their budgets during a wait, as a resume picks
	// them at a pause.
	"deleteHeldPods": {role: Operator, where: onCluster, param: "clusterId"},
	// Running the rest without pauses resumes a paused request as resume
	// does.
	"runUpgradeRequestWithoutPauses": {role: Operator, where: onCluster, param: "clusterId"},
	// The versions an upgrade request may name, with the hub's checks of
	// each, read by the cluster's viewers like its health.
	"getUpgradeTargets": {role: Viewer, where: onCluster, param: "clusterId"},

	"listMachines":   {role: Viewer, where: anywhere},
	"getMachine":     {role: Viewer, where: anywhere},
	"listChanges":    {role: Viewer, where: anywhere},
	"getChange":      {role: Viewer, where: anywhere},
	"listOperations": {role: Viewer, where: anywhere},
	"getOperation":   {role: Viewer, where: anywhere},
	"streamEvents":   {role: Viewer, where: anywhere},
	// The bell: the handler shows only the notifications of the clusters
	// the caller may read, and the caller's own read mark.
	"listNotifications":           {role: Viewer, where: anywhere},
	"getNotificationReadMark":     {role: Viewer, where: anywhere},
	"replaceNotificationReadMark": {role: Viewer, where: anywhere},

	"createUser":  {role: Admin, where: onFleet},
	"listUsers":   {role: Admin, where: onFleet},
	"getUser":     {role: Admin, where: onFleet},
	"replaceUser": {role: Admin, where: onFleet},
	"deleteUser":  {role: Admin, where: onFleet},

	// The groups the hub has seen at sign-ins: who belongs to what in the
	// identity provider is the fleet's access, read by its admins only.
	"listGroups": {role: Admin, where: onFleet},

	// Who reaches one cluster and from where: read by its viewers, who
	// learn only who else may act on what they may see. Fleet-wide reads
	// of access stay with the admins.
	"listClusterAccess": {role: Viewer, where: onCluster, param: "clusterId"},

	"createRoleBinding":  {role: Admin, where: onFleet},
	"listRoleBindings":   {role: Admin, where: onFleet},
	"getRoleBinding":     {role: Admin, where: onFleet},
	"replaceRoleBinding": {role: Admin, where: onFleet},
	"deleteRoleBinding":  {role: Admin, where: onFleet},

	"createToken": {role: Viewer, where: anywhere, personOnly: true},

	"listTokens":  {role: Viewer, where: anywhere},
	"getToken":    {role: Viewer, where: anywhere},
	"deleteToken": {role: Viewer, where: anywhere},

	// The end of minosctl login takes no credential: the code is checked
	// by the exchange itself.
	"exchangeLoginCode": {open: true},

	"listAuditEvents": {role: Admin, where: onFleet},
	"getAuditEvent":   {role: Admin, where: onFleet},

	"getMe": {role: NoRole, where: ofCaller},

	// The hub's own version, for the console's status line.
	"getHub": {role: Viewer, where: anywhere},

	// The fields of a Talos line's published schema, for the console's completion.
	"getTalosLineFields": {role: Viewer, where: anywhere},
}

// descriptionOps are all a token limited to a description may call, each
// still under its rule and the token's one cluster: what `minosctl
// describe pull`, `plan` and `push` need, and asking who it is. Never the
// description's delete, an apply, or any write of the intent.
var descriptionOps = map[string]bool{
	"getMe":                       true,
	"getCluster":                  true,
	"getClusterIntent":            true,
	"getClusterDescription":       true,
	"getClusterDescriptionExport": true,
	"createClusterDescription":    true,
	"replaceClusterDescription":   true,
	"getClusterLead":              true,
}

// Allowed reports whether the principal may call an operation; clusterOf
// returns the value of a path parameter. The reason is for the hub's log,
// not for the caller.
func Allowed(p *Principal, operationID string, clusterOf func(param string) string) (ok bool, reason string) {
	r, known := rules[operationID]
	if known && r.open {
		// The contract takes no credential for it, so the request was
		// not authenticated; a principal it may carry is not looked at.
		return true, ""
	}
	if p == nil {
		return false, "no principal"
	}
	if !known {
		return false, "no rule for this operation"
	}
	if r.personOnly && !p.IsPerson() {
		return false, "only a signed-in person may do this, not a token of the kind api"
	}
	switch p.Limit {
	case "":
	case store.TokenLimitDescription:
		if !descriptionOps[operationID] {
			return false, "a token limited to a cluster's description may not do this"
		}
	default:
		return false, "a token of a limit this hub does not understand"
	}
	var has Role
	switch r.where {
	case onCluster:
		id := clusterOf(r.param)
		if id == "" {
			return false, "the operation names no cluster"
		}
		has = p.RoleOn(id)
	case onFleet:
		has = p.FleetRole()
	case anywhere:
		has = p.AnyRole()
	case ofCaller:
		if r.role != NoRole {
			return false, "a rule about the caller that asks for a role"
		}
	default:
		return false, "a rule this hub does not understand"
	}
	if has < r.role {
		return false, "needs " + r.role.String() + ", has " + has.String()
	}
	return true, ""
}

// forbiddenDetail is all a caller is told when their credential is valid
// and does not allow the call.
const forbiddenDetail = "this credential does not allow the operation"

// Authorize is the step between the authenticator and the handlers of the
// API: it lets a call through only when the permission table allows it for
// the principal of the request. The operationID it is given is the Go name
// of the generated code, which upper-cases the first letter of the
// contract's.
func (s *Service) Authorize(next server.StrictHandlerFunc, operationID string) server.StrictHandlerFunc {
	contractID := lowerFirst(operationID)
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		p := From(ctx)
		ok, reason := Allowed(p, contractID, r.PathValue)
		if !ok {
			actor := ""
			if p != nil {
				actor = p.Caller()
			}
			s.log.InfoContext(ctx, "call denied", "operation", contractID, "actor", actor, "reason", reason)
			if s.OnDenied != nil {
				s.OnDenied(contractID)
			}
			httpapi.WriteProblem(w, http.StatusForbidden, forbiddenDetail)
			return nil, nil
		}
		return next(ctx, w, r, request)
	}
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	b := []byte(s)
	if b[0] >= 'A' && b[0] <= 'Z' {
		b[0] += 'a' - 'A'
	}
	return string(b)
}

// Operations returns the operations the permission table knows.
func Operations() []string {
	out := make([]string, 0, len(rules))
	for id := range rules {
		out = append(out, id)
	}
	return out
}
