-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('agent_images', 'cache', 'the image the agent of a cluster said it runs in its last Hello, and the session in which it said it takes an agent update; said again at every Hello, rebuilt from the clusters'),
    ('agent_updates', 'minosd-owned', 'the owner''s requests that a cluster''s agent change the image of its own container to the hub''s manage image, and how each went: who asked, the two images, states and reasons from closed lists; images are public');

-- What the agent of a cluster said of itself in its last Hello: the image
-- of its own container (only in the manage mode; NULL when it said none),
-- and the session epoch in whose Hello it said that it takes an agent
-- update (0 for none), as agent_layers_epoch is for layers.
CREATE TABLE agent_images (
    cluster_id    TEXT PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    image         TEXT CHECK (image IS NULL OR (length(image) BETWEEN 1 AND 512 AND image LIKE '%@sha256:%')),
    updates_epoch INTEGER NOT NULL DEFAULT 0 CHECK (updates_epoch >= 0),
    said_at       INTEGER NOT NULL
);

-- The agent updates of a cluster.
--
--   from_image, to_image   what the agent said it ran, and the hub's manage image, when asked
--   state                  requested, sent, done, refused, failed
--   reason                 why it is refused or failed: a word of a closed list (NULL passes the CHECK)
--   requested_by_*         the actor of the API
--   sent_epoch             the session the update was offered in: offered in one session only
--   patched_at             when the agent said it changed its Deployment
CREATE TABLE agent_updates (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    from_image        TEXT NOT NULL CHECK (length(from_image) BETWEEN 1 AND 512),
    to_image          TEXT NOT NULL CHECK (length(to_image) BETWEEN 1 AND 512),
    state             TEXT NOT NULL CHECK (state IN ('requested', 'sent', 'done', 'refused', 'failed')),
    reason            TEXT CHECK (reason IN ('observeMode', 'imageNotPinned', 'otherRepository', 'sameImage', 'notAttach', 'unreadable', 'deploymentChanged', 'noRight', 'eventNotWritten', 'unexpected', 'notTaken', 'notBack', 'agentObserves', 'hubImageChanged', 'ownedElsewhere', 'notOnlyImage', 'signatureMissing', 'signatureInvalid', 'signerNotRelease', 'otherDigest', 'notSignature', 'otherAgentImage', 'versionNotSigned', 'notNewer', 'ownVersionUnknown', 'noSignature', 'agentChanged', 'applyOff')),
    requested_by_kind TEXT NOT NULL CHECK (requested_by_kind IN ('user', 'token', 'system', 'anonymous')),
    requested_by_id   TEXT,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    sent_at           INTEGER,
    sent_epoch        INTEGER,
    patched_at        INTEGER,
    ended_at          INTEGER
);

CREATE INDEX agent_updates_cluster ON agent_updates (cluster_id, created_at);
