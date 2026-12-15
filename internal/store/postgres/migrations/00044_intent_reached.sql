-- +goose Up

-- A comparison of the whole form names the role and label layers that reached the
-- machine; the hub renders the machine's configuration with them:
--   reached  their ids, as a JSON list; '' for a comparison of the patches form
ALTER TABLE intent_reports ADD COLUMN reached TEXT NOT NULL DEFAULT '';
