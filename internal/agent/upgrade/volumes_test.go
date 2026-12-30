package upgrade

import (
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/resources/block"
)

// The volumes the CRI of Talos 1.15 waits for, by its rule
// (pendingVolumes, pcr_status.go of v1.15.0): STATE and EPHEMERAL until
// ready, and another volume only when a TPM key encrypts it and it has no
// status or a phase still to come (waiting, failed, located, provisioned,
// prepared); ready, missing and closed hold nothing.
func TestTheVolumesTalos115WaitsFor(t *testing.T) {
	ready := []*block.VolumeStatus{volumeStatus("STATE", block.VolumePhaseReady), volumeStatus("EPHEMERAL", block.VolumePhaseReady)}
	with := func(more ...*block.VolumeStatus) []*block.VolumeStatus {
		return append(append([]*block.VolumeStatus{}, ready...), more...)
	}
	tpm, static := block.EncryptionKeyTPM, block.EncryptionKeyStatic
	syncing := volumeStatus("EPHEMERAL", block.VolumePhaseReady)
	syncing.TypedSpec().EncryptionKeySyncPending = true
	for _, tc := range []struct {
		name     string
		configs  []*block.VolumeConfig
		statuses []*block.VolumeStatus
		want     int
	}{
		{"STATE and EPHEMERAL ready", nil, ready, 0},
		{"no status at all", nil, nil, 2},
		{"EPHEMERAL waiting", nil, []*block.VolumeStatus{ready[0], volumeStatus("EPHEMERAL", block.VolumePhaseWaiting)}, 1},
		{"EPHEMERAL's keys syncing", nil, []*block.VolumeStatus{ready[0], syncing}, 1},
		{"a TPM volume failed", []*block.VolumeConfig{volumeConfig("u-data", tpm)}, with(volumeStatus("u-data", block.VolumePhaseFailed)), 1},
		{"a TPM volume without a status", []*block.VolumeConfig{volumeConfig("u-data", static, tpm)}, ready, 1},
		{"a TPM volume located", []*block.VolumeConfig{volumeConfig("u-data", tpm)}, with(volumeStatus("u-data", block.VolumePhaseLocated)), 1},
		{"a TPM volume ready", []*block.VolumeConfig{volumeConfig("u-data", tpm)}, with(volumeStatus("u-data", block.VolumePhaseReady)), 0},
		{"a TPM volume missing", []*block.VolumeConfig{volumeConfig("u-data", tpm)}, with(volumeStatus("u-data", block.VolumePhaseMissing)), 0},
		{"a TPM volume closed", []*block.VolumeConfig{volumeConfig("u-data", tpm)}, with(volumeStatus("u-data", block.VolumePhaseClosed)), 0},
		{"a static-key volume failed", []*block.VolumeConfig{volumeConfig("u-data", static)}, with(volumeStatus("u-data", block.VolumePhaseFailed)), 0},
		{"a plain volume without a status", []*block.VolumeConfig{volumeConfig("u-data")}, ready, 0},
		{"two TPM volumes failed", []*block.VolumeConfig{volumeConfig("u-a", tpm), volumeConfig("u-b", tpm)},
			with(volumeStatus("u-a", block.VolumePhaseFailed), volumeStatus("u-b", block.VolumePhaseWaiting)), 2},
		{"STATE encrypted with a TPM key, ready", []*block.VolumeConfig{volumeConfig("STATE", tpm)}, ready, 0},
	} {
		if got := volumesPending(tc.configs, tc.statuses); got != tc.want {
			t.Errorf("%s: %d pending, want %d", tc.name, got, tc.want)
		}
	}
}

// A machine with a volume Talos 1.15 would wait for refuses an upgrade to
// any 1.15 patch before any machine changes, wherever it stands in the
// order; one in a container, where Talos does not wait, and an upgrade
// within 1.14 do not ask. Every row is of 1.15, so the agent of the rows is
// one Talos runs: one in a Deployment never takes a cluster to 1.15. The
// run within 1.14 is of an agent in a Deployment.
func TestAVolumeNeverReadyStopsAnUpgradeTo115First(t *testing.T) {
	failed := func(m *fm) {
		m.volumesSet = true
		m.volumes = []*block.VolumeConfig{volumeConfig("u-data", block.EncryptionKeyTPM)}
		m.volumeStatuses = []*block.VolumeStatus{volumeStatus("STATE", block.VolumePhaseReady), volumeStatus("EPHEMERAL", block.VolumePhaseReady), volumeStatus("u-data", block.VolumePhaseFailed)}
	}
	for _, tc := range []struct {
		name string
		edit func(m *fm)
		to   string
		end  End
		why  Reason
	}{
		{"a TPM volume failed", failed, "v1.15.1", EndRefused, ReasonVolumesNotReady},
		{"the volumes not read", func(m *fm) { m.volumesFail = true }, "v1.15.1", EndRefused, ReasonUnreachable},
		// Passed: the plan goes on to the installer, which the fake
		// registry has of the tests' target alone.
		{"in a container", func(m *fm) { failed(m); m.mode = "container" }, "v1.15.1", EndRefused, ReasonNoInstaller},
		{"all ready", nil, "v1.15.1", EndRefused, ReasonNoInstaller},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openEveryLine(t)
			c := newCluster(3, 2)
			if tc.edit != nil {
				tc.edit(c.m("10.0.1.11"))
			}
			r := req()
			r.ToVersion = tc.to
			refused(t, c, r, "10.0.0.10", tc.end, tc.why, containerForm)
		})
	}
	// Within 1.14 the volumes are not asked: the upgrade runs.
	c := newCluster(3, 2)
	failed(c.m("10.0.1.11"))
	c.m("10.0.1.11").volumesFail = true
	if rep := engine(t, c, "10.0.0.10").Run(t.Context(), req(), Control{}); rep.End != "" || states(rep)["10.0.1.11"] != "done/" {
		t.Errorf("to %s: ended %q (%q): %v", target, rep.End, rep.Refused, states(rep))
	}
}
