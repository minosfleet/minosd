// The machines that cannot be compared with the configuration, on its page:
// one line for each reason, with its next step.

import { Link } from "react-router";

import type { IntentReport } from "../api/gen/minosd.schemas";
import { byReason } from "../lib/cannotCompare";
import { ago, count, plural, utc } from "../lib/format";
import { Alert } from "./parts";

const NAMED = 6;

export function CannotCompare({ clusterId, version, reports, now }: { clusterId: string; version: number; reports: readonly IntentReport[]; now: number }) {
  const groups = byReason(reports, now);
  const n = groups.reduce((a, g) => a + g.machines.length, 0);
  if (!n) {
    return null;
  }
  return (
    <Alert
      tone="warn"
      title={`${plural(n, "machine")} cannot be compared with version ${version}`}
      action={
        <Link className="btn" to={`/clusters/${clusterId}/history?kind=version`}>
          What changed
        </Link>
      }
    >
      {groups.map((g) => (
        <p key={g.reason}>
          <b data-row>
            {g.machines
              .slice(0, NAMED)
              .map((r) => r.hostname || r.machineId)
              .join(", ")}
            {g.machines.length > NAMED && ` and ${count(g.machines.length - NAMED)} more`}
          </b>
          : {g.why.what}, since{" "}
          <time dateTime={g.since} title={`${ago(g.since, now)} ago`}>
            {utc(g.since)}
          </time>
          . {g.why.next}
          {g.why.agent && (
            <>
              {" "}
              <Link to={`/clusters/${clusterId}/attachment`}>Attachment</Link>
            </>
          )}
        </p>
      ))}
    </Alert>
  );
}
