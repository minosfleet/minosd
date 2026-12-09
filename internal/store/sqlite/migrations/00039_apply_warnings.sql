-- +goose Up

-- The warnings an apply request acknowledged: JSON, an array of words of the
-- hub's closed list of a change's risks (mayCutNetwork, ...), each once, in
-- the order of that list; NULL when the request acknowledged none. The
-- hub computes the words the request's version and machines need and
-- refuses a request that does not acknowledge exactly those; the agent
-- checks them again for what it changes.
ALTER TABLE apply_requests ADD COLUMN acknowledged_warnings TEXT;
