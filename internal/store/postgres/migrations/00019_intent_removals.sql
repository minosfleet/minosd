-- +goose Up

-- The removals of an intent: fields the intent says a machine does not
-- have, which only the revert of an apply writes (a client never sends
-- one). JSON, a list of {apiVersion, kind, name, names}; empty for none.
-- They belong to the text, or to the layer, of their row: a write of that
-- text or layer drops them. A layer may now have an empty text when it
-- holds removals. A kept version holds its layers' removals in its layers
-- JSON.
ALTER TABLE cluster_intents ADD COLUMN removals TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intent_history ADD COLUMN removals TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intent_layers ADD COLUMN removals TEXT NOT NULL DEFAULT '';

-- The session epoch in whose Hello the cluster's agent said that it compares
-- and applies removals, as agent_layers_epoch is for layers.
ALTER TABLE clusters ADD COLUMN agent_removals_epoch BIGINT NOT NULL DEFAULT 0;

-- What the machines had at the paths of the intent when an apply was asked
-- for, from the reports then current: JSON {"complete": bool, "paths":
-- [{"layerId", "document", "path", "present"}]}, paths and states only,
-- never a value. NULL for a request asked before this column. The revert of
-- the request reads it to tell an added field from a changed one.
--
-- One reason joins the closed list: agentCannotRemove (the intent has
-- removals and the cluster's agent does not take them).
ALTER TABLE apply_requests ADD COLUMN paths_before TEXT;
ALTER TABLE apply_requests DROP CONSTRAINT apply_requests_reason_check;
ALTER TABLE apply_requests ADD CONSTRAINT apply_requests_reason_check CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved', 'agentCannotRemove'));
