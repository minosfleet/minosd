-- +goose Up

-- An apply request of the whole form made after a config import: the
-- import it named (config_import_id), and JSON, an object from each
-- machine's address to the agent's keyed digest of that import's read of
-- it (bound_reads). The agent reads the machine again right before it
-- changes it and refuses it when the digest is another
-- (changedSinceShown). The key never leaves the cluster: the hub can
-- neither make nor check a digest. NULL for a request without an import.
ALTER TABLE apply_requests ADD COLUMN config_import_id TEXT;
ALTER TABLE apply_requests ADD COLUMN bound_reads TEXT;

-- One reason joins the closed list: agentCannotCheckReads (the request is
-- bound to a read and the cluster's agent does not check reads).
ALTER TABLE apply_requests DROP CONSTRAINT apply_requests_reason_check;
ALTER TABLE apply_requests ADD CONSTRAINT apply_requests_reason_check CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved', 'agentCannotRemove', 'agentCannotBatch', 'agentCannotCheckReads'));

-- The session epoch in whose Hello the agent said it checks a machine of
-- an apply request against its read before it changes it; 0 when its last
-- Hello did not. The hub offers a request bound to a read only while it is
-- the epoch of the cluster's session.
ALTER TABLE clusters ADD COLUMN agent_apply_reads_epoch BIGINT NOT NULL DEFAULT 0 CHECK (agent_apply_reads_epoch >= 0);
