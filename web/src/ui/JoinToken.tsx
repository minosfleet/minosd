// Issuing a join token for a cluster, for `minosctl attach`: the one way the
// interface does it, on a cluster's attachment tab. The token's value is
// shown once (ShownOnce), with the commands that attach with it: the hub's
// address and link CA from its public link-CA read, the agent's image, the
// cluster's files as remembered in this browser.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useRef, useState } from "react";

import { ApiError } from "../api/fetcher";
import { createJoinToken, getGetAgentImagesQueryOptions, getGetLinkCAQueryOptions } from "../api/gen/minosd";
import type { JoinTokenCreate } from "../api/gen/minosd.schemas";
import { utc } from "../lib/format";
import { answerLost, attemptFor, idempotent, type Attempt } from "../lib/issue";
import { HUB_CA_FILE, joinCommand, loadFiles } from "../lib/minosctl";
import { Command } from "../wizards/parts";
import { Icon } from "../shell/icons";
import { ShownOnce } from "./ShownOnce";

const lifetimes: [string, number][] = [
  ["15 minutes", 15 * 60_000],
  ["1 hour", 60 * 60_000],
  ["24 hours", 24 * 60 * 60_000 - 60_000],
];

/** A token that was issued, with the cluster it was issued for: never the cluster the screen shows by then. */
interface Issued {
  clusterId: string;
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
      setIssued({ clusterId, clusterName, secret: t.secret, expiresAt: t.expiresAt });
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
          rows={[["Valid", `once, until ${utc(issued.expiresAt)}`]]}
          onClose={() => setIssued(null)}
        >
          <JoinCommand issued={issued} />
        </ShownOnce>
      )}
    </div>
  );
}

/** The commands that attach with a token, and the hub's link CA certificate to save beside them. */
function JoinCommand({ issued }: { issued: Issued }) {
  const ca = useQuery(getGetLinkCAQueryOptions());
  const images = useQuery(getGetAgentImagesQueryOptions());
  const lines = joinCommand({ clusterId: issued.clusterId, hubUrl: ca.data?.address, agentImage: images.data?.agentImage, files: loadFiles(issued.clusterId, issued.clusterName) });
  const save = (pem: string) => {
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([pem], { type: "application/x-pem-file" }));
    a.download = HUB_CA_FILE;
    a.click();
    URL.revokeObjectURL(a.href);
  };
  return (
    <>
      <p className="fhint">
        Run where the kubeconfig and talosconfig of {issued.clusterName} are. The first line waits for the token: paste it and press Enter (it is not shown, and stays out of the shell&apos;s history).
      </p>
      <Command label="The commands that attach with this token" lines={lines} />
      {ca.data?.authority && ca.data.fingerprint ? (
        <p className="fhint">
          <button type="button" className="btn sm" onClick={() => save(ca.data.authority)}>
            Save {HUB_CA_FILE}
          </button>{" "}
          fingerprint {ca.data.fingerprint.slice(0, 4)}…{ca.data.fingerprint.slice(-2)}, as the hub logs it at start
        </p>
      ) : (
        ca.isError && <p className="fwarn">The hub did not give its link CA certificate: take {HUB_CA_FILE} from whoever runs the hub.</p>
      )}
    </>
  );
}
