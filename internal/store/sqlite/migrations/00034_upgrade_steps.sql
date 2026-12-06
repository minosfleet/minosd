-- +goose Up

-- Step mode for upgrade requests: the agent pauses after each step and a
-- resume lets exactly one next step run.
--
-- pause_after_each_step: the request runs in step mode, as it was made or
-- since a caller paused it; a run without pauses clears it.
--
-- without_pauses: a caller ran the rest without pauses: the agent pauses no
-- more, after the first worker included, until a caller pauses it again.
--
-- next_machine, next_part: the step a paused request waits before, as the
-- agent named it in its paused report (the address of one of the
-- request's machines, and machine, controlPlaneImages or kubelet); NULL
-- when the agent named none. The hub names it in the resume, so that a
-- resume given for an earlier pause never lets a later step run.
--
-- clusters.agent_upgrade_steps_epoch: the session epoch in whose Hello the
-- agent said, with upgrade_requests, that it runs upgrades in steps; 0 for
-- none. The hub takes a request in step mode, a pause or a run without
-- pauses, and offers a request in step mode, only while it is the epoch of
-- the cluster's session.
ALTER TABLE upgrade_requests ADD COLUMN pause_after_each_step BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN without_pauses BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN next_machine TEXT CHECK (next_machine IS NULL OR (typeof(next_machine) = 'text' AND length(CAST(next_machine AS BLOB)) BETWEEN 1 AND 64));
ALTER TABLE upgrade_requests ADD COLUMN next_part TEXT CHECK (next_part IS NULL OR next_part IN ('machine', 'controlPlaneImages', 'kubelet'));
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, whether it runs in steps or without pauses and the step a pause waits before, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, and per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
ALTER TABLE clusters ADD COLUMN agent_upgrade_steps_epoch INTEGER NOT NULL DEFAULT 0;
