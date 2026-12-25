package intentview

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/format"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// The format of a text, as the hub and the in-memory server answer it.
// Nothing of the text or of the answer is kept.

// legacyFields are the fields of the machine configuration beside which
// Talos 1.14 refuses a KubeNodeConfig document (KubeNodeConfig's
// V1Alpha1ConflictValidate), as the settings name them.
var legacyFields = []string{
	"machine.nodeLabels", "machine.nodeAnnotations", "machine.nodeTaints",
	"machine.kubelet.nodeIP", "machine.kubelet.registerWithFQDN", "machine.kubelet.skipNodeRegistration",
	"cluster.allowSchedulingOnControlPlanes", "cluster.allowSchedulingOnMasters",
}

// CannotRead is the agent's state Format is given for an agent that talks
// to the hub and said it cannot read its cluster: its last view is not
// current.
const CannotRead server.AttachmentState = "cannotRead"

// Format answers a format of a text that package intent accepts, for a
// cluster's machines, the settings its agent last reported and the facts the
// hub drew from the same report (each nil when none), and the state of its
// agent as the API shows it. detail is the detail of a 422 when the request
// cannot be answered as sent; err is the context's error when a rewrite's
// validation did not end in time.
func Format(ctx context.Context, req server.IntentFormatRequest, machines []server.Machine, settings *server.ClusterSettings, facts *RewriteFacts, agent server.AttachmentState) (out server.IntentFormat, detail string, err error) {
	out = server.IntentFormat{Action: req.Action, Changes: []server.IntentFormatChange{}, Refusals: []server.IntentFormatRefusal{}}
	if len(req.Patches) > maxValidationText {
		return out, "a text holds at most " + strconv.Itoa(maxValidationText) + " bytes", nil
	}
	refuse := func(reason server.IntentFormatRefusalReason, msg string) (server.IntentFormat, string, error) {
		out.Refusals = append(out.Refusals, server.IntentFormatRefusal{Reason: reason, Message: cut(msg, maxProblemMessage)})
		return out, "", nil
	}
	var action format.Action
	switch req.Action {
	case server.IntentFormatLayout:
		action = format.Layout
	case server.IntentFormatSchemaOrder:
		action = format.SchemaOrder
	case server.IntentFormatRewrite:
		action = format.Rewrite
	default:
		return out, "action is layout, schemaOrder or rewrite", nil
	}

	if action == format.Rewrite {
		if _, _, bad := reach(req.Target, machines); bad != "" {
			return out, bad, nil
		}
		if agent == CannotRead {
			return refuse(server.IntentFormatAgentNotConnected, "the cluster's agent cannot read the cluster: its last report of the machines cannot stand for them now, and a rewrite is decided on it")
		}
		if agent != server.AttachmentStateConnected {
			return refuse(server.IntentFormatAgentNotConnected, "the cluster's agent is "+string(agent)+": its last report of the machines cannot stand for them now, and a rewrite is decided on it")
		}
		line, reason, msg := rewriteLine(machines)
		if reason != "" {
			return refuse(reason, msg)
		}
		out.TalosLine = &line
	}

	r := format.Do(req.Patches, action)
	for _, c := range r.Changes {
		out.Changes = append(out.Changes, changeView(c))
	}
	for _, x := range r.Refusals {
		out.Refusals = append(out.Refusals, refusalView(x))
	}
	if len(r.Refusals) > 0 {
		out.Changes = []server.IntentFormatChange{}
		return out, "", nil
	}
	if len(r.Changes) == 0 {
		// Nothing changes: the text is answered as it was sent.
		out.Patches = &req.Patches
		return out, "", nil
	}
	if len(r.Text) > maxValidationText {
		out.Changes = []server.IntentFormatChange{}
		return refuse(server.IntentFormatTooLarge, "the result would be longer than a text may be ("+strconv.Itoa(maxValidationText)+" bytes)")
	}
	if parts := CheckSettingsText(r.Text); parts != nil {
		out.Changes = []server.IntentFormatChange{}
		var why []string
		for _, p := range parts {
			why = append(why, "line "+strconv.Itoa(int(p.Line))+": "+string(p.Reason))
		}
		return refuse(server.IntentFormatRefusedResult, "a save would refuse the result ("+strings.Join(why, ", ")+"); the text is left as it is")
	}
	if action == format.Rewrite {
		v, problems, bare, err := rewriteCheck(ctx, req, r.Text, *out.TalosLine, machines)
		if err != nil {
			return server.IntentFormat{}, "", err
		}
		if problems != nil {
			out.Changes = []server.IntentFormatChange{}
			out.Refusals = append(out.Refusals, problems...)
			return out, "", nil
		}
		fields, known := carriers(settings, len(machines))
		switch {
		case !known:
			out.Changes = []server.IntentFormatChange{}
			return refuse(server.IntentFormatUpgradedMachines, "Talos 1.14 refuses a KubeNodeConfig document on a machine whose own configuration has machine.nodeLabels or another field it replaces (control planes first configured on Talos 1.13 have one, and so has a machine an older text was applied to), and the agent has not reported the settings of every machine of this cluster, so the hub cannot tell that none has. The old fields stay valid on Talos 1.14, with a warning.")
		case len(fields) > 0:
			out.Changes = []server.IntentFormatChange{}
			return refuse(server.IntentFormatUpgradedMachines, "Talos 1.14 refuses a KubeNodeConfig document on a machine whose own configuration has "+strings.Join(fields, ", ")+", and the agent reports machines of this cluster that have it (control planes first configured on Talos 1.13 have machine.nodeLabels, and so has a machine an older text was applied to). Applying the rewritten text would fail there. The old fields stay valid on Talos 1.14, with a warning; a rewrite removes nothing from the machines.")
		}
		if why := roleCovered(facts, machines); why != "" {
			out.Changes = []server.IntentFormatChange{}
			msg := fmt.Sprintf("On a control plane with neither machine.nodeLabels nor a KubeNodeConfig of its own (one first configured on Talos 1.7 or earlier, or whose owner removed machine.nodeLabels), Talos adds the %s label and the NoSchedule taint itself; a KubeNodeConfig document is used as written, so applying the rewritten text would lose both there. %s. The hub adds no label or taint of its own.", controlPlaneLabel, why)
			if bare != "" {
				msg += " Talos says: " + bare
			}
			return refuse(server.IntentFormatNodeRoleImplicit, msg)
		}
		// The note is never cut: room is kept for it under the contract's bound.
		if len(out.Changes) > maxFormatChanges-1 {
			out.Changes = out.Changes[:maxFormatChanges-1]
		}
		out.Changes = append(out.Changes, server.IntentFormatChange{Kind: server.IntentFormatChangeNote,
			Message: "Checked on the agent's last report: no machine holds a field KubeNodeConfig replaces, and every control plane holds its role label in a KubeNodeConfig. " +
				"Not seen in that report: a false registerWithFQDN or skipNodeRegistration, an empty nodeIP or nodeLabels, cluster.allowSchedulingOnControlPlanes. " +
				"After a save, the comparison shows where Talos refuses an old field; a lost role label is only warned of, a lost taint not checked."})
		out.Validation = &v
	}
	if len(out.Changes) > maxFormatChanges {
		out.Changes = out.Changes[:maxFormatChanges]
	}
	out.Patches = &r.Text
	return out, "", nil
}

// rewriteLine is the one Talos line of a cluster's machines, 1.14 or later,
// or why a rewrite is refused.
func rewriteLine(machines []server.Machine) (line string, reason server.IntentFormatRefusalReason, msg string) {
	if len(machines) == 0 {
		return "", server.IntentFormatNoMachines, "the cluster has no machines, so the hub does not know the Talos line to rewrite for"
	}
	lines := map[string]bool{}
	for _, m := range machines {
		l, ok := validate.LineOf(m.Versions.Talos)
		if !ok {
			return "", server.IntentFormatLineUnknown, "machine " + machineName(m) + " reports a Talos version the hub cannot read"
		}
		lines[l] = true
	}
	if len(lines) > 1 {
		ls := make([]string, 0, len(lines))
		for l := range lines {
			ls = append(ls, l)
		}
		slices.SortFunc(ls, compareLines)
		return "", server.IntentFormatMixedLines, "the cluster's machines are on Talos " + strings.Join(ls, " and ") + ": while any machine is on an older line the text is not rewritten. Talos 1.14 still takes the old fields, with a warning, and an older line would refuse a KubeNodeConfig document"
	}
	for l := range lines {
		line = l
	}
	if compareLines(line, "1.14") < 0 {
		return "", server.IntentFormatLineTooOld, "the cluster is on Talos " + line + ", which does not know KubeNodeConfig (Talos 1.14.0 and later do); the old fields are the ones it takes"
	}
	for _, m := range machines {
		if !atLeast1140(m.Versions.Talos) {
			return "", server.IntentFormatLineTooOld, "machine " + machineName(m) + " is on Talos " + m.Versions.Talos + ", before 1.14.0, which does not know KubeNodeConfig"
		}
	}
	if !validate.Supported(line) {
		return "", server.IntentFormatLineUnknown, "the cluster is on Talos " + line + "; the hub validates a rewrite for Talos " + strings.Join(validate.Lines(), " and ") + " only"
	}
	return line, "", ""
}

func machineName(m server.Machine) string {
	if m.Hostname != "" {
		return m.Hostname
	}
	return m.Id
}

// atLeast1140 says whether a version tag is Talos 1.14.0 or later: a
// pre-release of 1.14.0 is before it.
func atLeast1140(tag string) bool {
	major, minor, ok := intent.Line(tag)
	if !ok {
		return false
	}
	if major != 1 || minor != 14 {
		return major > 1 || (major == 1 && minor > 14)
	}
	core, _, _ := strings.Cut(strings.TrimPrefix(tag, "v"), "+")
	core, _, pre := strings.Cut(core, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	n, err := strconv.Atoi(parts[2])
	return err == nil && (n > 0 || !pre)
}

// rewriteCheck validates the rewritten text for the line, for the machines
// the target reaches, as validateIntentText does. problems are refusals for
// errors Talos gives the new text and not the old one: what the rewrite
// itself would break.
func rewriteCheck(ctx context.Context, req server.IntentFormatRequest, text, line string, machines []server.Machine) (server.IntentValidation, []server.IntentFormatRefusal, string, error) {
	lines := []string{line}
	vreq := server.IntentValidationRequest{Patches: text, Target: req.Target, TalosLines: &lines}
	after, detail, err := Validate(ctx, vreq, machines, nil, Config{})
	if err != nil {
		return server.IntentValidation{}, nil, "", err
	}
	if detail != "" {
		return server.IntentValidation{}, []server.IntentFormatRefusal{{Reason: server.IntentFormatInvalidResult, Message: detail}}, "", nil
	}
	vreq.Patches = req.Patches
	before, _, err := Validate(ctx, vreq, machines, nil, Config{})
	if err != nil {
		return server.IntentValidation{}, nil, "", err
	}
	bare, err := bareMessage(ctx, req.Patches, text, line)
	if err != nil {
		return server.IntentValidation{}, nil, "", err
	}
	had := map[string]bool{}
	for _, l := range before.Lines {
		for _, p := range l.Problems {
			if p.Severity == server.IntentValidationError {
				had[p.Message] = true
			}
		}
	}
	var out []server.IntentFormatRefusal
	for _, l := range after.Lines {
		for _, p := range l.Problems {
			if p.Severity != server.IntentValidationError || had[p.Message] {
				continue
			}
			out = append(out, server.IntentFormatRefusal{Reason: server.IntentFormatInvalidResult, Document: p.Document, Path: p.Path, Line: p.Line,
				Message: cut("Talos "+l.Line+" would refuse the rewritten text: "+p.Message, maxProblemMessage)})
		}
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return after, out, bare, nil
}

// bareMessage is what Talos says of the new text, and not of the old, on a
// bare control plane (validate.OnBareControlPlane): the first such message,
// or "".
func bareMessage(ctx context.Context, old, text, line string) (string, error) {
	had := map[string]bool{}
	ps, err := validate.OnBareControlPlane(ctx, old, line)
	if err != nil {
		return "", err
	}
	for _, p := range ps {
		had[p.Message] = true
	}
	if ps, err = validate.OnBareControlPlane(ctx, text, line); err != nil {
		return "", err
	}
	for _, p := range ps {
		if !had[p.Message] {
			return p.Message, nil
		}
	}
	return "", nil
}

// controlPlaneLabel is the role label Talos adds on a control plane.
const controlPlaneLabel = "node-role.kubernetes.io/control-plane"

// maxFormatChanges is the contract's bound on a format's changes.
const maxFormatChanges = 200

// RewriteFacts are what the hub draws for a rewrite from the agent's last
// report, beside the settings the API shows: who holds the control plane's
// role label in a KubeNodeConfig, by machine id, and whether the report can
// say so of every machine. They are a status cache, rebuilt at every report.
type RewriteFacts struct {
	// RoleHolders are the ids of the machines whose KubeNodeConfig holds
	// the control plane's role label.
	RoleHolders []string `json:"roleHolders"`
	// HoldersKnown says that the report carried the settings of every
	// machine it read, none cut or unread: RoleHolders are all of them.
	HoldersKnown bool `json:"holdersKnown"`
	// MembersRead says that the agent read the cluster's member list
	// whole: no machine, a control plane among them, is missing from the
	// report for an unreadable list, a member without an address it may
	// send, or the bound on machines.
	MembersRead bool `json:"membersRead"`
	// Documents are the kinds of the documents each machine's
	// configuration holds ("v1alpha1" for the machine configuration), by
	// machine id, for the machines whose configuration the report read
	// whole. A view stored before this field has none.
	Documents map[string][]string `json:"documents,omitempty"`
}

// roleCovered says why the facts do not show the control plane's role label
// in a KubeNodeConfig on every control plane of the cluster, by machine id,
// or "" when they do.
func roleCovered(facts *RewriteFacts, machines []server.Machine) string {
	var cps []server.Machine
	for _, m := range machines {
		if m.Role == server.Controlplane {
			cps = append(cps, m)
		}
	}
	switch {
	case len(cps) == 0:
		return "No control plane of this cluster is known, so the hub cannot tell that none would lose them"
	case facts == nil:
		return "The agent has not reported which machines hold the label in a KubeNodeConfig"
	case !facts.MembersRead:
		return "The agent's last report did not read the cluster's member list whole, so a control plane may be missing from it"
	case !facts.HoldersKnown:
		return "The agent's last report does not carry the settings of every machine, so the hub cannot tell which hold the label"
	}
	var missing []string
	for _, m := range cps {
		if !slices.Contains(facts.RoleHolders, m.Id) {
			missing = append(missing, machineName(m))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	if len(missing) > 8 {
		missing = append(missing[:8], fmt.Sprintf("%d more", len(missing)-8))
	}
	return fmt.Sprintf("As the agent last reported, these control planes hold no such label in a KubeNodeConfig: %s", strings.Join(missing, ", "))
}

// carriers are the fields of legacyFields some machine of the cluster has,
// as the agent last reported the settings; known is false when the report
// does not cover every machine.
func carriers(s *server.ClusterSettings, machines int) (fields []string, known bool) {
	if s == nil || s.Read != server.SettingsReadReported || len(s.NotRead) > 0 || s.TooMany || int(s.Machines) < machines {
		return nil, false
	}
	for _, sec := range s.Sections {
		for _, st := range sec.Settings {
			if st.Document != "v1alpha1" || st.Machines == 0 {
				continue
			}
			for _, f := range legacyFields {
				if (st.Path == f || strings.HasPrefix(st.Path, f+".") || strings.HasPrefix(st.Path, f+"{")) && !slices.Contains(fields, f) {
					fields = append(fields, f)
				}
			}
		}
	}
	slices.Sort(fields)
	return fields, true
}

func changeView(c format.Change) server.IntentFormatChange {
	v := server.IntentFormatChange{Kind: server.IntentFormatChangeKind(c.Kind), Message: cut(c.Message, 1024)}
	if c.Document != "" {
		v.Document = ptrTo(cut(c.Document, maxProblemDocument))
	}
	if c.Path != "" && len(c.Path) <= maxProblemPath {
		v.Path = ptrTo(c.Path)
	}
	if c.Line > 0 {
		v.Line = ptrTo(int32(min(c.Line, 1<<31-1)))
	}
	return v
}

func refusalView(r format.Refusal) server.IntentFormatRefusal {
	v := server.IntentFormatRefusal{Reason: server.IntentFormatRefusalReason(r.Reason), Message: cut(r.Message, maxProblemMessage)}
	if r.Document != "" {
		v.Document = ptrTo(cut(r.Document, maxProblemDocument))
	}
	if r.Path != "" && len(r.Path) <= maxProblemPath {
		v.Path = ptrTo(r.Path)
	}
	if r.Line > 0 {
		v.Line = ptrTo(int32(min(r.Line, 1<<31-1)))
	}
	return v
}
