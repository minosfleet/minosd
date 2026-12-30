package upgrade

import (
	"regexp"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// The words the engine reports are of the contract's lists: every state a
// machine state of the API, every end a reason of an upgrade request, and
// every reason one word of the link's form, each once.
func TestTheWordsAreTheContracts(t *testing.T) {
	for _, s := range States {
		if !server.MachineUpgradeState(s).Valid() {
			t.Errorf("the state %q is not the contract's", s)
		}
	}
	if len(States) != 21 {
		t.Errorf("%d states, the contract has 21", len(States))
	}
	for _, e := range []End{EndMachineFailed, EndRolledBack, EndDrainBlocked, EndGateFailed, EndPathRefused, EndSignatureRefused, EndRefused, EndCanceled} {
		if !server.UpgradeRequestReason(e).Valid() {
			t.Errorf("the end %q is not the contract's", e)
		}
	}
	word := regexp.MustCompile(`^[A-Za-z]{1,32}$`)
	seen := map[Reason]bool{}
	for _, r := range Reasons {
		if !word.MatchString(string(r)) || seen[r] {
			t.Errorf("the reason %q is not a word of the link's form, or is listed twice", r)
		}
		seen[r] = true
	}
}

// Every reason has an end; the refusals before any change are the three
// refusals of the contract.
func TestEveryReasonHasItsEnd(t *testing.T) {
	before := []Reason{ReasonBusy, ReasonUnreachable, ReasonMembers, ReasonTooMany, ReasonChosenGone, ReasonOwnUnknown, ReasonTwoCPs,
		ReasonBadRequest, ReasonVersionUnknown, ReasonNotNewer, ReasonPath, ReasonTalosTooOld, ReasonK8sUnknown, ReasonK8sNotSupported,
		ReasonSchematic, ReasonExtensionsNoSchematic, ReasonSchematicNotAck, ReasonNotExtensionsOnly, ReasonOwnNotExtensionsOnly, ReasonStockArch, ReasonKernelArgs, ReasonInstallerRefuses, ReasonVolumesNotReady, ReasonFormMove, ReasonNotFactory, ReasonSecureBoot, ReasonPlatform, ReasonRegistry, ReasonNoInstaller,
		ReasonSigMissing, ReasonSigInvalid, ReasonSigner, ReasonOtherDigest, ReasonNotSignature, ReasonOtherInstaller, ReasonRights,
		ReasonCPsFirst, ReasonConfigUnread, ReasonImageNotSet, ReasonImagePinned, ReasonImageNotBuilt, ReasonTryPending,
		ReasonRemovedFlags, ReasonRemovedKubeletFlags, ReasonRemovedAPIs, ReasonPreCheckUnread, ReasonManifestsOutside, ReasonManifestsUnread, ReasonManifestsDiffer,
		ReasonImageRepository, ReasonImageNotFound, ReasonImageRegistry, ReasonImageSigMissing, ReasonImageSigInvalid, ReasonImageSigner, ReasonImageOtherDigest}
	for _, r := range Reasons {
		if got := endOf(r).refusal(); got != slices.Contains(before, r) {
			t.Errorf("%q: a refusal %v", r, got)
		}
	}
}
