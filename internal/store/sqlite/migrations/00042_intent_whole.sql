-- +goose Up

-- What the cluster's agent said of the whole form in its last Hello:
--   agent_intent_whole_epoch  the session epoch in whose Hello the agent said it compares an
--                             intent of the whole form; 0 when its last Hello did not
ALTER TABLE clusters ADD COLUMN agent_intent_whole_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_intent_whole_epoch >= 0);
