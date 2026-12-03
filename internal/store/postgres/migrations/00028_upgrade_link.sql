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
ALTER TABLE upgrade_requests ADD COLUMN resume_asked BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests DROP CONSTRAINT upgrade_requests_reason_check;
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_reason_check CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused', 'notTaken'));
