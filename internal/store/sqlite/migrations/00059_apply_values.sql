-- +goose Up

-- What the machines held when they were compared, as digests made with the
-- cluster's own key, which never leaves it: the hub cannot read a value
-- from one.
--
--   intent_reports.values_digest  the agent's digest of the values at the
--                                 paths that did not match; '' without one
--   apply_requests.shown_values   JSON, an object from each machine's
--                                 address to that digest when the request
--                                 was made; NULL for none. The agent refuses
--                                 a machine that holds others
--                                 (changedSinceCompared)
ALTER TABLE intent_reports ADD COLUMN values_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE apply_requests ADD COLUMN shown_values TEXT;
