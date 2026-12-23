-- +goose Up

-- A revert goes back to the version the machines held before the apply. The
-- hub knew that only of versions it had applied, so the first change after an
-- import could not be reverted, though the imported version is what the
-- machines held. The save of an import says so here: 1 when nothing was
-- applied between the read and the save.
ALTER TABLE cluster_intent_history ADD COLUMN machines_held INTEGER NOT NULL DEFAULT 0 CHECK (machines_held IN (0, 1));
