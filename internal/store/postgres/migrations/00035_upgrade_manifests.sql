-- +goose Up

-- A Kubernetes upgrade request ends with the sync of the cluster's
-- bootstrap manifests, run by the agent once every machine is done.
--
-- manifests: JSON {state, reason?, machine?, startedAt?, endedAt?}: the
-- sync step of a request of kind kubernetes as its agent last reported it
-- (state and reason words of closed lists, the address of the control
-- plane it read the manifests from, times in microseconds); NULL for a
-- request of kind talos, or before the agent reported the step. Nothing of
-- a manifest is kept.
--
-- reason gains manifestsSyncFailed: every machine was done and the sync
-- did not end done. next_part gains manifests: a pause in steps before the
-- sync.
--
ALTER TABLE upgrade_requests DROP CONSTRAINT upgrade_requests_reason_check;
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_reason_check CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused', 'notTaken', 'manifestsSyncFailed'));
ALTER TABLE upgrade_requests DROP CONSTRAINT upgrade_requests_next_part_check;
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_next_part_check CHECK (next_part IS NULL OR next_part IN ('machine', 'controlPlaneImages', 'kubelet', 'manifests'));
ALTER TABLE upgrade_requests ADD COLUMN manifests TEXT;
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, whether it runs in steps or without pauses and the step a pause waits before, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned, and for a Kubernetes request the step that syncs the bootstrap manifests: its state, a reason word, the address of the control plane it read them from and its times; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
