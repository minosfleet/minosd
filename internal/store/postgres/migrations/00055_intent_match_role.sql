-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00055_intent_match_role.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.
-- 00050 left the table's checks unnamed: every check of the table is
-- dropped, then each is added again by name.
-- +goose StatementBegin
DO $$
DECLARE
    c record;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'cluster_intent_matches'::regclass AND contype = 'c' LOOP
        EXECUTE format('ALTER TABLE cluster_intent_matches DROP CONSTRAINT %I', c.conname);
    END LOOP;
END
$$;
-- +goose StatementEnd

ALTER TABLE cluster_intent_matches ADD CONSTRAINT cluster_intent_matches_state_check
    CHECK (state IN ('matched', 'none', 'several', 'unread', 'otherRole', 'agentOutdated'));
ALTER TABLE cluster_intent_matches ADD CONSTRAINT cluster_intent_matches_one_check
    CHECK (state NOT IN ('matched', 'otherRole') OR json_array_length(machines::json) = 1);
ALTER TABLE cluster_intent_matches ADD CONSTRAINT cluster_intent_matches_several_check
    CHECK (state <> 'several' OR json_array_length(machines::json) BETWEEN 2 AND 256);
ALTER TABLE cluster_intent_matches ADD CONSTRAINT cluster_intent_matches_none_check
    CHECK (state IN ('matched', 'several', 'otherRole') OR machines = '[]');
