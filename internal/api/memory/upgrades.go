package memory

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Upgrade requests. There is no agent here: SetAgentUpgrades stands in for
// what the agent says in its Hello, and ReportUpgrade for its reports of a
// request it was given, held to the hub's rules. A request that nobody
// reports stays as it is: this server does not end a request by time.

func upgradeProblem(detail string, why server.UpgradeConflict) server.UpgradeProblem {
	p := problem(409, detail)
	return server.UpgradeProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func upgradeRefused(detail string, rule server.UpgradeCreateRule) server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse {
	p := problem(422, detail)
	out := server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
	if rule != "" {
		out.Rule = &rule
	}
	return out
}

func upgradeFinal(s server.UpgradeRequestState) bool {
	return s == server.UpgradeDone || s == server.UpgradeFailed || s == server.UpgradeCanceled
}

func upgradeLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/upgrade-requests/" + id
}

// talosVersion is the form of toVersion: "v", three numbers, and an
// optional pre-release (group 4).
var talosVersion = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// openUpgradeOf says that the cluster has an upgrade request that has not
// ended.
func (s *Server) openUpgradeOf(clusterID string) bool {
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID && !upgradeFinal(r.State) {
			return true
		}
	}
	return false
}

// upgradeRun is what the hub keeps of a request given to an agent.
type upgradeRun struct {
	// machines are the ids of the machines the request runs on: the chosen
	// ones, or those of the cluster's view when a request of every machine
	// was given (it is frozen then).
	machines []string
	// session is the session of the cluster's agent that runs it: a later
	// session takes it over at its next report.
	session int
	// resumed: a caller resumed its pause after the first worker.
	resumed bool
	// agentEnded: the agent reported the run's end.
	agentEnded bool
	// heard is when the run was given or last reported.
	heard time.Time
	// pauseHeld: taken over while paused, not resumed since.
	pauseHeld bool
	// next is the step the agent said its pause waits before.
	next *server.UpgradeStep
}

// showNext shows the step a paused request waits before, while it is
// paused.
func (s *Server) showNext(r *server.UpgradeRequest) {
	r.NextStep = nil
	run := s.upgradeRuns[r.Id]
	if r.State != server.UpgradePaused || run == nil || run.next == nil {
		return
	}
	n := *run.next
	if id := MachineID(r.ClusterId, n.Machine); s.machines[id] != nil {
		n.MachineId = &id
	}
	r.NextStep = &n
}

// upgradeNextStep holds the step a paused report names to the request, as
// the hub does: one of the report's machines (or the last report's), and a
// part of the request's kind for that machine's role.
func (s *Server) upgradeNextStep(r *server.UpgradeRequest, n *server.UpgradeStep, machines []server.MachineUpgradeProgress) error {
	of := machines
	if len(of) == 0 {
		of = r.Machines
	}
	i := slices.IndexFunc(of, func(m server.MachineUpgradeProgress) bool { return m.Machine == n.Machine })
	switch {
	case i < 0:
		return errors.New("a pause before a machine the report does not name")
	case !n.Part.Valid():
		return errors.New("a step's part that is not one of the list")
	case r.Kind != server.UpgradeKindKubernetes && n.Part != server.UpgradeStepMachine:
		return errors.New("a step of a Talos upgrade that is not a whole machine")
	case r.Kind == server.UpgradeKindKubernetes && n.Part != server.UpgradeStepKubelet && !of[i].ControlPlane:
		return errors.New("a step of a worker that is not its kubelet")
	}
	return nil
}

// upgradeTakeoverQuiet is how long a run goes unheard before a later
// session takes it over, as the hub counts it.
const upgradeTakeoverQuiet = 2 * time.Minute

// Advance moves on by d the clock a takeover's quiet is judged by, for a
// test of what waits; nothing else of this server is moved.
func (s *Server) Advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upgradeLater += d
}

// upgradeHolds says that the request, which the hub ended after the agent
// began it and without the agent's own end, still holds its cluster at
// now: until its drain timeout and ten minutes past its end.
func (s *Server) upgradeHolds(r *server.UpgradeRequest) bool {
	run := s.upgradeRuns[r.Id]
	if !upgradeFinal(r.State) || run == nil || run.agentEnded || r.StartedAt == nil || r.EndedAt == nil {
		return false
	}
	return s.now().Before(r.EndedAt.Add(time.Duration(r.DrainTimeoutSeconds)*time.Second + 10*time.Minute))
}

// MachineUpgradeReasons is the agent's closed list of the reasons of a
// machine of an upgrade run, as this server holds a report to it.
func MachineUpgradeReasons() []string {
	return slices.Sorted(maps.Keys(machineUpgradeReasons))
}

// machineUpgradeReasons is the agent's closed list of a machine's reasons.
var machineUpgradeReasons = map[string]bool{
	"busy": true, "unreachable": true, "membersUnknown": true, "tooManyMachines": true, "chosenMachineGone": true,
	"ownMachineUnknown": true, "twoControlPlanes": true, "requestNotValid": true, "versionUnknown": true, "notNewer": true,
	"pathRefused": true, "talosTooOld": true, "kubernetesUnknown": true, "kubernetesNotSupported": true, "schematicUnknown": true,
	"agentFormMove":         true,
	"extensionsNoSchematic": true, "schematicNotAcknowledged": true, "schematicNotExtensionsOnly": true, "ownSchematicNotExtensionsOnly": true, "stockOtherArch": true, "kernelArgsConflict": true, "installerRefusesConfig": true, "volumesNotReady": true, "notFactory": true, "secureBoot": true, "platformUnknown": true, "registryUnreachable": true, "installerNotFound": true,
	"signatureMissing": true, "signatureInvalid": true, "signerNotFactory": true, "otherDigest": true, "notSignature": true,
	"otherInstaller": true, "notHealthyBefore": true, "versionChanged": true, "etcdUnhealthy": true, "pullFailed": true,
	"installFailed": true, "installNotAnswered": true, "cordonFailed": true, "cordoning": true, "cordonedByRun": true, "cordonedBefore": true, "drainBlocked": true, "drainFailed": true,
	"bootIDUnread": true, "rebootNotSeen": true, "machineNotBack": true, "rolledBackByTalos": true, "versionUnexpected": true,
	"gatesFailed": true, "uncordonFailed": true, "canceled": true, "halted": true, "unexpected": true, "endedBefore": true, "notDrainedOnlyNode": true, "rightsMissing": true,
	"nodeReplaced": true, "cordonKept": true, "drainHeld": true,
	"controlPlanesFirst": true, "configUnread": true, "imageNotSet": true, "imagePinned": true, "imageNotBuilt": true,
	"tryPending": true, "configChanged": true, "configLocked": true, "applyRefused": true, "tryRolledBack": true,
	"rollbackNotSeen": true, "apiServerBehind": true, "rolledBackEarly": true, "rollbackUnconfirmed": true,
	"removedFlagsInUse": true, "removedKubeletFlagsInUse": true, "removedApisInUse": true, "preCheckUnread": true,
	"manifestsOutsideSync": true, "manifestsUnread": true, "manifestsDiffer": true,
	"imageRepositoryNotChecked": true, "imageNotFound": true, "imageRegistryUnreachable": true, "imageSignatureMissing": true,
	"imageSignatureInvalid": true, "imageSignerOther": true, "imageSignatureOtherImage": true,
}

// ManifestsReasons is the agent's closed list of the manifests sync's
// reasons, as the in-memory server holds a report to it, sorted.
func ManifestsReasons() []string {
	return slices.Sorted(maps.Keys(upgradeManifestsReasons))
}

// upgradeManifestsReasons are the words of the agent's closed list of the
// manifests sync's reasons, as the hub holds them.
var upgradeManifestsReasons = map[string]bool{
	"canceled": true, "halted": true, "unexpected": true, "rightsMissing": true, "requestNotValid": true,
	"noControlPlaneOnTarget": true, "manifestsUnread": true, "manifestsOutsideSync": true, "manifestsDiffer": true, "proxyNotOnTarget": true,
	"manifestsNotApplied": true, "manifestsNotOwned": true, "manifestsNotReady": true, "imageRepositoryNotChecked": true,
	"manifestsLeft": true,
}

// upgradeUntouched are the states of a machine the run has not changed.
var upgradeUntouched = map[server.MachineUpgradeState]bool{
	server.MachineUpgradePending: true, server.MachineUpgradeNotChosen: true, server.MachineUpgradeAlreadyAt: true, server.MachineUpgradeSkipped: true,
}

func (s *Server) endUpgrade(r *server.UpgradeRequest, state server.UpgradeRequestState, reason server.UpgradeRequestReason) {
	now := s.now()
	delete(s.upgradeResumes, r.Id)
	r.State, r.UpdatedAt, r.EndedAt = state, now, &now
	r.Reason, r.NextStep = nil, nil
	if reason != "" {
		r.Reason = ptr(reason)
	}
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
}

func (s *Server) cancelUpgrade(r *server.UpgradeRequest) {
	if upgradeFinal(r.State) || r.CancelRequested {
		return
	}
	r.CancelRequested = true
	r.CanceledBy = &server.Actor{Kind: server.ActorKindAnonymous}
	if r.State == server.UpgradePending {
		s.endUpgrade(r, server.UpgradeCanceled, server.UpgradeReasonCanceled)
		return
	}
	r.UpdatedAt = s.now()
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
}

// SetAgentUpgrades stands in for the Hello of a new session of the
// cluster's agent, in the mode it said last, saying whether it runs upgrade
// requests; it is false until a test sets it. When it
// is false the cluster's open request ends: notTaken when it was not given
// to the agent, agentLost when it was.
func (s *Server) SetAgentUpgrades(clusterID string, upgrades bool) error {
	return s.setAgentUpgrades(clusterID, upgrades, true, false, false)
}

// SetAgentUpgradesSteps is SetAgentUpgrades(clusterID, true) for an agent
// that also says it runs upgrades of Kubernetes and runs upgrade requests in
// steps, as the manage agent of this release does.
func (s *Server) SetAgentUpgradesSteps(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, true, true, true)
}

// SetAgentUpgradesKubernetes is SetAgentUpgrades(clusterID, true) for an
// agent that also says it runs upgrades of Kubernetes, and not in steps.
func (s *Server) SetAgentUpgradesKubernetes(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, true, true, false)
}

// SetAgentUpgradesNoSchematic is SetAgentUpgrades for an agent of an
// earlier release, which runs upgrade requests and does not say that it
// takes a named schematic.
func (s *Server) SetAgentUpgradesNoSchematic(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, false, false, false)
}

func (s *Server) setAgentUpgrades(clusterID string, upgrades, schematic, kubernetes, steps bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	upgrades = upgrades && c.Attachment.Mode == server.Manage
	s.agentUpgrades[clusterID] = upgrades
	s.agentSchematic[clusterID] = upgrades && schematic
	s.agentKubernetes[clusterID] = upgrades && kubernetes
	s.agentSteps[clusterID] = upgrades && steps
	s.agentChecks[clusterID] = false
	s.upgradeSessions[clusterID]++
	if !upgrades {
		for _, r := range s.upgradeRequests {
			switch {
			case r.ClusterId != clusterID || upgradeFinal(r.State):
			case r.State == server.UpgradePending:
				s.endUpgrade(r, server.UpgradeFailed, server.UpgradeReasonNotTaken)
			default:
				s.endUpgrade(r, server.UpgradeFailed, server.UpgradeReasonAgentLost)
			}
		}
	}
	return nil
}

// UpgradePhase is where the run of an upgrade request is, as the agent
// reports it.
type UpgradePhase string

// The phases of a run.
const (
	UpgradePhaseRunning UpgradePhase = "running"
	UpgradePhasePaused  UpgradePhase = "paused"
	UpgradePhaseEnded   UpgradePhase = "ended"
)

// The reasons an agent ends a run with; "" is a run that upgraded every
// machine it was to.
var agentUpgradeEnds = map[server.UpgradeRequestReason]bool{
	"": true, server.UpgradeReasonMachineFailed: true, server.UpgradeReasonRolledBackByTalos: true,
	server.UpgradeReasonDrainBlocked: true, server.UpgradeReasonGateFailed: true, server.UpgradeReasonPathRefused: true,
	server.UpgradeReasonSignatureRefused: true, server.UpgradeReasonRefused: true, server.UpgradeReasonCanceled: true,
	server.UpgradeReasonManifestsSyncFailed: true,
}

// talosRelease is the version a machine reports, in the form Talos
// releases it.
var talosRelease = regexp.MustCompile(`^v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,2}))?$`)

// schematicForm is an image factory schematic's id as a request names it.
var schematicForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// installerDigest is the form of the digest of an installer image.
var installerDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// upgradeOfferable says whether the hub would give the pending request r
// to the cluster's agent now.
func (s *Server) upgradeOfferable(r *server.UpgradeRequest) bool {
	c := s.clusters[r.ClusterId]
	if c == nil || c.Attachment.Mode != server.Manage || !s.agentUpgrades[r.ClusterId] || applySettingOf(c) != server.OnRequest ||
		(r.Schematic != nil && !s.agentSchematic[r.ClusterId]) ||
		(r.Kind == server.UpgradeKindKubernetes && !s.agentKubernetes[r.ClusterId]) ||
		(r.PauseAfterEachStep && !s.agentSteps[r.ClusterId]) {
		return false
	}
	for _, a := range s.applyRequests {
		if a.ClusterId == r.ClusterId && !applyFinal(a.State) {
			return false
		}
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == r.ClusterId && !agentUpdateFinal(u.State) {
			return false
		}
	}
	for _, o := range s.upgradeRequests {
		if o.ClusterId == r.ClusterId && s.upgradeHolds(o) {
			return false
		}
	}
	return true
}

// ReportUpgrade stands in for the agent's report of an upgrade request: a
// pending request is given to the agent first, as the hub's poll would,
// and the report is held to the hub's rules. An error says that the hub
// would not give the request, or would refuse the report.
func (s *Server) ReportUpgrade(id string, phase UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress) error {
	return s.ReportUpgradeStep(id, phase, reason, machines, nil)
}

// ReportUpgradeStep is ReportUpgrade with the step a pause waits before,
// which the agent names only with a pause.
func (s *Server) ReportUpgradeStep(id string, phase UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress, next *server.UpgradeStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[id]
	if !ok {
		return errors.New("no upgrade request " + id)
	}
	now := s.now()
	if r.State == server.UpgradePending {
		if !s.upgradeOfferable(r) {
			return errors.New("the upgrade request was not offered")
		}
		run := &upgradeRun{session: s.upgradeSessions[r.ClusterId]}
		if r.MachineIds != nil {
			run.machines = slices.Clone(*r.MachineIds)
		} else {
			// A request of every machine is frozen to the view's machines,
			// each named by its first address; one the view names by no
			// address, or more than an offer carries, ends it at once.
			named := true
			for id, m := range s.machines {
				if m.ClusterId == r.ClusterId {
					run.machines = append(run.machines, id)
					named = named && len(m.Addresses) > 0 && MachineID(r.ClusterId, m.Addresses[0]) == id
				}
			}
			switch {
			case len(run.machines) == 0:
				return errors.New("the upgrade request was not offered")
			case !named || len(run.machines) > 256:
				s.endUpgrade(r, server.UpgradeFailed, server.UpgradeReasonRefused)
				return errors.New("the upgrade request was not offered")
			}
		}
		run.heard = now.Add(s.upgradeLater)
		s.upgradeRuns[r.Id] = run
		r.State, r.UpdatedAt = server.UpgradeSent, now
		s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	}
	run := s.upgradeRuns[r.Id]
	if upgradeFinal(r.State) {
		if run != nil && phase == UpgradePhaseEnded {
			run.agentEnded = true
		}
		return nil
	}
	if run.session != s.upgradeSessions[r.ClusterId] {
		switch {
		case !s.agentUpgrades[r.ClusterId], r.Schematic != nil && !s.agentSchematic[r.ClusterId],
			r.Kind == server.UpgradeKindKubernetes && !s.agentKubernetes[r.ClusterId],
			r.PauseAfterEachStep && !s.agentSteps[r.ClusterId]:
			// A run is taken over only by a session that runs what it
			// asks for: upgrades, its schematic, Kubernetes, steps.
			return errors.New("the upgrade request is not known")
		case r.State == server.UpgradeSent:
			// Never taken: it ends, and is not given to a second session.
			s.endUpgrade(r, server.UpgradeFailed, server.UpgradeReasonAgentLost)
			return errors.New("the upgrade request is not known")
		case now.Add(s.upgradeLater).Before(run.heard.Add(upgradeTakeoverQuiet)):
			// heard is stamped on the same moved clock.
			// Not quiet long enough: not yet taken over.
			return errors.New("the upgrade request is not known")
		}
		// A later session takes the run over: a resume asked for travels
		// with it; a paused run nobody resumed stays paused.
		run.session = s.upgradeSessions[r.ClusterId]
		if s.upgradeResumes[r.Id] {
			run.resumed = true
			delete(s.upgradeResumes, r.Id)
		}
		run.pauseHeld = r.State == server.UpgradePaused
	}
	seen := map[string]bool{}
	var before = map[string]bool{}
	for _, m := range r.Machines {
		before[m.Machine] = true
	}
	was := map[string]server.MachineUpgradeState{}
	for _, m := range r.Machines {
		was[m.Machine] = m.State
	}
	for _, m := range machines {
		id := MachineID(r.ClusterId, m.Machine)
		notChosen := m.State == server.MachineUpgradeNotChosen
		chosen := slices.Contains(run.machines, id)
		if run.pauseHeld {
			// Taken over paused, not resumed: no machine moves.
			w, ok := was[m.Machine]
			if !ok {
				w = server.MachineUpgradePending
			}
			if m.State != w && (w != server.MachineUpgradePending || !upgradeUntouched[m.State]) {
				return errors.New("a machine that moved while the run is paused and nobody resumed it")
			}
		}
		switch {
		case seen[m.Machine]:
			return errors.New("a machine named twice")
		case !m.State.Valid():
			return errors.New("a state that is not one of the list")
		case m.Reason != nil && !machineUpgradeReasons[*m.Reason]:
			return errors.New("a machine's reason that is not one of the agent's list")
		case s.machines[id] == nil && !before[m.Machine] && !chosen:
			return errors.New("a machine that is not one of the cluster's")
		case m.FromVersion != nil && !talosRelease.MatchString(*m.FromVersion):
			return errors.New("a version that is not one")
		case m.InstalledDigest != nil && !installerDigest.MatchString(*m.InstalledDigest):
			return errors.New("a digest that is not one")
		case chosen == notChosen:
			return errors.New("a machine not chosen, or chosen, reported as the other")
		}
		seen[m.Machine] = true
	}
	if !agentUpgradeEnds[reason] || (reason != "" && phase != UpgradePhaseEnded) {
		return errors.New("a reason that is not one of the list")
	}
	if next != nil && (phase != UpgradePhasePaused || s.upgradeNextStep(r, next, machines) != nil) {
		return errors.New("a step a pause waits before that is not one of the request's")
	}
	state := r.State
	switch phase {
	case UpgradePhaseEnded:
		var err error
		if state, err = s.upgradeEndOf(r, reason, machines); err != nil {
			return err
		}
	case UpgradePhasePaused:
		same := run.next == nil || (next != nil && *run.next == *next)
		// A pause before a machine whose drain disruption budgets hold, as
		// the hub reads it: the agent pauses whatever the request asked.
		held := next != nil && s.agentSteps[r.ClusterId] && slices.ContainsFunc(machines, func(m server.MachineUpgradeProgress) bool {
			return m.Machine == next.Machine && m.Reason != nil && *m.Reason == "drainHeld"
		})
		switch {
		case !held && !r.PauseAfterFirstWorker && !r.PauseAfterEachStep && !r.RunsWithoutPauses:
			return errors.New("a pause of a request that asked for none")
		case r.State == server.UpgradeRunning && s.upgradeResumes[r.Id] && same:
		case !held && r.RunsWithoutPauses && r.State != server.UpgradePaused:
			// Run without pauses after the agent was last told: resumed at
			// once.
			s.upgradeResumes[r.Id] = true
			run.resumed, run.pauseHeld = true, false
		default:
			state = server.UpgradePaused
			delete(s.upgradeResumes, r.Id)
			run.resumed, run.pauseHeld = false, false
		}
		run.next = nil
		if next != nil {
			n := *next
			n.MachineId = nil
			run.next = &n
		}
		r.PausedFor = nil
		if held {
			r.PausedFor = ptr(server.UpgradePausedForDrainHeld)
		}
	case UpgradePhaseRunning:
		switch {
		case r.State == server.UpgradePaused && run.pauseHeld:
			// Taken over paused: it stays paused.
		case r.State == server.UpgradePaused:
			return errors.New("a run that went on from its pause without a resume")
		default:
			state = server.UpgradeRunning
			delete(s.upgradeResumes, r.Id)
			run.next = nil
			r.PausedFor = nil
		}
	default:
		return errors.New("not a phase")
	}
	if phase == UpgradePhaseEnded {
		run.agentEnded = true
	}
	run.heard = now.Add(s.upgradeLater)
	// A report that names no machine leaves them as they were.
	if len(machines) > 0 {
		r.Machines = clone(machines)
	}
	if r.Machines == nil {
		r.Machines = []server.MachineUpgradeProgress{}
	}
	// A machine of the cluster's view is named by its id too, as the hub
	// names it.
	for i := range r.Machines {
		r.Machines[i].MachineId = nil
		if id := MachineID(r.ClusterId, r.Machines[i].Machine); s.machines[id] != nil {
			r.Machines[i].MachineId = &id
		}
	}
	if r.StartedAt == nil {
		r.StartedAt = &now
	}
	r.UpdatedAt = now
	if upgradeFinal(state) {
		s.endUpgrade(r, state, reason)
		return nil
	}
	r.State = state
	s.showNext(r)
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	return nil
}

// upgradeEndOf is the state a run the agent reported ended comes to, by
// the hub's rules.
func (s *Server) upgradeEndOf(r *server.UpgradeRequest, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress) (server.UpgradeRequestState, error) {
	in := func(m server.MachineUpgradeProgress, states ...server.MachineUpgradeState) bool {
		return slices.Contains(states, m.State)
	}
	// The manifests sync ends a Kubernetes request, by the hub's rule: a
	// run that upgraded every machine is done only with the sync done; a
	// run that ended on the sync ended it failed or skipped; a run that
	// stopped on a machine has no sync done or running.
	kube := r.Kind == server.UpgradeKindKubernetes
	var sync server.ManifestsSyncState
	if r.Manifests != nil {
		sync = r.Manifests.State
	}
	switch reason {
	case server.UpgradeReasonManifestsSyncFailed:
		if !kube || (sync != server.ManifestsSyncFailed && sync != server.ManifestsSyncSkipped) {
			return "", errors.New("a run that ended with the manifests sync failed, whose sync did not fail")
		}
	case "":
		left := r.BootstrapManifests == server.BootstrapManifestsLeave && r.Manifests != nil && r.Manifests.Reason != nil && *r.Manifests.Reason == "manifestsLeft"
		if kube && sync != server.ManifestsSyncDone && !left {
			return "", errors.New("the end of a run that upgraded every machine, with a manifests sync that is not done")
		}
	default:
		if sync == server.ManifestsSyncDone || sync == server.ManifestsSyncSyncing {
			return "", errors.New("an end of a run that stopped on a machine, with a manifests sync done or running")
		}
	}
	switch reason {
	case "":
		if len(machines) == 0 {
			return "", errors.New("the end of a run that names no machine")
		}
		for _, m := range machines {
			if !in(m, server.MachineUpgradeDone, server.MachineUpgradeAlreadyAt, server.MachineUpgradeNotChosen) {
				return "", errors.New("a machine that is not done")
			}
		}
		// Every machine of the request is named: the chosen ones, or every
		// machine of the cluster.
		for _, id := range s.upgradeRuns[r.Id].machines {
			if !slices.ContainsFunc(machines, func(m server.MachineUpgradeProgress) bool { return MachineID(r.ClusterId, m.Machine) == id }) {
				return "", errors.New("the end of a run that does not name every machine of the request")
			}
		}
		return server.UpgradeDone, nil
	case server.UpgradeReasonCanceled:
		if !r.CancelRequested {
			return "", errors.New("a run that ended canceled, which nobody canceled")
		}
		return server.UpgradeCanceled, nil
	case server.UpgradeReasonPathRefused, server.UpgradeReasonSignatureRefused, server.UpgradeReasonRefused:
		// Over what the agent reported before too.
		for _, m := range append(slices.Clone(machines), r.Machines...) {
			if !in(m, server.MachineUpgradePending, server.MachineUpgradeSkipped, server.MachineUpgradeNotChosen, server.MachineUpgradeAlreadyAt) {
				return "", errors.New("a run refused before any machine, with a machine that was changed")
			}
		}
	}
	return server.UpgradeFailed, nil
}

// ReportUpgradeManifests stands in for the agent's report of the
// manifests sync that ends a Kubernetes upgrade request, as the hub takes
// it: only of a request of kind kubernetes that is running, in a state of
// the list and with a reason of the agent's list.
func (s *Server) ReportUpgradeManifests(id string, step server.UpgradeManifestsStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[id]
	switch {
	case !ok:
		return errors.New("no upgrade request " + id)
	case r.Kind != server.UpgradeKindKubernetes:
		return errors.New("a manifests sync of a request that is not of Kubernetes")
	case upgradeFinal(r.State) || r.State == server.UpgradePending:
		return errors.New("a manifests sync of a request that is not running")
	case !step.State.Valid():
		return errors.New("a manifests state that is not one of the list")
	case step.Reason != nil && !upgradeManifestsReasons[*step.Reason]:
		return errors.New("a manifests reason that is not one of the agent's list")
	}
	r.Manifests = &step
	r.UpdatedAt = s.now()
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	return nil
}

// upgradeVersionProblem is what a request's version and kind break, "" for
// nothing: the rules a check of the upgrade shares.
func upgradeVersionProblem(kind server.UpgradeKind, toVersion string, pre bool) (detail string, rule server.UpgradeCreateRule) {
	switch m := talosVersion.FindStringSubmatch(toVersion); {
	case len(toVersion) > 64 || m == nil:
		return "toVersion is not a version", server.UpgradeRuleNotAVersion
	case m[4] != "" && !pre:
		return "toVersion is a pre-release: set allowPreRelease to upgrade to it", server.UpgradeRulePreRelease
	}
	if kind != server.UpgradeKindTalos && kind != server.UpgradeKindKubernetes {
		return "kind is not one this server knows: talos or kubernetes", ""
	}
	return "", ""
}

// upgradeMachinesChosen is the machines ids names, or what the list breaks.
func (s *Server) upgradeMachinesChosen(clusterID string, ids *[]string) (chosen []string, detail string, rule server.UpgradeCreateRule) {
	if ids == nil {
		return nil, "", ""
	}
	if len(*ids) == 0 {
		return nil, "the list of machines is empty", server.UpgradeRuleNoMachine
	}
	seen := map[string]bool{}
	for _, id := range *ids {
		switch m := s.machines[id]; {
		case seen[id]:
			return nil, "a machine is named twice", server.UpgradeRuleMachineTwice
		case m == nil || m.ClusterId != clusterID:
			return nil, "a machine id is not one of the cluster's machines now", server.UpgradeRuleUnknownMachine
		}
		seen[id] = true
		chosen = append(chosen, id)
	}
	return chosen, "", ""
}

// upgradeAgentProblem is why the cluster's agent takes no upgrade request
// of the kind now, "" for nothing.
func (s *Server) upgradeAgentProblem(c *server.Cluster, kube bool) (detail string, why server.UpgradeConflict) {
	switch {
	case applySettingOf(c) != server.OnRequest:
		return "applying is paused; resume it first", server.UpgradeConflictApplyOff
	case c.Attachment.Mode != server.Manage:
		return "management is off; turn it on in the cluster with minosctl manage on", server.UpgradeConflictAgentObserves
	case !s.agentUpgrades[c.Id]:
		return "the agent can't run upgrades: it is too old, or its rights are from an older minosctl. Run minosctl manage on again, or upgrade Talos with talosctl", server.UpgradeConflictAgentCannotUpgrade
	case kube && !s.agentKubernetes[c.Id]:
		return "the cluster's agent has not said that it runs upgrades of Kubernetes: update the agent, or upgrade Kubernetes with talosctl upgrade-k8s", server.UpgradeConflictAgentCannotUpgradeKubernetes
	}
	return "", ""
}

// upgradeOpenProblem is what of the cluster is still open, "" for nothing.
func (s *Server) upgradeOpenProblem(clusterID string) (detail string, why server.UpgradeConflict) {
	if s.openUpgradeOf(clusterID) {
		return "another upgrade request of the cluster is not finished", server.UpgradeConflictRequestOpen
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == clusterID && !applyFinal(r.State) {
			return "an apply request of the cluster is not finished", server.UpgradeConflictApplyOpen
		}
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == clusterID && !agentUpdateFinal(u.State) {
			return "an agent update is in progress; wait for it to finish", server.UpgradeConflictAgentUpdateOpen
		}
	}
	return "", ""
}

// CreateUpgradeRequest records an upgrade request, pending.
func (s *Server) CreateUpgradeRequest(_ context.Context, req server.CreateUpgradeRequestRequestObject) (server.CreateUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createUpgradeRequest/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return upgradeRefused(idempotencyMismatch, ""), nil
	}
	if prev != nil {
		return prev.response.(server.CreateUpgradeRequest201JSONResponse), nil
	}
	b := req.Body
	pre := b.AllowPreRelease != nil && *b.AllowPreRelease
	if detail, rule := upgradeVersionProblem(b.Kind, b.ToVersion, pre); detail != "" {
		return upgradeRefused(detail, rule), nil
	}
	// This server's agents run in a Kubernetes Deployment, as an attach
	// makes them: none is taken to the line of the agent Talos runs.
	if rule := upgradetargets.FormMoveRule(b.Kind, b.ToVersion, false); rule != "" {
		return upgradeRefused(upgradetargets.FormMoveDetail, rule), nil
	}
	kube := b.Kind == server.UpgradeKindKubernetes
	chosen, detail, rule := s.upgradeMachinesChosen(req.ClusterId, b.MachineIds)
	if detail != "" {
		return upgradeRefused(detail, rule), nil
	}
	if w := b.WorkersAtOnce; w != nil && !workersForm.MatchString(*w) {
		return upgradeRefused("workersAtOnce is a number of machines from 1 to 50 or a percentage of the chosen workers from 1 to 50", ""), nil
	}
	override := b.SchematicOverride != nil && *b.SchematicOverride
	if kube && (b.Schematic != nil || override || (b.AllowTwoControlPlanes != nil && *b.AllowTwoControlPlanes)) {
		return upgradeRefused("schematic, schematicOverride and allowTwoControlPlanes are options of kind talos", server.UpgradeRuleTalosOnly), nil
	}
	switch {
	case b.Schematic != nil && !schematicForm.MatchString(*b.Schematic):
		return upgradeRefused("schematic is the image factory's id of a schematic: 64 lowercase hex digits", server.UpgradeRuleNotASchematic), nil
	case b.Schematic == nil && override:
		return upgradeRefused("schematicOverride acknowledges a named schematic: name one in schematic, or leave schematicOverride out", server.UpgradeRuleOverrideWithoutSchematic), nil
	}
	accepted, leave := []string{}, b.BootstrapManifests != nil && *b.BootstrapManifests == server.BootstrapManifestsLeave
	if b.AcceptedFindings != nil {
		accepted = nonNil(slices.Clone(*b.AcceptedFindings))
	}
	if rule, detail := upgradetargets.AcceptedRule(b.Kind, accepted, leave); rule != "" {
		return upgradeRefused(detail, rule), nil
	}
	detail, why := s.upgradeAgentProblem(c, kube)
	switch {
	case detail != "":
	case b.Schematic != nil && !s.agentSchematic[req.ClusterId]:
		detail, why = "the cluster's agent doesn't support a schematic in an upgrade; update the agent, or leave schematic out", server.UpgradeConflictAgentCannotNameSchematic
	case b.PauseAfterEachStep != nil && *b.PauseAfterEachStep && !s.agentSteps[req.ClusterId]:
		detail, why = agentCannotStepDetail, server.UpgradeConflictAgentCannotStep
	case (len(accepted) > 0 || leave) && !s.agentChecks[req.ClusterId]:
		detail, why = agentCannotAcceptDetail, server.UpgradeConflictAgentCannotCheck
	default:
		detail, why = s.upgradeOpenProblem(req.ClusterId)
	}
	if detail != "" {
		return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why)), nil
	}
	if !kube && (b.AllowTwoControlPlanes == nil || !*b.AllowTwoControlPlanes) {
		if rule := upgradetargets.TwoControlPlanesRule(s.targetsClusterOf(req.ClusterId, c)); rule != "" {
			return upgradeRefused(upgradetargets.TwoControlPlanesDetail, rule), nil
		}
	}
	if kube {
		if rule := upgradetargets.KubernetesRule(b.ToVersion, s.targetsClusterOf(req.ClusterId, c), chosen); rule != "" {
			return upgradeRefused(upgradetargets.KubernetesRuleDetail[rule], rule), nil
		}
	}
	or := func(p *bool, d bool) bool {
		if p == nil {
			return d
		}
		return *p
	}
	timeout := int32(600)
	if b.DrainTimeoutSeconds != nil {
		timeout = *b.DrainTimeoutSeconds
	}
	now := s.now()
	r := &server.UpgradeRequest{
		Id: s.nextID("up"), ClusterId: req.ClusterId, Kind: b.Kind, ToVersion: b.ToVersion, AllowPreRelease: pre,
		Drain: or(b.Drain, true), DrainTimeoutSeconds: timeout, PauseAfterFirstWorker: or(b.PauseAfterFirstWorker, false),
		AllowTwoControlPlanes: or(b.AllowTwoControlPlanes, false), PauseAfterEachStep: or(b.PauseAfterEachStep, false), State: server.UpgradePending,
		RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: now, UpdatedAt: now,
		Machines: []server.MachineUpgradeProgress{}, AcceptedFindings: accepted, BootstrapManifests: server.BootstrapManifestsSync,
	}
	if leave {
		r.BootstrapManifests = server.BootstrapManifestsLeave
	}
	if chosen != nil {
		r.MachineIds = &chosen
	}
	if w := b.WorkersAtOnce; w != nil {
		v := *w
		r.WorkersAtOnce = &v
	}
	if b.Schematic != nil {
		v := *b.Schematic
		r.Schematic, r.SchematicOverride = &v, override
	}
	s.upgradeRequests[r.Id] = r
	s.keepNewestUpgrades(r.ClusterId)
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Created, r.ClusterId)
	resp := server.CreateUpgradeRequest201JSONResponse{Body: clone(*r), Headers: server.CreateUpgradeRequest201ResponseHeaders{Location: upgradeLocation(r.ClusterId, r.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, r.Id)
	return resp, nil
}

// keepNewestUpgrades deletes the cluster's ended upgrade requests beyond
// the newest kept, as the hub's store keeps them.
func (s *Server) keepNewestUpgrades(clusterID string) {
	var of []*server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID {
			of = append(of, r)
		}
	}
	slices.SortFunc(of, func(a, b *server.UpgradeRequest) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.Id, a.Id)
	})
	for i, r := range of {
		if i >= applyRequestsKept && upgradeFinal(r.State) {
			delete(s.upgradeRequests, r.Id)
			s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Deleted, clusterID)
		}
	}
}

var upgradeSorts = map[server.UpgradeRequestSort]sortSpec[server.UpgradeRequest]{
	server.UpgradeRequestSortCreatedAt:      {key: func(r server.UpgradeRequest) string { return timeKey(r.CreatedAt) }},
	server.UpgradeRequestSortMinusCreatedAt: {key: func(r server.UpgradeRequest) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListUpgradeRequests lists a cluster's upgrade requests.
func (s *Server) ListUpgradeRequests(_ context.Context, req server.ListUpgradeRequestsRequestObject) (server.ListUpgradeRequestsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListUpgradeRequests404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeRequestSortMinusCreatedAt)
	}
	spec, ok := upgradeSorts[*p.Sort]
	if !ok {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if r.ClusterId != req.ClusterId || (p.State != nil && !slices.Contains(*p.State, r.State)) {
			continue
		}
		items = append(items, clone(*r))
	}
	page, next, err := paginate(items, func(r server.UpgradeRequest) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUpgradeRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// ListFleetUpgradeRequests lists the upgrade requests of every cluster: this
// implementation checks no credential, so every cluster is the caller's.
func (s *Server) ListFleetUpgradeRequests(_ context.Context, req server.ListFleetUpgradeRequestsRequestObject) (server.ListFleetUpgradeRequestsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeRequestSortMinusCreatedAt)
	}
	spec, ok := upgradeSorts[*p.Sort]
	if !ok {
		return server.ListFleetUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if p.State != nil && !slices.Contains(*p.State, r.State) {
			continue
		}
		items = append(items, clone(*r))
	}
	page, next, err := paginate(items, func(r server.UpgradeRequest) string { return r.Id }, spec, signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListFleetUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListFleetUpgradeRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUpgradeRequest reads one upgrade request of a cluster.
func (s *Server) GetUpgradeRequest(_ context.Context, req server.GetUpgradeRequestRequestObject) (server.GetUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.GetUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	return server.GetUpgradeRequest200JSONResponse(clone(*r)), nil
}

// CancelUpgradeRequest cancels an upgrade request.
func (s *Server) CancelUpgradeRequest(_ context.Context, req server.CancelUpgradeRequestRequestObject) (server.CancelUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.CancelUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	s.cancelUpgrade(r)
	if upgradeFinal(r.State) && r.State != server.UpgradeCanceled {
		return server.CancelUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("it has ended and can't be canceled", server.UpgradeConflictEnded)), nil
	}
	return server.CancelUpgradeRequest200JSONResponse(clone(*r)), nil
}

// ResumeUpgradeRequest takes a paused request back to running.
func (s *Server) ResumeUpgradeRequest(_ context.Context, req server.ResumeUpgradeRequestRequestObject) (server.ResumeUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.ResumeUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	if r.State != server.UpgradePaused || r.CancelRequested {
		return server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the request is not paused: only a paused request is resumed", server.UpgradeConflictNotPaused)), nil
	}
	if req.Body != nil && req.Body.DeletePods != nil && len(*req.Body.DeletePods) > 0 {
		picks := *req.Body.DeletePods
		if p := s.picksRefused(r, picks); p != nil {
			return server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse(*p), nil
		}
		now := s.now()
		var dels []server.UpgradePodDeletion
		if r.PodDeletions != nil {
			dels = *r.PodDeletions
		}
		for _, p := range picks {
			dels = append(dels, server.UpgradePodDeletion{At: now, By: server.Actor{Kind: server.ActorKindAnonymous},
				Machine: r.NextStep.Machine, Namespace: p.Namespace, Pod: p.Pod, PodUid: p.PodUid})
		}
		if len(dels) > 256 {
			dels = dels[len(dels)-256:]
		}
		r.PodDeletions = &dels
	}
	s.resumeUpgrade(r)
	return server.ResumeUpgradeRequest200JSONResponse(clone(*r)), nil
}

// DeleteHeldPods picks pods a running request waits for.
func (s *Server) DeleteHeldPods(_ context.Context, req server.DeleteHeldPodsRequestObject) (server.DeleteHeldPodsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.DeleteHeldPods404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	refuse := func(detail string, why server.UpgradeConflict) (server.DeleteHeldPodsResponseObject, error) {
		return server.DeleteHeldPods409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why)), nil
	}
	switch {
	case upgradeFinal(r.State):
		return refuse("the request has ended: no pod is deleted for it", server.UpgradeConflictEnded)
	case r.CancelRequested:
		return refuse("a caller asked to cancel the request: no pod is deleted for it", server.UpgradeConflictCancelRequested)
	}
	var dels []server.UpgradePodDeletion
	if r.PodDeletions != nil {
		dels = slices.Clone(*r.PodDeletions)
	}
	now, seen := s.now(), map[string]bool{}
	for _, p := range req.Body.Pods {
		if seen[p.PodUid] {
			return refuse("a pod is picked twice", server.UpgradeConflictPodNotHeld)
		}
		seen[p.PodUid] = true
		i := slices.IndexFunc(r.Machines, func(m server.MachineUpgradeProgress) bool {
			return r.State == server.UpgradeRunning && m.HeldUntil != nil && m.Holds != nil && slices.ContainsFunc(*m.Holds, func(h server.DrainHold) bool {
				return h.Namespace == p.Namespace && h.Pod == p.Pod && h.PodUid == p.PodUid
			})
		})
		switch {
		case i < 0:
			return refuse("a pod the request does not wait for now", server.UpgradeConflictPodNotHeld)
		case r.Machines[i].TakesPicks == nil || !*r.Machines[i].TakesPicks:
			return refuse("the cluster's agent does not take picks while it waits", server.UpgradeConflictAgentCannotDeletePods)
		case slices.ContainsFunc(dels, func(d server.UpgradePodDeletion) bool { return d.Waits != nil && *d.Waits && d.PodUid == p.PodUid }):
			continue
		}
		dels = append(dels, server.UpgradePodDeletion{At: now, By: server.Actor{Kind: server.ActorKindAnonymous}, Machine: r.Machines[i].Machine,
			Namespace: p.Namespace, Pod: p.Pod, PodUid: p.PodUid, Waits: ptr(true)})
	}
	if len(dels) > 256 {
		dels = dels[len(dels)-256:]
	}
	r.PodDeletions = &dels
	return server.DeleteHeldPods200JSONResponse(clone(*r)), nil
}

func (s *Server) resumeUpgrade(r *server.UpgradeRequest) {
	r.State, r.UpdatedAt = server.UpgradeRunning, s.now()
	s.upgradeResumes[r.Id] = true
	if run := s.upgradeRuns[r.Id]; run != nil {
		run.resumed, run.pauseHeld = true, false
	}
	s.showNext(r)
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
}

// picksRefused is why a resume's picks are refused, as the hub refuses
// them: only at a pause for a held drain, by an agent that pauses on one,
// and each a held pod of the machine the pause waits before, once.
func (s *Server) picksRefused(r *server.UpgradeRequest, picks []server.PodPick) *server.UpgradeProblem {
	refuse := func(detail string, why server.UpgradeConflict) *server.UpgradeProblem {
		p := upgradeProblem(detail, why)
		return &p
	}
	if r.PausedFor == nil || *r.PausedFor != server.UpgradePausedForDrainHeld || r.NextStep == nil {
		return refuse("pods are picked only at a pause for a held drain", server.UpgradeConflictPodNotHeld)
	}
	if !s.agentSteps[r.ClusterId] {
		return refuse("the cluster's agent has not said that it deletes picked pods", server.UpgradeConflictAgentCannotDeletePods)
	}
	if len(picks) > 32 {
		return refuse("more than 32 pods picked", server.UpgradeConflictPodNotHeld)
	}
	i := slices.IndexFunc(r.Machines, func(m server.MachineUpgradeProgress) bool { return m.Machine == r.NextStep.Machine })
	var holds []server.DrainHold
	if i >= 0 && r.Machines[i].Holds != nil {
		holds = *r.Machines[i].Holds
	}
	seen := map[string]bool{}
	for _, p := range picks {
		ok := slices.ContainsFunc(holds, func(h server.DrainHold) bool {
			return h.PodUid == p.PodUid && h.Namespace == p.Namespace && h.Pod == p.Pod
		})
		if !ok || seen[p.PodUid] {
			return refuse("pod "+p.Namespace+"/"+p.Pod+" is not a held pod of "+r.NextStep.Machine+", or is picked twice", server.UpgradeConflictPodNotHeld)
		}
		seen[p.PodUid] = true
	}
	return nil
}

const agentCannotStepDetail = "the cluster's agent doesn't support pauses in an upgrade; update the agent, or leave the pauses as they are"

// upgradeStepConflict is why a request cannot change its pauses.
func upgradeStepConflict(r *server.UpgradeRequest) *server.UpgradeProblem {
	switch {
	case upgradeFinal(r.State):
		p := upgradeProblem("the request has ended: its pauses no longer change", server.UpgradeConflictEnded)
		return &p
	case r.CancelRequested:
		p := upgradeProblem("a caller asked to cancel the request: its pauses no longer change", server.UpgradeConflictCancelRequested)
		return &p
	}
	return nil
}

// PauseUpgradeRequest has a request pause after the step in flight and run
// in steps from then on.
func (s *Server) PauseUpgradeRequest(_ context.Context, req server.PauseUpgradeRequestRequestObject) (server.PauseUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.PauseUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	if p := upgradeStepConflict(r); p != nil {
		return server.PauseUpgradeRequest409ApplicationProblemPlusJSONResponse(*p), nil
	}
	if !r.PauseAfterEachStep || r.RunsWithoutPauses {
		if !s.agentSteps[r.ClusterId] {
			return server.PauseUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem(agentCannotStepDetail, server.UpgradeConflictAgentCannotStep)), nil
		}
		r.PauseAfterEachStep, r.RunsWithoutPauses, r.UpdatedAt = true, false, s.now()
		s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	}
	return server.PauseUpgradeRequest200JSONResponse(clone(*r)), nil
}

// RunUpgradeRequestWithoutPauses has a request run the rest without
// pauses: a paused one goes on as by a resume.
func (s *Server) RunUpgradeRequestWithoutPauses(_ context.Context, req server.RunUpgradeRequestWithoutPausesRequestObject) (server.RunUpgradeRequestWithoutPausesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.RunUpgradeRequestWithoutPauses404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	if p := upgradeStepConflict(r); p != nil {
		return server.RunUpgradeRequestWithoutPauses409ApplicationProblemPlusJSONResponse(*p), nil
	}
	paused := r.State == server.UpgradePaused
	if paused || !r.RunsWithoutPauses || r.PauseAfterEachStep {
		if !paused && !s.agentSteps[r.ClusterId] {
			return server.RunUpgradeRequestWithoutPauses409ApplicationProblemPlusJSONResponse(upgradeProblem(agentCannotStepDetail, server.UpgradeConflictAgentCannotStep)), nil
		}
		r.RunsWithoutPauses, r.PauseAfterEachStep, r.UpdatedAt = true, false, s.now()
		if paused {
			s.resumeUpgrade(r)
		} else {
			s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
		}
	}
	return server.RunUpgradeRequestWithoutPauses200JSONResponse(clone(*r)), nil
}
