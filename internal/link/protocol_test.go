package link

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// fieldsOf lists every field of a message, with the fields of the messages
// in it, by name.
func fieldsOf(prefix string, m protoreflect.MessageDescriptor, out *[]string) {
	for i := range m.Fields().Len() {
		f := m.Fields().Get(i)
		if f.Message() != nil && f.Message().Fields().Len() > 0 {
			fieldsOf(prefix+string(f.Name())+".", f.Message(), out)
			continue
		}
		*out = append(*out, prefix+string(f.Name()))
	}
}

// Every call is made by the agent and is unary, and an answer holds a
// certificate, the number of a session and how to go on in it, "busy", the
// receipt of a chunk, "send a snapshot" with the reason and the hub's mark
// of the stream the agent named, the receipt of a goodbye or of a
// hand-over, the owner's intent (data the comparison reads), the receipt
// of a comparison, or
// "fenced"; and answers that ask the agent to do something: an apply
// request, an agent update, an upgrade request and the resume of one it
// paused, and "stop" for the one it runs. Only an agent in the manage mode
// asks for those, the observe build has no code that runs one
// (TestAnAgentThatObservesNeverAsksForARequest in internal/agent/run, the
// command's TestTheEngineIsOnlyInTheManageBuild), and the hub offers one
// only to a session whose Hello said the manage mode
// (TestAnOfferGoesOnlyToAnAgentThatManages). A method, a stream or a field
// of an answer that is added fails here until it is written down below,
// which is where it is asked whether the hub could now make an agent do
// something.
func TestWhatTheHubCanAskOfTheAgent(t *testing.T) {
	want := map[string]string{
		"AgentEnrolment.Enrol": "certificate",
		// The owner's call (minosctl), not the agent's: what it bound, all
		// public, and nothing asked of any agent.
		"AgentEnrolment.EnrolMachines": "agents.binding agents.bound_before agents.key_fingerprint",
		// The agent's first certificate, collected: as Enrol's.
		"AgentEnrolment.Pickup": "certificate",
		"AgentLink.Renew":       "certificate",
		// That the hub takes numbered snapshots is what the agent may send,
		// not something it must do: an agent that numbers nothing is
		// served as before.
		// That it takes the system components is likewise what the agent may
		// send, never a command.
		// That it takes apply requests is likewise what a manage agent may
		// ask, never a command, and so is that it takes waits for their
		// words, and that it takes the report of an agent update, and the
		// reports of upgrade requests, and that it takes the pods a drain
		// cannot move, and that it hands a running apply request to the
		// next session (asked for only by an agent that takes one), and that
		// it takes kernel parameter names and registry hosts in clear.
		"AgentLink.Hello": "busy session.agent_updates session.api_server_addresses_problem session.apply_requests session.apply_takeover session.apply_wait session.components session.config_imports session.config_names session.drain_holds session.epoch session.etcd_member_status session.host_names session.intent_match session.kernel_and_boot session.members_partial_problem session.numbered_snapshots session.pinned_pods session.position session.read_failures session.resume session.settings session.upgrade_requests",
		// "Send a snapshot" is the one thing an answer asks for, and it is
		// what the protocol has the agent do by itself after any break.
		"AgentLink.SnapshotChunk": "chunk_ack.index fenced need_snapshot.position need_snapshot.why",
		// The receipt of a goodbye, or "fenced": neither asks anything of
		// the agent, which is going anyway.
		"AgentLink.Leave": "fenced left",
		// The receipt of a hand-over, or "fenced": neither asks anything of
		// the agent, which has given up the Lease and stops reporting.
		"AgentLink.HandOver": "fenced handed_over",
		// The receipt of a word that the cluster cannot be read, or
		// "fenced": neither asks anything of the agent, which reads again
		// in its own time.
		"AgentLink.ReadFailed": "fenced noted",
		// The owner's intent for the agent's own cluster, "none", or
		// "fenced". The intent is data the agent compares the machines
		// with; nothing in the agent applies it, and the observe mode has
		// no write call (the no-write tests of observe and compare).
		// The layers are data to compare and to apply on the owner's
		// request, as the text is: each with its target, which machines it
		// reaches (a match's role only narrows them), and nothing the
		// agent is asked to do. The contract of an intent of the settings
		// form is data of the same kind: which of Talos's generated bases
		// the settings are a difference from; the agent takes only one it
		// makes bases for.
		// The members of an intent saved from a description are data too:
		// which machines, by keys and role, the intent is of. They narrow
		// what an apply may reach; they ask nothing of the agent.
		"AgentLink.Intent": "fenced intent.contract intent.digest intent.form intent.layers.digest intent.layers.id intent.layers.labels.labels.key intent.layers.labels.labels.value intent.layers.machine.address intent.layers.match.address intent.layers.match.hostname intent.layers.match.mac intent.layers.match.resolved intent.layers.match.role intent.layers.match.serial intent.layers.patches intent.layers.position intent.layers.rank intent.layers.removals.api_version intent.layers.removals.kind intent.layers.removals.name intent.layers.removals.names intent.layers.role.role intent.members.id intent.members.match.address intent.members.match.hostname intent.members.match.mac intent.members.match.resolved intent.members.match.role intent.members.match.serial intent.patches intent.removals.api_version intent.removals.kind intent.removals.name intent.removals.names intent.version none",
		// The receipt of a comparison, "the intent changed" (read it again
		// in the next period, which the agent does anyway), or "fenced".
		"AgentLink.IntentReport": "changed fenced taken",
		// The same receipt for what the keys of the layers match.
		"AgentLink.IntentMatch": "changed fenced taken",
		// An apply request the owner made through the API, "none", or
		// "fenced": asked only by an agent in the manage mode, which runs
		// it only when the intent it reads is the version named. A request
		// limited to chosen machines ("chosen", with its machines) narrows
		// what the agent may change, never widens it: it is a reply of its
		// own, which an agent that does not know it runs nothing on, and
		// "offer" with machines is refused by the agent.
		// An agent update ("update") asks the agent to change the image of
		// its own container to the one named, and nothing else: only to an
		// agent in the manage mode that said it takes one, a reply of its
		// own; the agent refuses an image not pinned by digest, of another
		// repository than the one it runs, or the same one, and one whose
		// signature (update.bundle, which the hub relays and cannot make)
		// it does not verify as a newer release of the manage agent.
		// An upgrade request ("upgrade") asks the agent to upgrade Talos,
		// or Kubernetes ("upgrade.kind"), on the cluster's machines (the chosen ones when it names some)
		// to the version named, in the order and with the options the
		// owner gave through the API: only to an agent in the manage mode
		// that said it runs them, a reply of its own, and only while no
		// apply request or agent update of the cluster is open; the agent
		// checks the step from each machine's version and the signature
		// of the installer before it changes any machine. Its resume
		// ("upgrade_resume") lets a run the agent paused go on, only after
		// a caller resumed it, and only to the session the request was
		// given to; at a pause on a held drain it names the pods a caller
		// picked to delete past their budgets. While the run waits for
		// held pods ("upgrade_held_picks") the hub gives those a caller
		// picked: the agent takes one only when its own last report says
		// that this machine waits and holds that pod, by namespace, name
		// and UID, and deletes it by its UID on the node it drains; no
		// other pod can be named to it. A takeover adds what the hub
		// took of the run from an earlier session ("upgrade.last", states
		// and reasons of closed lists, versions, times and digests the
		// agent reported itself) and whether the pause was resumed
		// ("upgrade.resumed"), marked "upgrade.takeover": the agent goes on from there, it is asked
		// nothing new. The UID of the Node the run said it cordoned
		// ("upgrade.last.node_uid", which the agent reported itself)
		// only narrows what the agent uncordons: a Node of that UID or
		// none; a step without it leaves the cordon in place. A schematic the owner named ("upgrade.schematic")
		// changes which factory installer every chosen machine gets: the
		// agent reads its content from the factory, checks it is what the
		// id names and takes it only when it holds official system
		// extensions alone, checks the factory's signature for it as for
		// the machine's own, and refuses a machine whose own schematic
		// differs unless the owner acknowledged it
		// ("upgrade.schematic_override"). The hub can add official
		// extensions and nothing else (no kernel argument, configuration,
		// overlay, image or factory); it cannot remove more than official
		// extensions from a machine whose own schematic the agent reads
		// (refused); on a machine without a readable schematic an
		// acknowledged override installs official extensions only.
		// A takeover's last steps give back the pods a held drain left
		// waiting ("upgrade.last.waiting"): names the next session says
		// again at its own pause; it evicts or deletes none of them.
		// upgrade.last.held_until_micros is in the step the takeover shares
		// with the report; the hub gives it as 0 (the takeover's test in
		// internal/hub/apiserver holds that), and the agent never reads it.
		// So are upgrade.last.takes_picks and upgrade.last.deleted_pods.
		// And upgrade.last.put_off: no offer gives it back.
		// The gate that stopped a machine ("upgrade.last.gate", a word of a
		// closed list, and "upgrade.last.gate_machine", an address) is what
		// the agent reported: the next session says it again beside the
		// reason, and decides nothing by it. So is what the run does with a
		// kube-proxy that is off ("upgrade.last.kube_proxy_off"): the agent
		// says it again, and what it moves is read from the machine.
		// An apply request taken over ("offer.takeover", "chosen.takeover")
		// is the request the earlier session ran, of the same intent and
		// machines; nothing more is asked than a fresh offer asks. Its
		// last steps ("offer.last", "chosen.last") are the hub's record of
		// the agent's own reports, words of closed lists and times: they
		// bound what the next session does (an ended machine is not run
		// again), and what a machine holds decides the rest; a machine
		// they show applying is judged from its own configuration, and a
		// pending try that is not the request's is left untouched. Taken
		// only by an agent that asked for a takeover.
		// The digests of the values each machine was compared with
		// ("offer.values", "chosen.values") are the agent's own, made with
		// a key that never leaves the cluster and given back as they were
		// reported. They only narrow: a machine whose values make another
		// digest is refused, and one without an entry is held to what the
		// agent itself read when it planned.
		// A check of an upgrade ("upgrade_check") asks the agent to look and
		// to change nothing. The findings an upgrade accepts
		// ("upgrade.accepted_findings") are names of closed lists: they move
		// a request past what a person read in a check, never past a
		// signature, the version path or etcd; "upgrade.leave_manifests"
		// asks for less, no sync.
		"AgentLink.ApplyPoll": "chosen.acknowledged_warnings chosen.batch_count chosen.batch_percent chosen.intent_digest chosen.intent_version chosen.last.control_plane chosen.last.ended_micros chosen.last.machine chosen.last.reason chosen.last.started_micros chosen.last.state chosen.last.steps.at_micros chosen.last.steps.gate chosen.last.steps.gate_machine chosen.last.steps.outcome chosen.last.steps.paths.document chosen.last.steps.paths.path chosen.last.steps.paths_left_out chosen.last.steps.reason chosen.last.steps.seconds chosen.last.steps.step chosen.last.steps_left_out chosen.machines chosen.request chosen.shown.digest chosen.shown.machine chosen.shown.read chosen.takeover chosen.values.digest chosen.values.machine fenced none offer.acknowledged_warnings offer.batch_count offer.batch_percent offer.intent_digest offer.intent_version offer.last.control_plane offer.last.ended_micros offer.last.machine offer.last.reason offer.last.started_micros offer.last.state offer.last.steps.at_micros offer.last.steps.gate offer.last.steps.gate_machine offer.last.steps.outcome offer.last.steps.paths.document offer.last.steps.paths.path offer.last.steps.paths_left_out offer.last.steps.reason offer.last.steps.seconds offer.last.steps.step offer.last.steps_left_out offer.machines offer.request offer.shown.digest offer.shown.machine offer.shown.read offer.takeover offer.values.digest offer.values.machine update.bundle update.image update.request upgrade.accepted_findings upgrade.allow_two_control_planes upgrade.batch_count upgrade.batch_percent upgrade.drain upgrade.drain_timeout_seconds upgrade.kind upgrade.last.control_plane upgrade.last.deleted_pods upgrade.last.ended_micros upgrade.last.from_version upgrade.last.gate upgrade.last.gate_machine upgrade.last.held_until_micros upgrade.last.holds.always upgrade.last.holds.budgets upgrade.last.holds.controller_kind upgrade.last.holds.controller_name upgrade.last.holds.current_healthy upgrade.last.holds.desired_healthy upgrade.last.holds.disruptions_allowed upgrade.last.holds.expected_pods upgrade.last.holds.name upgrade.last.holds.namespace upgrade.last.holds.uid upgrade.last.installed_digest upgrade.last.kube_proxy_off upgrade.last.machine upgrade.last.node_uid upgrade.last.put_off upgrade.last.reason upgrade.last.started_micros upgrade.last.state upgrade.last.takes_picks upgrade.last.waiting.claim upgrade.last.waiting.controller_kind upgrade.last.waiting.controller_name upgrade.last.waiting.name upgrade.last.waiting.namespace upgrade.last.waiting.uid upgrade.leave_manifests upgrade.machines upgrade.pause_after_first_worker upgrade.pauses upgrade.request upgrade.resumed upgrade.schematic upgrade.schematic_override upgrade.takeover upgrade.to_version upgrade_check.kind upgrade_check.machines upgrade_check.request upgrade_check.to_version upgrade_held_picks.picks.machine upgrade_held_picks.picks.pod.name upgrade_held_picks.picks.pod.namespace upgrade_held_picks.picks.pod.uid upgrade_held_picks.request upgrade_resume.delete_pods.name upgrade_resume.delete_pods.namespace upgrade_resume.delete_pods.uid upgrade_resume.next.machine upgrade_resume.next.part upgrade_resume.request",
		// The receipt of a report with "stop" (the owner canceled, or the
		// hub no longer follows the request), "fenced", or "unknown"
		// (stop and report no more).
		"AgentLink.ApplyProgress": "fenced taken.stop unknown",
		// A word that what the agent's poll would be given changed,
		// "quiet", or "fenced": a mark and nothing else. It asks
		// the agent only to make now the poll or the report it makes
		// anyway, whose answers are the ones above, with their checks.
		"AgentLink.ApplyWait": "fenced quiet.mark word.mark",
		// The receipt of the report of an agent update, "unknown" (report it
		// no more), or "fenced": nothing the agent is asked to do.
		"AgentLink.AgentUpdateReport": "fenced taken unknown",
		// The receipt of an upgrade report with "stop" (the owner
		// canceled, or the hub no longer follows the request), "fenced",
		// or "unknown" (stop and report no more): stop only ever narrows
		// what the agent does. "pauses" is the offer's word as it stands
		// now (a caller paused the request, or ran the rest without
		// pauses), with the same reach.
		"AgentLink.UpgradeProgress": "fenced taken.pauses taken.stop unknown",
		// The receipt of a check's answer: nothing is asked in it.
		"AgentLink.UpgradeCheckReport": "fenced taken unknown",
		// A config import to read: its id, the machines an operator
		// asked for, by address, and the contract of the base the
		// settings are taken from. It asks the agent to read, never to
		// write: the read is Talos's redacted configuration and the
		// settings the agent judges itself, and the agent's own setting
		// may forbid it.
		"AgentLink.ConfigImportPoll": "fenced none offer.contract offer.machines offer.request",
		// The receipt of one machine of a read, "unknown" (send no more of
		// it), or "fenced": nothing the agent is asked to do.
		"AgentLink.ConfigImportRead": "fenced taken unknown",
	}
	got := map[string]string{}
	services := linkv1alpha1.File_minosd_link_v1alpha1_link_proto.Services()
	for i := range services.Len() {
		svc := services.Get(i)
		for j := range svc.Methods().Len() {
			m := svc.Methods().Get(j)
			name := string(svc.Name()) + "." + string(m.Name())
			if m.IsStreamingClient() || m.IsStreamingServer() {
				t.Errorf("%s is a stream; the link has unary calls only", name)
			}
			var fields []string
			fieldsOf("", m.Output(), &fields)
			slices.Sort(fields)
			got[name] = strings.Join(fields, " ")
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the calls of the link and what their answers hold:\n got %v\nwant %v", got, want)
	}
}
