-- +goose Up

-- An upgrade request running when its agent's session ended is taken over
-- by the cluster's next session.
--
-- frozen_machines: for a request of every machine, the addresses of the
-- machines of the cluster's view when the request was first given to an
-- agent (a JSON list); the request is offered as a request of those
-- machines, and a machine that joins later is not part of it. NULL for a
-- request limited to chosen machines, and for one not given yet.
--
-- resumed: a caller resumed the request's pause after its first worker; a
-- session that takes the request over is told so.
--
-- takeover_sent: the request was given again to the session sent_epoch
-- names, which has not reported it yet; its polls are given it again
-- until it does.
--
-- pause_held: the request was taken over while paused and no caller has
-- resumed it since: it stays paused, and a report that shows a machine
-- moved is refused.
ALTER TABLE upgrade_requests ADD COLUMN frozen_machines TEXT;
ALTER TABLE upgrade_requests ADD COLUMN resumed BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN takeover_sent BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upgrade_requests ADD COLUMN pause_held BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, and per machine its address, role, state, a reason word, the version it ran and the digest of the installer it installed; versions and digests are public' WHERE name = 'upgrade_requests';
