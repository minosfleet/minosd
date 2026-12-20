-- +goose Up

-- The settings form of an intent: its text and layers are differences
-- from Talos's generated base of a version contract. The contract is kept
-- with each version, as its form is:
--
--   contract  the base's version contract, as "1.14" (a Talos minor line);
--             set for the settings form and for no other
ALTER TABLE cluster_intents DROP CONSTRAINT cluster_intents_form_check;
ALTER TABLE cluster_intents ADD CONSTRAINT cluster_intents_form_check CHECK (form IN ('patches', 'whole', 'settings'));
ALTER TABLE cluster_intents ADD COLUMN contract TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intents ADD CONSTRAINT cluster_intents_contract_check CHECK ((form = 'settings') = (contract <> ''));

ALTER TABLE cluster_intent_history DROP CONSTRAINT cluster_intent_history_form_check;
ALTER TABLE cluster_intent_history ADD CONSTRAINT cluster_intent_history_form_check CHECK (form IN ('patches', 'whole', 'settings'));
ALTER TABLE cluster_intent_history ADD COLUMN contract TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intent_history ADD CONSTRAINT cluster_intent_history_contract_check CHECK ((form = 'settings') = (contract <> ''));

-- The session epoch in whose Hello the agent said it builds an intent of
-- the settings form; 0 when its last Hello did not. The hub gives such an
-- intent, and offers an apply request of it, only while it is the epoch
-- of the cluster's session.
ALTER TABLE clusters ADD COLUMN agent_intent_settings_epoch BIGINT NOT NULL DEFAULT 0 CHECK (agent_intent_settings_epoch >= 0);
