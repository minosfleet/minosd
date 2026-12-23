-- +goose Up

-- Which Kubernetes cluster a record's agent is in: the SHA-256 of the CA
-- certificates its pod is given, joined by commas, as the agent last said it.
-- An enrolment from another cluster is refused. '' is not known: an agent
-- before this release, or none yet.
ALTER TABLE clusters ADD COLUMN agent_kube_ca TEXT COLLATE "C" NOT NULL DEFAULT '' CHECK (length(agent_kube_ca) <= 519);
