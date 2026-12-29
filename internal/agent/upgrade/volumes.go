package upgrade

import (
	"slices"

	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
)

// From Talos 1.15 the CRI of a machine that does not run in a container
// starts only once the TPM's PCR may be locked, and that waits for its
// volumes (pendingVolumes in
// internal/app/machined/pkg/controllers/hardware/pcr_status.go of
// siderolabs/talos v1.15.0): STATE and EPHEMERAL ready, with no key sync
// pending, and every other volume encrypted with a TPM key either without a
// status or of a phase that is still to come. Such a volume never ready
// keeps the kubelet from starting after the upgrade, so the plan refuses
// the machine before any machine changes. A volume that is not encrypted
// with a TPM key, or that is missing or closed, holds nothing.

// requiredVolumes are the volumes Talos 1.15 always waits for.
var requiredVolumes = []string{constants.StatePartitionLabel, constants.EphemeralPartitionLabel}

// volumesPending counts the volumes of a machine the CRI of Talos 1.15
// would wait for, by Talos's own rule over the machine's volume
// configurations and statuses.
func volumesPending(configs []*block.VolumeConfig, statuses []*block.VolumeStatus) int {
	byID := make(map[string]*block.VolumeStatus, len(statuses))
	for _, s := range statuses {
		byID[s.Metadata().ID()] = s
	}
	n := 0
	for _, id := range requiredVolumes {
		if s := byID[id]; s == nil || !s.TypedSpec().IsReady() || s.TypedSpec().EncryptionKeySyncPending {
			n++
		}
	}
	for _, c := range configs {
		id := c.Metadata().ID()
		if !c.TypedSpec().UsesTPMKey() || slices.Contains(requiredVolumes, id) {
			continue
		}
		if s := byID[id]; s == nil || s.TypedSpec().IsPending() {
			n++
		}
	}
	return n
}
