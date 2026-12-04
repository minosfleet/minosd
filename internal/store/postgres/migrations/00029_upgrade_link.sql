-- +goose Up

-- Upgrade requests over the agent link.
--
-- One reason joins the closed list: notTaken (the agent did not take the
-- request: it stayed pending for thirty minutes, or the agent said in a
-- new session that it no longer runs upgrade requests).
--
-- resume_asked: a caller resumed the paused request and the agent has not
-- yet said that it went on; while it is true, the reply of the agent's poll
-- carries the resume.
--
-- agent_ended: the agent reported the end of the run. A request the hub
-- ended without the agent (agentLost, a cancel before the agent took it)
-- keeps what the agent says of its machines until then.
--
-- cancel_at: when a caller asked to cancel the request; a canceled request
-- the agent keeps running ends agentLost past the bound counted from it.
--
-- clusters.agent_upgrades_epoch: the session epoch in whose Hello the
-- cluster's agent said that it runs upgrade requests, as
-- agent_batches_epoch is for batches; 0 for none. The hub takes the word
-- only while it is the epoch of the cluster's session.
ALTER TABLE upgrade_requests ADD COLUMN resume_asked BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN agent_ended BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN cancel_at BIGINT;
ALTER TABLE upgrade_requests DROP CONSTRAINT upgrade_requests_reason_check;
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_reason_check CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused', 'notTaken'));
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, states and reasons from closed lists, and per machine its address, role, state, a reason word, the version it ran and the digest of the installer it installed; versions and digests are public' WHERE name = 'upgrade_requests';
ALTER TABLE clusters ADD COLUMN agent_upgrades_epoch BIGINT NOT NULL DEFAULT 0;
