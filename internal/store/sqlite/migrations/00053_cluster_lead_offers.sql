-- +goose Up

-- A pending lead keeps the writer's last version that differed from the
-- hub's, as an offer a person may take:
--
--   offer_at           when it was refused; 0 for no offer
--   offer_differences  how it differed, a JSON array of at most eleven
--                      sentences (versions, layer numbers and targets;
--                      no text of the configuration)
--   offer_fingerprint  SHA-256 of what was compared (versions and the
--                      rendered layers); '' for no offer
--   taken_fingerprint  the offer a person took: the writer's next version
--                      with this fingerprint is saved and moves the lead
--   offer_reference    the fingerprint of the hub's reference the offer was
--                      compared with: a take holds only while it is the same
ALTER TABLE cluster_leads ADD COLUMN offer_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cluster_leads ADD COLUMN offer_differences TEXT NOT NULL DEFAULT '[]';
ALTER TABLE cluster_leads ADD COLUMN offer_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_leads ADD COLUMN taken_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_leads ADD COLUMN offer_reference TEXT NOT NULL DEFAULT '';

UPDATE table_classes SET note = 'who changes each cluster''s configuration: the hub, or an external writer (Git through CI) named by a label the owner writes and the id of the one token that sends its descriptions; a pending writer''s last refused version as sentences of how it differed (versions, layer numbers, machines'' keys from the description) and fingerprints; no secret, no text of the configuration' WHERE name = 'cluster_leads';
