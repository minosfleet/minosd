-- +goose Up

-- A drain disruption budgets hold pauses an upgrade request on that machine
-- with the pods named, instead of ending it drainBlocked, and a caller may
-- pick pods of those holds to delete past their budgets when the machine is
-- tried again.
--
-- paused_for: why a paused request paused, as its agent said: firstWorker,
-- step or drainHeld; NULL when not paused or not said. The holds of a
-- machine are kept in machines (holds: namespace, name, UID, budget names
-- and counts, the controller's kind and name; never a specification).
--
-- pod_deletions: JSON [{machine, namespace, pod, podUid, byKind, byId?,
-- at}]: every pod a caller picked to delete, with who and when; offered
-- again to a session that takes the request over, for machines not done.
-- NULL for none.
--
-- resume_picks: JSON [{namespace, pod, podUid}]: the picks of the resume
-- the agent has not yet said it took; NULL for none.
--
-- clusters.agent_upgrade_drain_holds_epoch: the session epoch in whose
-- Hello the agent said, with upgrade_steps, that a held drain pauses its
-- run and that it deletes picked pods; 0 for none.
ALTER TABLE upgrade_requests ADD COLUMN paused_for TEXT CHECK (paused_for IS NULL OR paused_for IN ('firstWorker', 'step', 'drainHeld'));
ALTER TABLE upgrade_requests ADD COLUMN pod_deletions TEXT;
ALTER TABLE upgrade_requests ADD COLUMN resume_picks TEXT;
ALTER TABLE clusters ADD COLUMN agent_upgrade_drain_holds_epoch INTEGER NOT NULL DEFAULT 0;
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, whether it runs in steps or without pauses and the step a pause waits before and why it paused, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed, the UID of the Kubernetes Node it cordoned and the pods disruption budgets hold on its node (namespace, name, UID, the budgets'' names and counts, the pod''s controller kind and name), for a Kubernetes request the step that syncs the bootstrap manifests: its state, a reason word, the address of the control plane it read them from and its times, the session number of the agent that handed the request over at a step''s boundary, and the pods callers picked to delete past their budgets (namespace, name, UID, machine, who and when); versions, schematics, digests, UIDs and object names are public to those who may read the cluster' WHERE name = 'upgrade_requests';
