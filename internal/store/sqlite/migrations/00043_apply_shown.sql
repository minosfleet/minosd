-- +goose Up

-- What an apply request of an intent of the whole form was judged on: JSON,
-- an object from each machine's address (as the agent names it) to the
-- digest of the differences the machine's comparison named when the
-- request was asked for (intent.ShownDigest); NULL for a request of the
-- patches form. The agent refuses a machine whose differences are no
-- longer these (changedSinceCompared). Paths and states only, no value.
ALTER TABLE apply_requests ADD COLUMN shown TEXT;
