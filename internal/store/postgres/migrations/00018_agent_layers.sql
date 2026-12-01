-- +goose Up

-- The session epoch in whose Hello the cluster's agent said that it
-- compares and applies an intent's targeted layers; 0 when its last Hello
-- did not say so. The agent takes layers only while that epoch is the
-- cluster's active session: a Hello through a hub that does not write the
-- column opens another epoch and reads as "does not take them" (an agent
-- of an earlier version says nothing: it is given no intent that has
-- layers, and no apply request on one).
ALTER TABLE clusters ADD COLUMN agent_layers_epoch BIGINT NOT NULL DEFAULT 0;

-- Two reasons join the closed list: agentCannotLayer (the intent has
-- layers and the cluster's agent does not take them) and
-- machineLayerUnresolved (a layer of the intent is for a machine the hub
-- cannot resolve to an address now).
ALTER TABLE apply_requests DROP CONSTRAINT apply_requests_reason_check;
ALTER TABLE apply_requests ADD CONSTRAINT apply_requests_reason_check CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved'));
