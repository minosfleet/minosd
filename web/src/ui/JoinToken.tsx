// Issuing a join token for a cluster, for `minosctl attach`: the one way the
// interface does it, on a cluster's attachment tab. The token's value is
// shown once (ShownOnce).

import { useQueryClient } from "@tanstack/react-query";
import { useId, useRef, useState } from "react";

import { ApiError } from "../api/fetcher";
import { createJoinToken } from "../api/gen/minosd";
import type { JoinTokenCreate } from "../api/gen/minosd.schemas";
import { utc } from "../lib/format";
import { answerLost, attemptFor, idempotent, type Attempt } from "../lib/issue";
import { Icon } from "../shell/icons";
import { ShownOnce } from "./ShownOnce";

const lifetimes: [string, number][] = [
  ["15 minutes", 15 * 60_000],
  ["1 hour", 60 * 60_000],
  ["24 hours", 24 * 60 * 60_000 - 60_000],
];

/** A token that was issued, with the cluster it was issued for: never the cluster the screen shows by then. */
interface Issued {
  clusterName: string;
  secret: string;
  expiresAt: string;
}

export function IssueJoinToken({ clusterId, clusterName }: { clusterId: string; clusterName: string }) {
  const client = useQueryClient();
  const id = useId();
  const [life, setLife] = useState(1);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [issued, setIssued] = useState<Issued | null>(null);
  // State is set on the next render; the lock holds from the first call.
  const inFlight = useRef(false);
  const lost = useRef<Attempt<JoinTokenCreate> | null>(null);

  const issue = async () => {
    if (inFlight.current) {
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    const ms = lifetimes[life]?.[1] ?? 3_600_000;
    const attempt = attemptFor(lost.current, `${clusterId} ${life}`, () => ({ expiresAt: new Date(Date.now() + ms).toISOString() }));
    try {
      const t = await createJoinToken(clusterId, attempt.body, idempotent(attempt.key));
      lost.current = null;
      setIssued({ clusterName, secret: t.secret, expiresAt: t.expiresAt });
    } catch (e) {
      if (answerLost(e)) {
        lost.current = attempt;
        setError("The answer was lost: a token may exist unseen. Revoke any you did not see, or create it again: the hub names the same token.");
      } else {
        lost.current = null;
        setError(`Not created: ${e instanceof ApiError ? e.message : "the hub refused"}`);
      }
    } finally {
      inFlight.current = false;
      setBusy(false);
      void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).includes(`/clusters/${clusterId}/join-tokens`) });
    }
  };

  return (
    <div className="issue">
      <label htmlFor={id}>Valid for</label>
      <select id={id} className="sel" value={life} onChange={(e) => setLife(Number(e.target.value))}>
        {lifetimes.map(([label], i) => (
          <option key={label} value={i}>
            {label}
          </option>
        ))}
      </select>
      <button type="button" className="btn primary" disabled={busy} onClick={() => void issue()}>
        <Icon name="key-round" />
        Create a join token
      </button>
      <span className="ferr" role="status">
        {error}
      </span>
      {issued && (
        <ShownOnce
          title={`Join token for ${issued.clusterName}`}
          what="join token"
          revoke={`revoke it on the Attachment tab of ${issued.clusterName}`}
          secret={issued.secret}
          rows={[
            ["Valid", `once, until ${utc(issued.expiresAt)}`],
            [
              "Give it to",
              <>
                <code>minosctl attach</code>, where the kubeconfig and talosconfig of {issued.clusterName} are
              </>,
            ],
          ]}
          onClose={() => setIssued(null)}
        />
      )}
    </div>
  );
}
