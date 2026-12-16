-- +goose Up

-- The run of the attach line that claimed a link, and what it reported.
-- A claimed link is still active until its one fetch: it serves only the
-- run whose key claimed it, and revoking the cluster's links ends it too.
--
--   claim_key     the run's ed25519 public key, base64; set once
--   claimed_at    when it was claimed
--   claim_host    the host name the run gave, as it gave it
--   claim_source  the address the claim came from
--   progress      the steps the run reported, a JSON list of a closed
--                 form (step, time, counts, versions, mode); nothing of a
--                 file or a path
ALTER TABLE attach_links ADD COLUMN claim_key TEXT;
ALTER TABLE attach_links ADD COLUMN claimed_at INTEGER;
ALTER TABLE attach_links ADD COLUMN claim_host TEXT;
ALTER TABLE attach_links ADD COLUMN claim_source TEXT;
ALTER TABLE attach_links ADD COLUMN progress TEXT;
