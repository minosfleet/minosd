package linkclient

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The owner's setting of config imports, as the agent's Hello says it.
const (
	ConfigImportAllowed   = "allowed"
	ConfigImportForbidden = "forbidden"
)

// Bounds of a read the agent sends: MaxConfigImportText of text per
// machine, MaxConfigImportRead in all, MaxConfigImportMachines machines.
// A read past them is sent as too large, with nothing of it.
const (
	MaxConfigImportText     = 1 << 20
	MaxConfigImportRead     = 16 << 20
	MaxConfigImportMachines = 256
)

// The reasons a machine is not read, of the closed list.
const (
	ImportUnreachable  = "unreachable"
	ImportUnreadable   = "unreadable"
	ImportPrivateKey   = "privateKey"
	ImportSecretCopied = "secretCopied"
)

// The reasons a machine is read and its settings are not taken, of the
// closed list.
const (
	SettingsNoControlPlane   = "noControlPlane"
	SettingsNoCleanContract  = "noCleanContract"
	SettingsUnknownContract  = "unknownContract"
	SettingsSecretInSettings = "secretInSettings"
	SettingsIdentity         = "identityInSettings"
	SettingsAgentDocument    = "agentDocument"
	SettingsTooLarge         = "tooLarge"
	SettingsNotFixpoint      = "notFixpoint"
	SettingsUnreadable       = "unreadable"
)

// The reasons a machine is read and not rendered from the cluster's
// intent, of the closed list.
const (
	RenderedNoCluster  = "noCluster"
	RenderedUnmerged   = "unmerged"
	RenderedKeptAbsent = "keptAbsent"
	RenderedTalosKeeps = "talosKeeps"
	RenderedUnknown    = "unknown"
	RenderedPrivateKey = "privateKey"
	RenderedTooLarge   = "tooLarge"
	RenderedUnreadable = "unreadable"
)

// contractForm is a version contract as the link names one.
var contractForm = regexp.MustCompile(`^1\.[0-9]{1,3}$`)

// ErrImportUnknown says that the hub has no such import offered in this
// session: the agent sends no more of it.
var ErrImportUnknown = errors.New("linkclient: the hub has no such config import in this session")

// ErrImportRefused says that the hub does not take the read for what it
// carries: the same read is refused again.
var ErrImportRefused = errors.New("linkclient: the hub refused the config import's read")

var configImportForm = regexp.MustCompile(`^ci-[0-9a-f]{24}$`)

// ConfigImportOffer is a config import an operator asked for: read the
// machines named by address, or every machine when Machines is empty.
type ConfigImportOffer struct {
	Request  string
	Machines []string
	// Contract is the contract of the base the settings are taken from;
	// empty for the agent to infer it.
	Contract string
}

// ContractSize is a contract's size, as the agent measured it.
type ContractSize struct {
	Contract string
	Lines    int
	Secret   bool
}

// ImportPath is a field path of a read, as the intent's paths are written.
type ImportPath struct {
	Document string
	Path     string
}

// ConfigImportMachine is one machine of a read: its configuration in the
// whole form (intent.ReadWhole), or the reason it was not read.
type ConfigImportMachine struct {
	Machine         string
	Role            string
	Text            string
	OwnedByUpgrades []ImportPath
	Reason          string
	// Read is the keyed digest of Text (intent.ReadDigestForm); empty with
	// Reason.
	Read string
	// Settings is the difference from Talos's generated base of Contract,
	// as one text with !replace and !remove; empty with Reason or
	// SettingsReason.
	Settings       string
	SettingsReason string
	Contract       string
	// Contracts are the sizes of every contract tried.
	Contracts []ContractSize
	// Rendered is the machine's configuration as the intent of the
	// settings form, version RenderedVersion, renders it, in Text's form;
	// empty when the agent holds no such intent, or with RenderedReason.
	Rendered        string
	RenderedVersion uint64
	RenderedReason  string
	// LeftOut counts the documents of Text's machine that Text leaves
	// out: the agent's own, and the others of a name kept for the agent.
	// Zero with Reason.
	LeftOut LeftOut
}

// LeftOut counts the documents a read of a machine leaves out of the
// owner's configuration: the agent's own documents, and the others of a
// name kept for the agent. What they hold is never sent.
type LeftOut struct {
	Agent, Foreign int
}

// Total is every document left out.
func (l LeftOut) Total() int { return l.Agent + l.Foreign }

func configImportSetting(s string) linkv1alpha1.ConfigImportSetting {
	switch s {
	case ConfigImportAllowed:
		return linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_ALLOWED
	case ConfigImportForbidden:
		return linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_FORBIDDEN
	}
	return linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_UNSPECIFIED
}

// ConfigImportPoll asks for the next config import of the agent's cluster,
// in the session of the epoch and the stream. ok is false when there is
// none. ErrFenced: the session is gone. An offer of another form is not an
// answer of the protocol (ErrBadAnswer) and nothing of it is read.
func (c *Client) ConfigImportPoll(ctx context.Context, epoch uint64, stream string) (offer ConfigImportOffer, ok bool, err error) {
	if _, err := c.ready(); err != nil {
		return ConfigImportOffer{}, false, err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.ConfigImportPoll(ctx, connect.NewRequest(&linkv1alpha1.ConfigImportPollRequest{Epoch: epoch, Stream: stream}))
	if err != nil {
		return ConfigImportOffer{}, false, unimplemented(try, "config import poll", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ConfigImportPollResponse_None:
		return ConfigImportOffer{}, false, nil
	case *linkv1alpha1.ConfigImportPollResponse_Fenced:
		return ConfigImportOffer{}, false, ErrFenced
	case *linkv1alpha1.ConfigImportPollResponse_Offer:
		o := r.Offer
		if !configImportForm.MatchString(o.GetRequest()) || len(o.GetMachines()) > MaxConfigImportMachines ||
			(o.GetContract() != "" && !contractForm.MatchString(o.GetContract())) {
			return ConfigImportOffer{}, false, ErrBadAnswer
		}
		seen := map[string]bool{}
		for _, m := range o.GetMachines() {
			if m == "" || len(m) > 256 || seen[m] {
				return ConfigImportOffer{}, false, ErrBadAnswer
			}
			seen[m] = true
		}
		return ConfigImportOffer{Request: o.GetRequest(), Machines: append([]string(nil), o.GetMachines()...), Contract: o.GetContract()}, true, nil
	}
	return ConfigImportOffer{}, false, ErrBadAnswer
}

// ConfigImportRead sends one machine of the read of an offered import,
// total being the machines the read sends in all; with m nil, it says that
// the read is too large and sends nothing of it. ErrImportUnknown: send no
// more of it. ErrImportRefused: the hub does not take what it carries. ErrFenced: the session is gone.
func (c *Client) ConfigImportRead(ctx context.Context, epoch uint64, stream, request string, m *ConfigImportMachine, total uint32) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	if !configImportForm.MatchString(request) {
		return ErrBadAnswer
	}
	req := &linkv1alpha1.ConfigImportReadRequest{Epoch: epoch, Stream: stream, Request: request, Total: total, TooLarge: m == nil}
	if m != nil {
		pm := &linkv1alpha1.ConfigImportMachine{Machine: m.Machine, Role: m.Role, Text: m.Text, Reason: m.Reason, Read: m.Read,
			Settings: m.Settings, SettingsReason: m.SettingsReason, Contract: m.Contract,
			Rendered: m.Rendered, RenderedVersion: m.RenderedVersion, RenderedReason: m.RenderedReason}
		for _, c := range m.Contracts {
			pm.Contracts = append(pm.Contracts, &linkv1alpha1.ConfigImportContract{Contract: c.Contract, Lines: uint32(min(max(c.Lines, 0), math.MaxUint32)), Secret: c.Secret})
		}
		for _, p := range m.OwnedByUpgrades {
			pm.OwnedByUpgrades = append(pm.OwnedByUpgrades, &linkv1alpha1.ConfigImportPath{Document: p.Document, Path: p.Path})
		}
		req.Machine = pm
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.ConfigImportRead(ctx, connect.NewRequest(req))
	if connect.CodeOf(err) == connect.CodeInvalidArgument {
		return fmt.Errorf("%w: %w", ErrImportRefused, unimplemented(try, "config import read", err))
	}
	if err != nil {
		return unimplemented(try, "config import read", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ConfigImportReadResponse_Taken:
		return nil
	case *linkv1alpha1.ConfigImportReadResponse_Unknown:
		return ErrImportUnknown
	case *linkv1alpha1.ConfigImportReadResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}

// ConfigImportMachineSize is what the hub's link counts of a machine of a
// read against MaxConfigImportRead: every field, and 8 bytes for the
// machine and for each contract tried.
func ConfigImportMachineSize(m ConfigImportMachine) int {
	n := len(m.Text) + len(m.Machine) + len(m.Role) + len(m.Reason) + len(m.Read) +
		len(m.Settings) + len(m.SettingsReason) + len(m.Contract) +
		len(m.Rendered) + len(m.RenderedReason) + 8
	for _, p := range m.OwnedByUpgrades {
		n += len(p.Document) + len(p.Path)
	}
	for _, c := range m.Contracts {
		n += len(c.Contract) + 8
	}
	return n
}
