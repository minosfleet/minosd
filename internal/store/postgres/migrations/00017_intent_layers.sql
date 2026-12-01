-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_intent_layers', 'minosd-owned', 'the targeted layers of a cluster''s intent the owner declared through the API: Talos patches for a role, node labels or one machine, refused as the intent''s text is; the hub cannot prove free text holds none');

-- The targeted layers of a cluster's intent. Each one reaches the machines
-- of its target; a cluster's intent has at most 100 of them, written with
-- the intent in one transaction (each write gives the intent its next
-- version), and deleted with the intent.
--
--   id          the layer's id, never given to another object
--   target      the target as JSON: {"kind":"role","role":...},
--               {"kind":"labels","labels":{...}} or {"kind":"machine","machineId":...}
--   patches     the text as the owner saved it
--   position    the order among the layers of one rank
--   saved_by_*  who saved the layer last (an actor of the API)
CREATE TABLE cluster_intent_layers (
    id            TEXT COLLATE "C" PRIMARY KEY,
    cluster_id    TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    target        TEXT NOT NULL,
    patches       TEXT NOT NULL,
    position      BIGINT NOT NULL,
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      BIGINT NOT NULL,
    etag          TEXT NOT NULL
);

CREATE INDEX cluster_intent_layers_cluster ON cluster_intent_layers (cluster_id);

-- A kept version holds the layers it had, as a JSON list in the order they
-- take effect; versions kept before layers existed had none. An intent may
-- now have no text of its own: its patches and digest are then empty, in
-- the intent and in its kept versions.
ALTER TABLE cluster_intent_history ADD COLUMN layers TEXT NOT NULL DEFAULT '[]';
