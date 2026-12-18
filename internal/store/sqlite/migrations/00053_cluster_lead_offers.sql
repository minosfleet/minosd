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
ALTER TABLE cluster_leads ADD COLUMN offer_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cluster_leads ADD COLUMN offer_differences TEXT NOT NULL DEFAULT '[]';
ALTER TABLE cluster_leads ADD COLUMN offer_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_leads ADD COLUMN taken_fingerprint TEXT NOT NULL DEFAULT '';
