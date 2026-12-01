-- +goose Up

-- What issued a token: "api", a person through the Tokens API, or "login",
-- the hub at the end of `minosctl login`, which stands for the person who
-- signed in, like a browser session. Every token from before is "api". The
-- tokens table keeps its class (minosd-owned): the column says nothing of
-- the secret.
ALTER TABLE tokens ADD COLUMN kind TEXT NOT NULL DEFAULT 'api'
    CHECK (kind IN ('api', 'login'));
