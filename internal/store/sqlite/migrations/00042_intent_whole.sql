-- +goose Up

-- What the cluster's agent said of the whole form in its last Hello:
--   agent_intent_whole_epoch  the session epoch in whose Hello the agent said it compares an
--                             intent of the whole form; 0 when its last Hello did not
ALTER TABLE clusters ADD COLUMN agent_intent_whole_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_intent_whole_epoch >= 0);

-- A comparison of the whole form counts the paths a machine holds that the
-- intent does not and that it does not name (the cluster does not allow
-- config imports, or the report was full):
--   unnamed_extra  their number; 0 for every comparison of the patches form
ALTER TABLE intent_reports ADD COLUMN unnamed_extra INTEGER NOT NULL DEFAULT 0 CHECK (unnamed_extra >= 0);
