-- +goose Up

-- The machines an intent of the whole form covers, as a JSON list of
-- machine ids: the machines of the config import it was saved from,
-- carried to every later version, widened only when an import adds a
-- machine. An apply of the whole form reaches no other machine. NULL for
-- an intent of the patches form, and for a whole intent saved before
-- this column (it covers no machine until it is imported again).
ALTER TABLE cluster_intents ADD COLUMN machine_ids TEXT;
ALTER TABLE cluster_intent_history ADD COLUMN machine_ids TEXT;
