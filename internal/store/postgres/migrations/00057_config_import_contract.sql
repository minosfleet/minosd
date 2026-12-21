-- +goose Up

-- The contract an operator asked a config import's settings to be read
-- against:
--
--   contract  a Talos minor line, as "1.13"; '' for the agent to take the
--             one the cluster's configuration is closest to
ALTER TABLE config_imports ADD COLUMN contract TEXT NOT NULL DEFAULT '' CHECK (octet_length(contract) <= 8);
