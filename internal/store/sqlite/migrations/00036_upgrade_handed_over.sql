-- +goose Up

-- An agent that gives up its Lease before a step on the machine it runs
-- on, so that a standby pod takes the upgrade request over, names the
-- request in its HandOver.
--
-- handed_over_epoch: the session number of the agent that handed the
-- request over at a step's boundary (no step in flight, its last report
-- taken). While it equals sent_epoch, the next session is given the
-- request at once instead of after it went quiet. NULL for none.
ALTER TABLE upgrade_requests ADD COLUMN handed_over_epoch INTEGER CHECK (handed_over_epoch IS NULL OR handed_over_epoch > 0);
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, whether it runs in steps or without pauses and the step a pause waits before, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned, for a Kubernetes request the step that syncs the bootstrap manifests: its state, a reason word, the address of the control plane it read them from and its times, and the session number of the agent that handed the request over at a step''s boundary; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
