-- +goose Up

-- Whether the cluster's agent said in its last Hello that it takes an apply
-- request limited to chosen machines (an agent of an earlier version says
-- nothing, and is given no such request).
ALTER TABLE clusters ADD COLUMN agent_chooses BOOLEAN NOT NULL DEFAULT FALSE;

-- An apply request may be limited to chosen machines, and two reasons join
-- the closed list: chosenMachineGone (the agent refused the rollout: a
-- chosen machine is not a member now) and agentCannotChoose (the agent does
-- not take such a request).
--
--   chosen_machines  JSON: the addresses the chosen machines are named by, in
--                    the order the caller sent their ids; NULL for every
--                    machine of the cluster
ALTER TABLE apply_requests ADD COLUMN chosen_machines TEXT;
ALTER TABLE apply_requests DROP CONSTRAINT apply_requests_reason_check;
ALTER TABLE apply_requests ADD CONSTRAINT apply_requests_reason_check CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose'));
