// Package upgrade is the agent's Talos upgrade engine: it runs one upgrade
// request on the machines of the cluster the agent runs in, as talosctl's
// own steps, each checked before the next.
//
// Before any machine changes, for the whole request (plan.go): every chosen
// machine is a member of the cluster by its address; each machine's version
// can go to the target by the Talos machinery's own compatibility tables,
// and never back; the running Kubernetes is supported by the target; a
// cluster of two control planes is refused unless the request allows it;
// each machine's installer is named from its own schematic on the image
// factory, resolved to a digest, and that digest's signature checked
// offline under the factory's identity. Anything that cannot be decided
// refuses the request, with nothing changed.
//
// Then control planes one at a time, a first worker alone, workers in
// batches. Before a step on the machine the agent runs on, the run is
// handed to a ready standby pod on another node; with none ready, that
// machine goes last of all, whatever its role: draining or rebooting it
// ends the agent's pod. Per machine
// (machine.go): on a control plane the etcd gate; Talos pulls the installer
// by its verified digest and installs it without a reboot; when the
// request drains, the node is cordoned and drained; the machine reboots;
// the engine waits for a new boot ID and reads the version, which must be
// the target in full (else Talos rolled it back, and the request stops);
// the health gates and the node's Ready; the node is uncordoned.
//
// The package changes machines through three calls of the Talos API, all in
// talos.go (Pull, Install, Reboot), through Configs.Apply for a Kubernetes
// upgrade (a field of a machine's configuration tried, then kept; its
// implementation is the apply engine's client, in the command), and nodes
// only through Nodes, whose Kubernetes implementation is not part of this
// package. Nothing that
// Talos, the registry or Kubernetes says leaves it as text: every state and
// reason is one word of a closed list.
package upgrade

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/resources/block"

	"github.com/minosfleet/minosd/internal/agent/apigate"
	"github.com/minosfleet/minosd/internal/agent/observe"
)

// State is where a machine is in an upgrade: the contract's closed list.
type State string

const (
	Pending              State = "pending"
	Installing           State = "installing"
	Installed            State = "installed"
	Cordoned             State = "cordoned"
	Draining             State = "draining"
	Rebooting            State = "rebooting"
	Checking             State = "checking"
	Done                 State = "done"
	Failed               State = "failed"
	RolledBackByTalos    State = "rolledBackByTalos"
	InstalledNotRebooted State = "installedNotRebooted"
	Skipped              State = "skipped"
	NotChosen            State = "notChosen"
	AlreadyAt            State = "alreadyAt"
	// The steps of a Kubernetes upgrade (kube.go).
	PullingImages              State = "pullingImages"
	UpgradingAPIServer         State = "upgradingApiServer"
	UpgradingControllerManager State = "upgradingControllerManager"
	UpgradingScheduler         State = "upgradingScheduler"
	SettingKubeProxy           State = "settingKubeProxy"
	UpgradingKubelet           State = "upgradingKubelet"
	// PreparingKubelet: a control plane in its kubelet's turn, its static
	// pods moved before the kubelets: its kubelet's image pulled, its
	// moved fields read again, before its drain or its kubelet's try.
	PreparingKubelet State = "preparingKubelet"
	// The manifests sync of a Kubernetes upgrade (ManifestsStep): its state
	// while it runs. Its other states are pending, done, failed and
	// skipped.
	SyncingManifests State = "syncingManifests"
)

// ManifestsStates are the states of a Kubernetes upgrade's manifests sync.
var ManifestsStates = []State{Pending, SyncingManifests, Done, Failed, Skipped}

// States are the states above.
var States = []State{Pending, Installing, Installed, Cordoned, Draining, Rebooting, Checking, Done, Failed,
	RolledBackByTalos, InstalledNotRebooted, Skipped, NotChosen, AlreadyAt,
	PullingImages, UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy, UpgradingKubelet, PreparingKubelet}

// final says whether a machine's state is one it ends in.
func (s State) final() bool {
	switch s {
	case Done, Failed, RolledBackByTalos, InstalledNotRebooted, Skipped, NotChosen, AlreadyAt:
		return true
	}
	return false
}

// Reason says why a machine is in its state: one word of Reasons, never a
// text of Talos, of the registry or of Kubernetes.
type Reason string

// The reasons. A refusal of the whole request names the machine it was
// decided on (its state skipped), or none.
const (
	// Refusals of the whole request, before any machine changes.
	ReasonBusy            Reason = "busy"
	ReasonUnreachable     Reason = "unreachable"
	ReasonMembers         Reason = "membersUnknown"
	ReasonTooMany         Reason = "tooManyMachines"
	ReasonChosenGone      Reason = "chosenMachineGone"
	ReasonOwnUnknown      Reason = "ownMachineUnknown"
	ReasonTwoCPs          Reason = "twoControlPlanes"
	ReasonBadRequest      Reason = "requestNotValid"
	ReasonVersionUnknown  Reason = "versionUnknown"
	ReasonNotNewer        Reason = "notNewer"
	ReasonPath            Reason = "pathRefused"
	ReasonTalosTooOld     Reason = "talosTooOld"
	ReasonK8sUnknown      Reason = "kubernetesUnknown"
	ReasonK8sNotSupported Reason = "kubernetesNotSupported"
	ReasonSchematic       Reason = "schematicUnknown"
	// The machine has no schematic and runs system extensions: its
	// installer cannot be named.
	ReasonExtensionsNoSchematic Reason = "extensionsNoSchematic"
	// The request names a schematic other than the machine's own (or the
	// machine's own cannot be named) and the owner did not acknowledge
	// that its extensions change.
	ReasonSchematicNotAck Reason = "schematicNotAcknowledged"
	// The named schematic holds something besides official system
	// extensions, or its content is not what its id names, or it could not
	// be read in its bounds.
	ReasonNotExtensionsOnly Reason = "schematicNotExtensionsOnly"
	// A machine's own schematic, which a named one would replace, holds
	// more than official system extensions (an overlay, kernel arguments,
	// a configuration), or cannot be read from the factory: replacing it
	// would remove them, which no acknowledgement allows.
	ReasonOwnNotExtensionsOnly Reason = "ownSchematicNotExtensionsOnly"
	// The machine has no schematic and no extension, as one installed from
	// Talos's own installer, but is not amd64: an image built with an
	// overlay looks the same, so its installer cannot be named.
	ReasonStockArch Reason = "stockOtherArch"
	// The target's installer would refuse the machine's configuration
	// (installerconfig.go): machine.install.extraKernelArgs stands beside
	// machine.install.grubUseUKICmdline: true, or Talos's validation
	// refuses it for another reason.
	ReasonKernelArgs       Reason = "kernelArgsConflict"
	ReasonInstallerRefuses Reason = "installerRefusesConfig"
	// ReasonVolumesNotReady: a machine has a volume that Talos 1.15 and
	// later wait for before the kubelet starts, and that is not ready (a
	// volume encrypted with a TPM key whose disk is not found, for one).
	ReasonVolumesNotReady Reason = "volumesNotReady"
	// ReasonFormMove: a Talos request to the line of the agent Talos runs,
	// or later, of an agent in a Kubernetes Deployment (formMoves). It is
	// decided on no machine, before anything is read.
	ReasonFormMove Reason = "agentFormMove"

	ReasonNotFactory  Reason = "notFactory"
	ReasonSecureBoot  Reason = "secureBoot"
	ReasonPlatform    Reason = "platformUnknown"
	ReasonRegistry    Reason = "registryUnreachable"
	ReasonNoInstaller Reason = "installerNotFound"
	// The signature check's words (internal/agent/signature).
	ReasonSigMissing   Reason = "signatureMissing"
	ReasonSigInvalid   Reason = "signatureInvalid"
	ReasonSigner       Reason = "signerNotFactory"
	ReasonOtherDigest  Reason = "otherDigest"
	ReasonNotSignature Reason = "notSignature"
	// The signature names another installer than the machine's own
	// platform and schematic.
	ReasonOtherInstaller Reason = "otherInstaller"
	// A machine's own steps.
	ReasonNotHealthy    Reason = "notHealthyBefore"
	ReasonVersionChange Reason = "versionChanged"
	ReasonEtcd          Reason = "etcdUnhealthy"
	ReasonPull          Reason = "pullFailed"
	ReasonInstall       Reason = "installFailed"
	ReasonInstallLost   Reason = "installNotAnswered"
	ReasonCordon        Reason = "cordonFailed"
	// Who cordoned the node, said on the step from the cordon to the
	// machine's end (cordoned, draining, rebooting, checking), so that a
	// takeover knows whether to uncordon it: cordoning is said before the
	// call and means unknown (the node is then left cordoned);
	// cordonedByRun that this request cordoned it; cordonedBefore that it
	// was cordoned before, and stays so.
	ReasonCordoning      Reason = "cordoning"
	ReasonCordonedByRun  Reason = "cordonedByRun"
	ReasonCordonedBefore Reason = "cordonedBefore"
	ReasonDrainBlocked   Reason = "drainBlocked"
	// Disruption budgets hold pods of the machine's node (Holds on its
	// step): before its cordon the run waits for them, then pauses there
	// with the node not cordoned (PausedForDrainHeld), the machine as it
	// was before its drain (pending, or installed and not rebooted). Said
	// while the run waits and while it is paused.
	ReasonDrainHeld     Reason = "drainHeld"
	ReasonDrain         Reason = "drainFailed"
	ReasonBootID        Reason = "bootIDUnread"
	ReasonReboot        Reason = "rebootNotSeen"
	ReasonBootLost      Reason = "machineNotBack"
	ReasonRolledBack    Reason = "rolledBackByTalos"
	ReasonOtherVersion  Reason = "versionUnexpected"
	ReasonGates         Reason = "gatesFailed"
	ReasonUncordon      Reason = "uncordonFailed"
	ReasonCanceled      Reason = "canceled"
	ReasonHalted        Reason = "halted"
	ReasonUnexpected    Reason = "unexpected"
	ReasonResumedFailed Reason = "endedBefore"
	// The machine's node is the cluster's only Ready, schedulable node: it
	// was neither cordoned nor drained.
	ReasonOnlyNode Reason = "notDrainedOnlyNode"
	// The agent's account lacks a right of the manage mode's ClusterRole,
	// or it could not be read, when the run began: this run changed
	// nothing (a session it takes over may have). The agent's log says it;
	// the request ends refused, or machineFailed after a takeover.
	ReasonRights Reason = "rightsMissing"
	// The machine runs the version and its node stays cordoned: the Node
	// at its address is not the one the run cordoned (its UID differs: the
	// Node was replaced), and the run never uncordons another Node.
	ReasonNodeReplaced Reason = "nodeReplaced"
	// The machine runs the version and its node stays cordoned: the session
	// taken over said that it cordoned the node and not which Node it was
	// (an agent of an earlier release), or said cordoning (the answer to
	// its cordon was not heard), so the run cannot tell it is the
	// request's cordon and leaves it. Said from the drain on, so that a
	// next takeover keeps it too.
	ReasonCordonKept Reason = "cordonKept"

	// A Kubernetes upgrade's words (kube.go).
	//
	// The request names machines and leaves out a control plane not on
	// the target: a kubelet could become newer than its API server, or the
	// control plane's kube-proxy field is not at the target, so the sync
	// at the end could not run.
	ReasonCPsFirst Reason = "controlPlanesFirst"
	// The machine's configuration cannot be read.
	ReasonConfigUnread Reason = "configUnread"
	// The machine's configuration does not set the component's image
	// (Talos then runs its own default, which the engine does not move).
	ReasonImageNotSet Reason = "imageNotSet"
	// The component's image is pinned by digest, or its tag is not a
	// Kubernetes version: the engine changes only a version tag.
	ReasonImagePinned Reason = "imagePinned"
	// The change could not be built from the machine's configuration, or
	// would change more than the one image field.
	ReasonImageNotBuilt Reason = "imageNotBuilt"
	// The machine holds a configuration it does not keep (a try pending,
	// or a staged change) that is not this agent's own.
	ReasonTryPending Reason = "tryPending"
	// The configuration changed between the engine's reads.
	ReasonConfigChanged Reason = "configChanged"
	// The machine was applying another configuration at every try.
	ReasonConfigLocked Reason = "configLocked"
	// Talos refused the change: the machine kept its configuration.
	ReasonApplyRefused Reason = "applyRefused"
	// A gate did not pass and Talos took the change back at the end of its
	// try.
	ReasonTryRolledBack Reason = "tryRolledBack"
	// A gate did not pass, or the confirmation was not heard, and the
	// machine was not seen holding its configuration from before.
	ReasonRollbackNotSeen Reason = "rollbackNotSeen"
	// The change clearly could not run (a terminal signal of the closed
	// list, read from Talos while its try was pending), and the agent
	// applied the configuration from before the try without a reboot, and
	// read it back.
	ReasonRolledBackEarly Reason = "rolledBackEarly"
	// The change clearly could not run, and the agent's apply of the
	// configuration from before the try was refused, its answer lost, or
	// taken by Talos with the machine then not read running it; at the end
	// of the try's window the machine was still not seen running that
	// configuration.
	ReasonRollbackUnconfirmed Reason = "rollbackUnconfirmed"
	// Right before a kubelet change, or before a control plane's controller
	// manager, scheduler or kube-proxy field moves, a control plane's API
	// server runs an older version than the target.
	ReasonAPIServerBehind Reason = "apiServerBehind"

	// The pre-checks of a Kubernetes minor step (Manifests.Check), each a
	// refusal of the whole request before any machine changes, named by
	// the kind of the check that failed.
	//
	// A control plane's API server, controller manager or scheduler runs
	// with a flag, a feature gate or an admission plugin the target
	// removes.
	ReasonRemovedFlags Reason = "removedFlagsInUse"
	// A machine's kubelet runs with a flag the target removes.
	ReasonRemovedKubeletFlags Reason = "removedKubeletFlagsInUse"
	// The cluster holds objects of an API version the target removes.
	ReasonRemovedAPIs Reason = "removedApisInUse"
	// A pre-check could not be decided: a read failed or was refused.
	ReasonPreCheckUnread Reason = "preCheckUnread"

	// The checks of the images a Kubernetes request sets (kubeimages.go),
	// each a refusal of the whole request before any machine changes;
	// imageRepositoryNotChecked is also the sync's word for a kube-proxy
	// image the run did not check.
	//
	// An image the request would set is not of the repository whose
	// signatures the agent checks for its field: the four control-plane
	// images of registry.k8s.io and Sidero Labs' kubelet of ghcr.io.
	ReasonImageRepository Reason = "imageRepositoryNotChecked"
	// The registry has no image of the target under the image's tag.
	ReasonImageNotFound Reason = "imageNotFound"
	// The registry did not answer as asked, also after it was asked again
	// within the pre-check's bound.
	ReasonImageRegistry Reason = "imageRegistryUnreachable"
	// The registry holds no signature of the image's digest.
	ReasonImageSigMissing Reason = "imageSignatureMissing"
	// No signature of the image verifies against the agent's trusted root,
	// or what the registry holds does not read as one.
	ReasonImageSigInvalid Reason = "imageSignatureInvalid"
	// A signature verifies and was made by another identity than the one
	// the image's repository is signed by.
	ReasonImageSigner Reason = "imageSignerOther"
	// The signature by the right identity is of another image: another
	// digest than the registry named, or another repository.
	ReasonImageOtherDigest Reason = "imageSignatureOtherImage"

	// The manifests sync's words (ManifestsStep.Reason).
	//
	// A control plane was read, and none runs the target in every
	// component.
	ReasonNoCPOnTarget Reason = "noControlPlaneOnTarget"
	// No control plane, or not its Manifest resources, or not the
	// inventory, could be read.
	ReasonManifestsUnread Reason = "manifestsUnread"
	// Talos's inventory holds a CustomResourceDefinition or a Namespace no
	// control plane renders any more: the sync would delete it, with all it
	// holds, and never does. Nothing was applied.
	ReasonManifestsOutside Reason = "manifestsOutsideSync"
	// Two control planes render different bootstrap manifests (by kind,
	// namespace and name): one's configuration lacks a document another's
	// has. Syncing one rendering would delete what only the others render.
	// Nothing was applied.
	ReasonManifestsDiffer Reason = "manifestsDiffer"
	// The rendered kube-proxy runs another version than the target on
	// every control plane read: its field in the configuration is not at
	// the target. The image step of a control plane sets it, also when it
	// was not set, and a request that leaves a control plane out is
	// refused before any machine (controlPlanesFirst) unless that field
	// is already at the target; so only a change made beside the request
	// leaves it so. Nothing was applied.
	ReasonProxyNotOnTarget Reason = "proxyNotOnTarget"
	// Kubernetes refused the apply, or it did not end: objects may have
	// been applied, and objects of the inventory that Talos no longer
	// renders may have been deleted before the one that failed.
	ReasonManifestsNotApplied Reason = "manifestsNotApplied"
	// The manifests were applied, and an object the inventory lists and
	// Talos no longer renders was kept: it carries no inventory
	// annotation. Whose it is is not known (Talos writes existing objects
	// into its inventory without the annotation). Others may have been
	// deleted. talosctl upgrade-k8s deletes it; the owner decides.
	ReasonManifestsNotOwned Reason = "manifestsNotOwned"
	// The objects were applied and pruned and did not become ready in
	// time.
	ReasonManifestsNotReady Reason = "manifestsNotReady"
	// The request asked to leave the manifests as they are: nothing was
	// read for them and nothing applied.
	ReasonManifestsLeft Reason = "manifestsLeft"
)

// Reasons are every word a machine's reason may be: the engine's closed
// list, in one place, for whoever holds a report to it.
var Reasons = []Reason{
	ReasonBusy, ReasonUnreachable, ReasonMembers, ReasonTooMany, ReasonChosenGone, ReasonOwnUnknown, ReasonTwoCPs,
	ReasonBadRequest, ReasonVersionUnknown, ReasonNotNewer, ReasonPath, ReasonTalosTooOld, ReasonK8sUnknown,
	ReasonK8sNotSupported, ReasonSchematic, ReasonExtensionsNoSchematic, ReasonSchematicNotAck, ReasonNotExtensionsOnly, ReasonOwnNotExtensionsOnly, ReasonStockArch, ReasonKernelArgs, ReasonInstallerRefuses, ReasonVolumesNotReady, ReasonFormMove,
	ReasonNotFactory, ReasonSecureBoot, ReasonPlatform, ReasonRegistry, ReasonNoInstaller, ReasonSigMissing, ReasonSigInvalid, ReasonSigner, ReasonOtherDigest, ReasonNotSignature,
	ReasonOtherInstaller, ReasonNotHealthy, ReasonVersionChange, ReasonEtcd, ReasonPull, ReasonInstall, ReasonInstallLost, ReasonCordon,
	ReasonCordoning, ReasonCordonedByRun, ReasonCordonedBefore, ReasonDrainBlocked, ReasonDrainHeld,
	ReasonDrain, ReasonBootID, ReasonReboot, ReasonBootLost, ReasonRolledBack, ReasonOtherVersion, ReasonGates,
	ReasonUncordon, ReasonCanceled, ReasonHalted, ReasonUnexpected, ReasonResumedFailed, ReasonOnlyNode, ReasonRights,
	ReasonNodeReplaced, ReasonCordonKept,
	ReasonCPsFirst, ReasonConfigUnread, ReasonImageNotSet, ReasonImagePinned, ReasonImageNotBuilt, ReasonTryPending,
	ReasonConfigChanged, ReasonConfigLocked, ReasonApplyRefused, ReasonTryRolledBack, ReasonRollbackNotSeen, ReasonAPIServerBehind,
	ReasonRolledBackEarly, ReasonRollbackUnconfirmed,
	ReasonRemovedFlags, ReasonRemovedKubeletFlags, ReasonRemovedAPIs, ReasonPreCheckUnread, ReasonManifestsOutside, ReasonManifestsUnread,
	ReasonManifestsDiffer,
	ReasonImageRepository, ReasonImageNotFound, ReasonImageRegistry, ReasonImageSigMissing, ReasonImageSigInvalid, ReasonImageSigner,
	ReasonImageOtherDigest,
}

// ManifestsReasons are every word the manifests sync's reason may be.
var ManifestsReasons = []Reason{
	ReasonNoCPOnTarget, ReasonManifestsUnread, ReasonManifestsOutside, ReasonManifestsDiffer, ReasonProxyNotOnTarget, ReasonManifestsNotApplied,
	ReasonManifestsNotOwned, ReasonManifestsNotReady, ReasonManifestsLeft, ReasonCanceled, ReasonHalted, ReasonUnexpected, ReasonRights, ReasonBadRequest,
	ReasonImageRepository,
}

// End is why a run ended: the contract's closed list of the request's
// reasons that an agent sends, "" when every machine runs the version.
type End string

const (
	EndMachineFailed    End = "machineFailed"
	EndRolledBack       End = "rolledBackByTalos"
	EndDrainBlocked     End = "drainBlocked"
	EndGateFailed       End = "gateFailed"
	EndPathRefused      End = "pathRefused"
	EndSignatureRefused End = "signatureRefused"
	EndRefused          End = "refused"
	EndCanceled         End = "canceled"
	// Every machine of a Kubernetes upgrade ended done or at the version,
	// and the manifests sync did not end done: its reason says why.
	EndManifests End = "manifestsSyncFailed"
)

// endOf is the end of a run that stopped on a machine of reason r. The
// three refusals say that no machine was changed; a run that changed one
// before ends machineFailed instead (run.changed).
func endOf(r Reason) End {
	switch r {
	case ReasonNotNewer, ReasonPath, ReasonK8sNotSupported, ReasonTalosTooOld, ReasonFormMove:
		return EndPathRefused
	case ReasonSigMissing, ReasonSigInvalid, ReasonSigner, ReasonOtherDigest, ReasonNotSignature, ReasonOtherInstaller,
		ReasonImageSigMissing, ReasonImageSigInvalid, ReasonImageSigner, ReasonImageOtherDigest:
		return EndSignatureRefused
	case ReasonBusy, ReasonUnreachable, ReasonMembers, ReasonTooMany, ReasonChosenGone, ReasonOwnUnknown, ReasonTwoCPs,
		ReasonBadRequest, ReasonVersionUnknown, ReasonK8sUnknown, ReasonSchematic, ReasonExtensionsNoSchematic, ReasonSchematicNotAck, ReasonNotExtensionsOnly, ReasonOwnNotExtensionsOnly, ReasonStockArch, ReasonKernelArgs, ReasonInstallerRefuses, ReasonVolumesNotReady,
		ReasonNotFactory, ReasonSecureBoot, ReasonPlatform, ReasonRegistry, ReasonNoInstaller, ReasonRights,
		ReasonCPsFirst, ReasonConfigUnread, ReasonImageNotSet, ReasonImagePinned, ReasonImageNotBuilt, ReasonTryPending,
		ReasonRemovedFlags, ReasonRemovedKubeletFlags, ReasonRemovedAPIs, ReasonPreCheckUnread, ReasonManifestsOutside, ReasonManifestsUnread,
		ReasonManifestsDiffer, ReasonImageRepository, ReasonImageNotFound, ReasonImageRegistry:
		return EndRefused
	case ReasonNotHealthy, ReasonEtcd, ReasonGates, ReasonTryRolledBack, ReasonRolledBackEarly:
		return EndGateFailed
	case ReasonDrainBlocked:
		return EndDrainBlocked
	case ReasonRolledBack:
		return EndRolledBack
	case ReasonCanceled:
		return EndCanceled
	}
	return EndMachineFailed
}

// refusal says whether an end says that no machine was changed.
func (e End) refusal() bool {
	return e == EndPathRefused || e == EndSignatureRefused || e == EndRefused
}

// Phase is where a run is.
type Phase int

const (
	PhaseRunning Phase = iota + 1
	PhasePaused
	PhaseEnded
)

// What a Kubernetes run does with the kube-proxy field of a control plane
// that has kube-proxy off (MachineStep.ProxyOff): it moves the version of the
// image named there, or finds none named and has no such step.
const (
	ProxyVersionOnly = "versionOnly"
	ProxyNoImage     = "noImage"
)

// MachineStep is one machine of a run, in the shape of the link's report.
type MachineStep struct {
	// Machine is the address the machine is read at, as a snapshot names
	// it (its node IP).
	Machine      string
	ControlPlane bool
	State        State
	Reason       Reason
	// FromVersion is the version the machine ran before; "" when it was
	// not read or is not a release version of the hub's form.
	FromVersion     string
	Started, Ended  time.Time
	InstalledDigest string
	// NodeUID is the UID of the Kubernetes Node the run cordoned, said
	// with the word cordonedByRun (and kept when the machine ends): the
	// run, and a session that takes it over, uncordons only a Node of that
	// UID. "" when the run cordoned no node.
	NodeUID string
	// Holds are the pods of the machine's node disruption budgets hold,
	// with the word drainHeld, or while its drain waits for them (state
	// Draining); nil for none.
	Holds []Hold
	// Waiting are, with the word drainHeld after a drain, the pods that
	// drain evicted whose volume only the machine's node can mount: made
	// again, they wait for the node, and a budget that counts them may be
	// what holds; at most MaxHolds. nil for none.
	Waiting []Pin
	// HeldUntil is, while the run waits for the holds it names (before
	// the cordon, with the word drainHeld; or in the drain, state
	// Draining), when it stops waiting: the machine then stops, held, and
	// the run pauses on it. Zero otherwise; never given back by a
	// takeover (a new session waits anew).
	HeldUntil time.Time
	// Gate is, for a machine a gate stopped, the gate that did not pass (a
	// word of apply.Gate), and GateMachine the address of the machine it
	// read; "" otherwise.
	Gate, GateMachine string
	// ProxyOff is, on a control plane of a Kubernetes run whose
	// configuration has kube-proxy off, ProxyVersionOnly or ProxyNoImage;
	// "" where it is on or was not read.
	ProxyOff string
	// PutOff says that the agent runs on this machine and no standby pod of it
	// was ready to take the run over: its steps go after every other
	// machine's.
	PutOff bool
	// Deleted are the UIDs of the pods the run deleted on the machine
	// because a caller picked them, the newest MaxDeleted; never given back
	// by a takeover.
	Deleted []string
}

// ManifestsStep is the last step of a Kubernetes upgrade: the bootstrap
// manifests sync, as talosctl upgrade-k8s ends.
type ManifestsStep struct {
	// State is one of ManifestsStates; Reason one of ManifestsReasons, or
	// "".
	State  State
	Reason Reason
	// Machine is the control plane whose Manifest resources were read, ""
	// before one was.
	Machine        string
	Started, Ended time.Time
}

// Report is a run as it stands: the machines in the order of the run
// (control planes, then workers, the agent's own machine last only when
// it was put off), and, once
// ended, why.
type Report struct {
	Phase    Phase
	Machines []MachineStep
	// Manifests is, for a Kubernetes upgrade, its manifests sync; nil for
	// a Talos upgrade.
	Manifests *ManifestsStep
	End       End
	// Refused is the reason a request was refused with before any
	// machine changed; also the reason of the machine it was decided on,
	// when there is one.
	Refused Reason
	// Next is, while the run is paused, the step that waits for the
	// resume; nil otherwise.
	Next *Step
	// PausedFor is, while the run is paused, why.
	PausedFor PausedFor
	// HandedOver says that the run stopped at a step's boundary, before a
	// step on the agent's own machine, so that the session of a standby
	// pod takes it over (Control.HandOver): it has no end, and its
	// machines are as the last report taken said them.
	HandedOver bool
}

// PausedFor is why a paused run paused.
type PausedFor int

const (
	PausedForNone PausedFor = iota
	// PausedForFirstWorker: after the first worker, as asked.
	PausedForFirstWorker
	// PausedForStep: after a step, in step mode.
	PausedForStep
	// PausedForDrainHeld: before Next's machine, whose drain disruption
	// budgets hold.
	PausedForDrainHeld
)

// Pauses is where a run pauses, as whoever follows the run says it.
type Pauses int

const (
	// PausesAsAsked: as the request was made, after its first worker when
	// it asks for that.
	PausesAsAsked Pauses = iota
	// PausesEachStep: after every step that ended done, before the next;
	// workers one at a time.
	PausesEachStep
	// PausesNone: never; a pause after the first worker included.
	PausesNone
)

// Part is what a step of a run changes.
type Part string

const (
	// PartMachine is one machine taken whole: a machine of a Talos
	// upgrade, and a control plane of a Kubernetes upgrade whose static
	// pods are not moved before the kubelets.
	PartMachine Part = "machine"
	// PartImages is a control plane's static pods and kube-proxy, moved
	// before any kubelet.
	PartImages Part = "controlPlaneImages"
	// PartKubelet is one machine's kubelet, with its drain and uncordon.
	PartKubelet Part = "kubelet"
	// PartManifests is a Kubernetes upgrade's last step: the bootstrap
	// manifests sync, read from the control plane the step names.
	PartManifests Part = "manifests"
)

// Step is one step of a run: the machine and what of it changes.
type Step struct {
	Machine string
	Part    Part
}

// Kind is what a request upgrades.
type Kind int

const (
	// KindTalos installs a Talos version and reboots each machine.
	KindTalos Kind = iota
	// KindKubernetes moves the image fields of the Kubernetes components
	// and the kubelet, machine by machine, in Talos's try mode (kube.go).
	KindKubernetes
)

// Request is one upgrade request, as its offer gives it.
type Request struct {
	// ID names the request; the engine keeps it only to hand a request
	// over at most once per machine and step (Control.HandOver).
	ID string
	// Kind is what the request upgrades; ToVersion is a Talos version for
	// KindTalos, a Kubernetes version for KindKubernetes.
	Kind Kind
	// ToVersion is the target: "v" and three numbers, with an optional
	// pre-release.
	ToVersion string
	// Machines, when not empty, limits the run to the machines named by
	// these addresses.
	Machines []string
	// BatchCount or BatchPercent: how many workers go at once after the
	// first; both 0 is one at a time.
	BatchCount, BatchPercent int
	// Drain cordons and drains each node before its reboot, giving up
	// after DrainTimeout.
	Drain        bool
	DrainTimeout time.Duration
	// PauseAfterFirstWorker stops after the first worker until Resume.
	PauseAfterFirstWorker bool
	// Pauses is where the run pauses when Control.Pauses is nil, and the
	// word the run begins with.
	Pauses Pauses
	// AllowTwoControlPlanes lets the run go on two control planes.
	AllowTwoControlPlanes bool
	// Last is the last report of a run another session began (a takeover):
	// the engine goes on from each machine's state. Empty for a new run.
	Last []MachineStep
	// Resumed says that the run's pause after the first worker was resumed
	// already.
	Resumed bool
	// Schematic, when not empty, is the image factory schematic every
	// chosen machine is installed from instead of its own, 64 lowercase hex
	// digits. The engine reads its content from the factory, checks that the
	// content is what the id names, and takes only a schematic of official
	// system extensions: nothing else (kernel arguments, META, an embedded
	// configuration, an overlay, a bootloader). SchematicOverride says that
	// the owner acknowledged that it changes the extensions of a machine
	// whose own schematic differs; such a machine is refused without it.
	Schematic         string
	SchematicOverride bool
	// DrainHolds says that whoever follows the run takes a pause on a held
	// drain (PausedForDrainHeld) and its picks (Control.Picks): a drain
	// disruption budgets hold is waited for before the cordon and then
	// paused on, the node given back. Without it the machine ends
	// drainBlocked.
	DrainHolds bool
	// Accepted are the names (Finding.Name) of what the target removes and
	// a person said the upgrade may go on with. What the run finds beyond
	// them refuses it before any machine. Only of a Kubernetes upgrade.
	Accepted []string
	// LeaveManifests leaves the bootstrap manifests as they are: the run
	// ends without the sync, kube-proxy's pods included. Only of a
	// Kubernetes upgrade.
	LeaveManifests bool
}

// Control is how the run is driven from outside: each must be safe to call
// from several goroutines.
type Control struct {
	// Report is given the run each time it changes. It is called under the
	// run's report lock, which orders the reports: it must be quick and must
	// not wait on the network (hand the report to a sender and return).
	Report func(Report)
	// Proceed is asked at each step's boundary, before where the run
	// pauses is read (Pauses), and again after a pause there, before the
	// machine of a control plane or the batch of workers begins: it blocks
	// until the next may begin, and an error stops the run there (the
	// machines not begun are skipped, canceled). nil asks nothing.
	Proceed func(context.Context) error
	// Resume is asked when the run pauses (after the first worker, or after
	// a step in the step mode), with the report that says so given: it
	// blocks until the run may go on (nil) or must stop (an error). nil,
	// with a run that pauses, stops the run there.
	Resume func(context.Context) error
	// Pauses is where the run pauses, as whoever follows it says it now:
	// read once at each step's boundary, after Proceed returned, and the
	// batch of workers that follows is sized on it. nil is the request's
	// word.
	Pauses func() Pauses
	// Taken is asked after a machine was reported cordoning and before its
	// node is cordoned, and after it was reported rebooting and before it
	// is asked to reboot: it blocks until a report given after the call
	// began was taken by whoever follows the run, without a stop. An
	// error, or a call-off meanwhile, and the machine is neither cordoned
	// nor rebooted: it ends installed and not rebooted (failed, for a
	// Kubernetes request). The agent's own pod ends with its
	// machine's reboot, so the next session can take the run over only
	// from a report that says rebooting. nil asks nothing.
	Taken func(context.Context) error
	// Fence, when not nil, ends when this process may change no machine
	// any more: its Lease was lost, or whoever follows the run can no
	// longer have heard of it in time. What the run otherwise takes to its
	// end whatever a call-off says (an install begun, the reboot and the
	// wait for it, the gates, the uncordon, the give-back of a cordon)
	// ends with it, and no call that changes a machine or a node begins
	// after it. The run's context must end with it too. nil never ends.
	Fence context.Context
	// Live, when not nil, is read with the fence before every call that
	// changes a machine or a node: false says that the fence's deadline has
	// passed by the clock, also before its timer cut the fence.
	Live func() bool
	// Picks are the pods callers picked to delete past their disruption
	// budgets, read when a held machine is tried again: the drain deletes
	// those on the machine's node instead of evicting them. nil for none.
	Picks func() []PodPick
	// WaitPicks are the pods callers picked while the run waits for the
	// holds of the machine at the address, since the run's last pause: read
	// at each look of that wait, before the cordon and in the drain. nil
	// for none.
	WaitPicks func(machine string) []PodPick
	// HandOver is asked at a step's boundary, before a step on the
	// agent's own machine, when a standby is ready (Config.Standby) and
	// nothing of the run is held (no step in flight, no try pending, no
	// cordon kept): it returns once a report made after the call began was
	// taken by whoever follows the run, and the run then returns handed
	// over (Report.HandedOver), changing nothing more. An error stops the
	// run there, as Proceed's does. nil never hands a run over: the own
	// machine goes last.
	HandOver func(context.Context) error
}

// Standby says whether another pod of the agent could take a run over
// now: a pod of the agent's Deployment other than its own, of the same
// template, Running and Ready, not being deleted, on another node. An
// error is a no; ErrStandbyRolling is waited out (Config.RolloutWait).
type Standby interface {
	Ready(ctx context.Context) (bool, error)
}

// Machine is a machine as Nodes is told it: its address and the host name
// it is a member by.
type Machine struct {
	Address  string
	Hostname string
}

// ErrNodeReplaced is Nodes.Uncordon's answer when the Node at the
// machine's address is not the one the run cordoned (another UID) and is
// cordoned. It is never asked again.
var ErrNodeReplaced = errors.New("upgrade: the Node at the machine's address is not the one the run cordoned")

// ErrStandbyRolling is Standby.Ready's answer while a pod of the agent of
// another template is there: the agent's Deployment rolls, and when this
// pod gives the run up or ends, that pod may take the Lease, and it may
// only observe.
var ErrStandbyRolling = errors.New("upgrade: the agent's Deployment is rolling: a pod of another template may take the run over")

// ErrDrainTimeout is Nodes.Drain's answer when the drain did not end in its
// time (a disruption budget, for one).
var ErrDrainTimeout = errors.New("upgrade: the drain did not end in its time")

// DrainWait is what a drain asks and says while it waits, each in the
// goroutine that called Drain; each may be nil.
type DrainWait struct {
	// Picks are read before each round of evictions: a pod of them (by
	// namespace, name and UID) on the node is deleted instead, past its
	// budgets, with its own grace period; a pick that is not on the node
	// is not deleted.
	Picks func() []PodPick
	// Held is called, while a budget refuses an eviction, with the pods
	// budgets refuse as the bound would name them, each time that set of
	// pods changes (nil once none is refused); a reading that fails says
	// nothing.
	Held func([]Hold)
	// Deleted is called with each pick whose deletion the API accepted.
	Deleted func(PodPick)
}

// MaxDeleted is the most deleted pods a machine's step names.
const MaxDeleted = 32

// MaxHolds is the most pods a machine's holds name.
const MaxHolds = 32

// PodPick names a pod by its namespace, name and UID: a pod a caller picked
// to delete past its disruption budgets.
type PodPick struct {
	Namespace, Name, UID string
}

// Hold is a pod whose eviction disruption budgets refuse now: names and
// counts only, nothing of either object's specification.
type Hold struct {
	Namespace, Name, UID string
	// Budgets are the names of the budgets of the pod's namespace that
	// select it; more than one refuses every eviction of the pod.
	Budgets []string
	// Of the one budget: its status.
	Allowed, CurrentHealthy, DesiredHealthy, Expected int32
	// Always: the budget holds the pod also with every pod it counts
	// healthy (its desired healthy is at least the pods it counts), or two
	// budgets select it.
	Always bool
	// The pod's controller (a ReplicaSet's Deployment, by the name a
	// Deployment gives its ReplicaSets).
	ControllerKind, ControllerName string
}

// Pin is a pod a drain cannot move: a claim of it is bound to a volume
// whose required node affinity fits its node and no other Node of the
// cluster, so that the pod made again after an eviction waits Pending until
// that node takes pods again. Names only.
type Pin struct {
	Namespace, Name, UID string
	// Claim is the pod's claim whose volume only its node can mount, the
	// first in the pod's order when several are.
	Claim string
	// The pod's controller, as Hold names it.
	ControllerKind, ControllerName string
}

// DrainHeld is Nodes.Drain's answer when disruption budgets still refused
// evictions at the drain's bound, and Nodes.Holds's reading of a node: the
// pods held, at most MaxHolds, sorted by namespace and name. It is
// ErrDrainTimeout (errors.Is). Holds may be empty when the reading after
// the bound failed: a budget held the drain, unnamed.
type DrainHeld struct {
	Holds []Hold
	// Waiting are the pods the drain evicted whose volume only the node
	// can mount (a Pin each), at most MaxHolds, sorted by namespace and
	// name; nil when none or when they could not be read.
	Waiting []Pin
}

func (h *DrainHeld) Error() string { return ErrDrainTimeout.Error() }
func (h *DrainHeld) Unwrap() error { return ErrDrainTimeout }

// APIServer reads a control plane's API server where it runs: an HTTPS
// GET of /readyz at the address the agent names the machine by, which the
// API server's certificate names, and the port of its configuration, as
// the agent's service account. The token is sent only to a certificate
// that chains to the cluster's CA and carries the API server's subject.
// Never the cluster's endpoint, a virtual IP or the kubernetes Service,
// which can reach another machine's API server.
type APIServer interface {
	// Ready is nil only when the API server answered 200. An error may
	// say its class (Class() string): refused, timeout, unreachable, tls,
	// notAPIServer, a status code; never what the server sent.
	Ready(ctx context.Context, addr string, port int) error
}

// Nodes is what the engine does to the Kubernetes nodes of the machines:
// cordon, drain by eviction, uncordon, and read whether a node is Ready.
// Its errors are classes; their text never leaves the engine.
type Nodes interface {
	// Cordon marks the node unschedulable; already says that it was so
	// before, and the engine then leaves it so after the upgrade. uid is
	// the UID of the Node it marked, or found marked: the form Kubernetes
	// gives it, never empty without an error.
	Cordon(ctx context.Context, m Machine) (already bool, uid string, err error)
	// Drain evicts the node's pods, respecting their disruption budgets,
	// for at most timeout: ErrDrainTimeout when it did not end in it, a
	// *DrainHeld that names the pods when budgets still refused evictions.
	// w is what the drain asks and says while it waits.
	Drain(ctx context.Context, m Machine, timeout time.Duration, w DrainWait) error
	// Holds reads the pods of the machine's node, those a drain would
	// evict, that disruption budgets would refuse now, as the Eviction API
	// decides: none, or a *DrainHeld's list. It changes nothing.
	Holds(ctx context.Context, m Machine) ([]Hold, error)
	// Uncordon makes the node schedulable again, only when the Node at the
	// machine's address has the UID uid: ErrNodeReplaced when it has
	// another and is cordoned, nil when it has another and is schedulable;
	// nothing is changed in either case.
	Uncordon(ctx context.Context, m Machine, uid string) error
	Ready(ctx context.Context, m Machine) (bool, error)
	// ControlPlane says whether the machine's Node (the one Node whose
	// InternalIP is the machine's address) carries the label
	// node-role.kubernetes.io/control-plane, which a kubelet cannot set on
	// itself (NodeRestriction): the gates send the agent's token to no
	// other machine's API server port.
	ControlPlane(ctx context.Context, m Machine) (bool, error)
	// Alone says whether the machine's node is the cluster's only node
	// that is Ready and not cordoned: a drain would have nowhere to send
	// its pods.
	Alone(ctx context.Context, m Machine) (bool, error)
	// Kubelet reads the machine's Node as its kubelet last said it: its
	// kubeletVersion, whether Ready is true, and the Ready condition's
	// last heartbeat.
	Kubelet(ctx context.Context, m Machine) (KubeletState, error)
}

// KubeletState is a Node's kubelet, as Kubernetes holds it.
type KubeletState struct {
	Version   string
	Ready     bool
	Heartbeat time.Time
}

// Source is where a machine's installer comes from: its schematic, the
// factory that made it ("" when the machine does not say), its platform,
// and whether it boots with secure boot. NoSchematic says that the
// machine was read to have no schematic, and then Extensions is the
// number of its system extensions; the zero value says neither, and a
// machine without a schematic is then refused.
type Source struct {
	Schematic   string
	Factory     string
	Platform    string
	SecureBoot  bool
	NoSchematic bool
	Extensions  int
	// Arch is the machine's own architecture as its Talos says it
	// (Version.Arch), "" when not read: a machine with no schematic and no
	// extension is taken as installed from Talos's own installer only on
	// amd64.
	Arch string
}

// Talos is what the engine asks of the Talos API: reads, and three calls
// that change a machine (Pull, Install, Reboot).
type Talos interface {
	Members(ctx context.Context) ([]observe.Member, error)
	NodeIP(ctx context.Context, node string) ([]netip.Addr, error)
	Version(ctx context.Context, node string) (observe.Version, error)
	MachineStatus(ctx context.Context, node string) (observe.MachineStatus, error)
	Services(ctx context.Context, node string) ([]observe.Service, error)
	EtcdMembers(ctx context.Context, node string) ([]observe.EtcdMember, error)
	// EtcdMemberHealthy asks a control plane's etcd member, now, for its
	// status and the cluster's alarms: no error, a leader, no alarm, not
	// a learner.
	EtcdMemberHealthy(ctx context.Context, node string) (bool, error)
	StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error)
	// APIServerPort is the port the machine's configuration gives its API
	// server (Talos's default, 6443, when it gives none).
	APIServerPort(ctx context.Context, node string) (int, error)
	// KubeletImage is the image of the machine's kubelet.
	KubeletImage(ctx context.Context, node string) (string, error)
	// Source reads where the machine's installer comes from; tag is the
	// version the machine runs, which decides where Talos keeps it.
	Source(ctx context.Context, node, tag string) (Source, error)
	// Volumes are the machine's volume configurations and statuses, as its
	// Talos keeps them.
	Volumes(ctx context.Context, node string) ([]*block.VolumeConfig, []*block.VolumeStatus, error)
	// BootID is the machine's boot ID, new at every boot.
	BootID(ctx context.Context, node string) (string, error)
	// BootTime is when the machine booted, by its own clock, to the
	// second.
	BootTime(ctx context.Context, node string) (time.Time, error)
	// Pull has Talos pull the image ref into its system containerd, or,
	// with cri, into the containerd namespace of the CRI, where the
	// kubelet's pods find their images.
	Pull(ctx context.Context, node, ref string, cri bool) error
	// Install has Talos install the image ref, already pulled, without a
	// reboot: ErrInstall when the installer ended with a code that is not
	// 0, ErrInstallLost when its end was not heard.
	Install(ctx context.Context, node, ref string) error
	// Reboot asks the machine to reboot: ErrRebootRefused when Talos
	// answered and did not take the call, so the machine does not reboot
	// for it; any other error is an answer not heard, after which the
	// machine may reboot or not.
	Reboot(ctx context.Context, node string) error
	Close() error
}

// Errors of Talos.Install and Talos.Reboot: classes, without Talos's text.
var (
	ErrInstall       = errors.New("upgrade: the installer ended with a failure")
	ErrInstallLost   = errors.New("upgrade: the installer's end was not heard")
	ErrRebootRefused = errors.New("upgrade: Talos refused the reboot")
	ErrRebootLost    = errors.New("upgrade: the answer to the reboot was not heard")
)

// Registry reads installer images and their signatures.
type Registry interface {
	// Resolve is the digest of repo:tag ("sha256:<64 hex>"):
	// ErrRegistryUnreachable, ErrNotFound.
	Resolve(ctx context.Context, repo, tag string) (string, error)
	// Bundles are up to n signature bundles of repo@digest, newest first:
	// ErrRegistryUnreachable, ErrNoSignature.
	Bundles(ctx context.Context, repo, digest string, n int) ([][]byte, error)
	// Schematic is the factory's text of the schematic id, at most
	// MaxSchematic bytes: ErrRegistryUnreachable, ErrNotFound,
	// ErrSchematicTooLarge. What the text says is the engine's to check.
	Schematic(ctx context.Context, id string) ([]byte, error)
}

// Errors of Registry.
var (
	ErrRegistryUnreachable = errors.New("upgrade: the registry could not be read")
	ErrNotFound            = errors.New("upgrade: the registry has no such image")
	ErrNoSignature         = errors.New("upgrade: the registry lists no signature of the image")
	ErrSchematicTooLarge   = errors.New("upgrade: the factory's schematic is larger than its bound")
)

// Verifier checks a bundle as the image factory's signature of a digest
// of the installer image ("<platform>-installer/<schematic>"): "" or one
// word of the signature package's installer refusals.
type Verifier interface {
	Check(bundle []byte, digest, image string) string
}

// Config is what an Engine needs.
type Config struct {
	// ContainerForm says that the agent is a container Talos runs on a
	// control plane. False, the zero, is an agent in a Kubernetes
	// Deployment, which never takes its cluster to the line of the other
	// form or later (formMoves), whatever the hub sent.
	ContainerForm bool

	Open     func(ctx context.Context) (Talos, error)
	Nodes    Nodes
	Registry Registry
	Verifier Verifier
	// APIAnswers is one authenticated request to the Kubernetes API as the
	// agent's own account: a gate.
	APIAnswers func(ctx context.Context) error
	// Own is the address of the machine the agent's pod runs on (its node
	// IP, as the pod's status gives it).
	Own string
	// Standby, when not nil, is asked before a step on the agent's own
	// machine whether the run can be handed over (Control.HandOver); nil
	// is never: the own machine is put off and goes last.
	Standby Standby
	Log     *slog.Logger
	// OpenConfigs and Images are what a Kubernetes upgrade changes a
	// machine's configuration with (kube.go); a request of that kind is
	// refused without them. A Talos upgrade reads the configurations with
	// OpenConfigs, for the installer's check of them
	// (installerconfig.go), and is refused without it.
	OpenConfigs func(ctx context.Context) (Configs, error)
	Images      Images
	// Manifests runs a Kubernetes upgrade's pre-checks and its last step,
	// the bootstrap manifests sync (msync.go); a request of that kind is
	// refused without it.
	Manifests Manifests
	// KubeImages checks the signature of each image a Kubernetes upgrade
	// sets, before any machine changes (kubeimages.go); a request of that
	// kind is refused without it.
	KubeImages ImageChecker
	// APIServer asks a control plane's API server, at the machine's own
	// address and port, whether it is ready: the gates' read of it
	// (gates.go).
	APIServer APIServer

	// Seams for tests; zero means the defaults.
	Now           func() time.Time
	Sleep         func(ctx context.Context, d time.Duration) error
	ReadTimeout   time.Duration // one read
	ReadyzTimeout time.Duration // one read of an API server's /readyz, inside ReadTimeout
	FetchTimeout  time.Duration // one read of the registry
	PullTimeout   time.Duration // one pull
	InstallTime   time.Duration // one install
	BootWait      time.Duration // from the reboot to a new boot ID and the version read
	GateWait      time.Duration // from the version read to the gates passed
	Settle        time.Duration // how long a check before a change may take to pass (run.checkSettled)
	Poll          time.Duration // between two reads while waiting
	HoldPoll      time.Duration // between two reads of the budgets that hold a node's pods before its cordon
	RolloutWait   time.Duration // for the agent's Deployment to finish rolling, before steps on the agent's own machine, in one run
	Stable        int           // gates passed this many reads in a row
	MaxMachines   int
	MaxBundles    int // signature bundles read of one installer
	UncordonTries int
	// A Kubernetes upgrade's tries: the window of a change on a control
	// plane, of a kubelet change on a worker, of the kube-proxy field; the
	// margin a confirmation keeps before the window's end; how long after
	// the window the engine waits to see the rollback; one apply's bound.
	ControlPlaneWindow time.Duration
	WorkerWindow       time.Duration
	ProxyWindow        time.Duration
	Margin             time.Duration
	RollbackWait       time.Duration
	ApplyTimeout       time.Duration
	// ReadRetry is how long a read of a machine's configuration that
	// fails is tried again before the machine ends configUnread: a drain
	// of a control plane can take the cluster's DNS, through which the
	// agent reaches Talos, away for seconds.
	ReadRetry   time.Duration
	LockRetries int
	LockBackoff time.Duration
	// SyncTimeout bounds one manifests sync: the apply with its retries,
	// the prune and the wait for the objects to be ready; SyncPerNode is
	// added for every member of the cluster, since kube-proxy and flannel
	// roll their pods one node at a time.
	SyncTimeout time.Duration
	SyncPerNode time.Duration
}

// The defaults.
const (
	DefaultReadTimeout = 10 * time.Second
	// A control plane's API server answers /readyz within milliseconds,
	// and refuses the connection at once while it is down (the same
	// bound as the apply engine's gates).
	DefaultReadyzTimeout = apigate.DefaultTimeout
	DefaultFetchTimeout  = 30 * time.Second
	DefaultPullTimeout   = 10 * time.Minute
	DefaultInstallTime   = 15 * time.Minute
	DefaultBootWait      = 20 * time.Minute
	DefaultGateWait      = 15 * time.Minute
	DefaultSettle        = 80 * time.Second // the apply engine's
	DefaultPoll          = 5 * time.Second
	DefaultHoldPoll      = 15 * time.Second
	// Two pods, one after the other, each ready for minReadySeconds (30 s),
	// and the pull of an image that is not on the node.
	DefaultRolloutWait   = 3 * time.Minute
	DefaultStable        = 3
	DefaultMaxMachines   = 256
	DefaultMaxBundles    = 4
	DefaultUncordonTries = 5
	// A Kubernetes upgrade's tries. A change on a control plane can take
	// the Kubernetes API away for minutes (a single API server restarts):
	// the agent may lose its Lease, and the session that takes the run over
	// must still find the try pending to confirm it.
	DefaultControlPlaneWindow = 10 * time.Minute
	DefaultWorkerWindow       = 5 * time.Minute
	DefaultProxyWindow        = 150 * time.Second
	DefaultMargin             = 60 * time.Second
	DefaultRollbackWait       = 90 * time.Second
	DefaultApplyTimeout       = 30 * time.Second
	DefaultReadRetry          = 60 * time.Second
	DefaultLockRetries        = 3
	DefaultLockBackoff        = 2 * time.Second
	// The apply retries for up to three minutes and the wait for the
	// objects is bounded by five, as talosctl upgrade-k8s does.
	DefaultSyncTimeout = 10 * time.Minute
	// The readiness wait of the sync grows by 15 seconds a node (msync);
	// its bound grows as much.
	DefaultSyncPerNode = 15 * time.Second
	// MaxBatch is the most workers of one batch.
	MaxBatch = 50
)

// Engine runs upgrade requests, one at a time.
type Engine struct {
	cfg     Config
	running chan struct{}
	// tries are the Kubernetes changes this process tried and has not seen
	// kept or taken back, by machine: a session that takes a run over in
	// the same process (the Lease lost while the API server restarted)
	// confirms its own try from them (kube.go). Held in memory only.
	triesMu sync.Mutex
	tries   map[string]*tried
	// apiSaid is the last class the log said of each control plane's API
	// server, by address, so that a gate read every few seconds logs a
	// change, not every read.
	apiSaid apigate.Said
	// handed are the steps on its own machine at which this process handed
	// a request over, by request, machine and part: a request taken back at
	// the same step goes on as without a standby, so that two pods never
	// hand one step to each other for ever. Held in memory only.
	handedMu sync.Mutex
	handed   map[string]bool
}

// New checks cfg and fills its defaults.
func New(cfg Config) (*Engine, error) {
	if cfg.Open == nil || cfg.Nodes == nil || cfg.Registry == nil || cfg.Verifier == nil || cfg.APIAnswers == nil || cfg.APIServer == nil || cfg.Log == nil {
		return nil, errors.New("upgrade: an engine needs the Talos API, the nodes, the registry, the verifier, the Kubernetes API's answer, the API servers' read and a log")
	}
	if a, err := netip.ParseAddr(cfg.Own); err != nil || a.Zone() != "" || a.String() != cfg.Own {
		return nil, errors.New("upgrade: an engine needs the address of its own machine")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.ReadTimeout, DefaultReadTimeout)
	def(&cfg.ReadyzTimeout, DefaultReadyzTimeout)
	def(&cfg.FetchTimeout, DefaultFetchTimeout)
	def(&cfg.PullTimeout, DefaultPullTimeout)
	def(&cfg.InstallTime, DefaultInstallTime)
	def(&cfg.BootWait, DefaultBootWait)
	def(&cfg.GateWait, DefaultGateWait)
	def(&cfg.Settle, DefaultSettle)
	def(&cfg.Poll, DefaultPoll)
	def(&cfg.HoldPoll, DefaultHoldPoll)
	def(&cfg.RolloutWait, DefaultRolloutWait)
	if cfg.Stable <= 0 {
		cfg.Stable = DefaultStable
	}
	if cfg.MaxMachines <= 0 {
		cfg.MaxMachines = DefaultMaxMachines
	}
	if cfg.MaxBundles <= 0 {
		cfg.MaxBundles = DefaultMaxBundles
	}
	if cfg.UncordonTries <= 0 {
		cfg.UncordonTries = DefaultUncordonTries
	}
	def(&cfg.ControlPlaneWindow, DefaultControlPlaneWindow)
	def(&cfg.WorkerWindow, DefaultWorkerWindow)
	def(&cfg.ProxyWindow, DefaultProxyWindow)
	def(&cfg.Margin, DefaultMargin)
	def(&cfg.RollbackWait, DefaultRollbackWait)
	def(&cfg.ApplyTimeout, DefaultApplyTimeout)
	def(&cfg.ReadRetry, DefaultReadRetry)
	def(&cfg.LockBackoff, DefaultLockBackoff)
	def(&cfg.SyncTimeout, DefaultSyncTimeout)
	def(&cfg.SyncPerNode, DefaultSyncPerNode)
	if cfg.LockRetries <= 0 {
		cfg.LockRetries = DefaultLockRetries
	}
	return &Engine{cfg: cfg, running: make(chan struct{}, 1), tries: map[string]*tried{}, handed: map[string]bool{}}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// targetForm is the form of a target version, as the link takes it.
var targetForm = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// releaseForm is the form of a version the hub takes as a machine's
// from-version: "v" and three numbers of at most three digits, with an
// optional pre-release alpha.N, beta.N or rc.N. A machine on any other
// build (a -dirty one, a build after a tag) is reported without one.
var releaseForm = regexp.MustCompile(`^v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,2}))?$`)

// reportedVersion is a version as a report carries it.
func reportedVersion(tag string) string {
	if releaseForm.MatchString(tag) {
		return tag
	}
	return ""
}

// valid holds a request to its form: the link's bounds, checked again here.
func (r Request) valid() bool {
	switch {
	case len(r.ToVersion) > 64 || !targetForm.MatchString(r.ToVersion),
		r.BatchCount != 0 && r.BatchPercent != 0,
		r.BatchCount < 0 || r.BatchCount > MaxBatch || r.BatchPercent < 0 || r.BatchPercent > MaxBatch,
		r.Drain && (r.DrainTimeout < time.Minute || r.DrainTimeout > time.Hour),
		len(r.Machines) > 256, len(r.Last) > 256,
		r.Schematic != "" && !schematicForm.MatchString(r.Schematic), r.Schematic == "" && r.SchematicOverride,
		r.Kind != KindTalos && r.Kind != KindKubernetes,
		r.Kind == KindKubernetes && r.Schematic != "",
		r.Kind != KindKubernetes && (len(r.Accepted) > 0 || r.LeaveManifests), !acceptedValid(r.Accepted),
		r.Pauses != PausesAsAsked && r.Pauses != PausesEachStep && r.Pauses != PausesNone:
		return false
	}
	seen := map[string]bool{}
	for _, m := range r.Machines {
		if seen[m] {
			return false
		}
		seen[m] = true
	}
	for _, s := range r.Last {
		a, err := netip.ParseAddr(s.Machine)
		switch {
		case err != nil || a.Zone() != "" || a.String() != s.Machine,
			!slices.Contains(States, s.State), s.Reason != "" && !slices.Contains(Reasons, s.Reason),
			s.FromVersion != "" && !releaseForm.MatchString(s.FromVersion),
			s.InstalledDigest != "" && !digestForm.MatchString(s.InstalledDigest),
			// A machine reported rebooting is judged by a boot after its
			// step began: the step must say when it began.
			(s.State == Rebooting || s.State == Checking) && s.Started.IsZero():
			return false
		}
	}
	return true
}

// batchSize is the number of workers of a batch after the first, of a run
// of n chosen workers.
func (r Request) batchSize(n int) int {
	size := 1
	switch {
	case r.BatchCount > 0:
		size = r.BatchCount
	case r.BatchPercent > 0:
		size = (r.BatchPercent*n + 99) / 100
	}
	return max(1, min(size, MaxBatch))
}
