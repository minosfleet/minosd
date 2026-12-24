// Who changes a cluster's configuration (variant 5A of the description's
// mock-ups): three ways side by side, each saying who may write, what
// becomes of the console and how upgrades are made. The move to Git is a
// wizard in a right-side panel (?lead=git), and it completes only on the
// writer's first version equal to the hub's; taking the lead back is one
// confirmation. Only operators of the cluster change it; viewers read it.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";

import { getGetClusterLeadQueryOptions, replaceClusterLead } from "../api/gen/minosd";
import type { Cluster, ClusterLead } from "../api/gen/minosd.schemas";
import { utc } from "../lib/format";
import { canOperate } from "../lib/roles";
import { meQuery } from "../shell/session";
import { Confirm } from "./Dialog";
import { Details } from "./parts";

const LeadPanel = lazy(() => import("./LeadPanel"));

/** The panel of the Settings tab: who leads, and the ways to change it. */
export function LeadSection({ c }: { c: Cluster }) {
  const q = useQuery(getGetClusterLeadQueryOptions(c.id));
  const me = useQuery(meQuery()).data;
  const operates = canOperate(me, c.id);
  const [search, setSearch] = useSearchParams();
  const [back, setBack] = useState(false);
  const client = useQueryClient();
  const l = q.data;
  const open = search.get("lead") === "git";
  const close = () =>
    setSearch(
      (cur) => {
        const n = new URLSearchParams(cur);
        n.delete("lead");
        return n;
      },
      { replace: true },
    );
  const external = l?.by === "external";
  const pending = external && l.state === "pending";
  return (
    <section className="panel" aria-labelledby="lead-h">
      <div className="ph">
        <h2 id="lead-h">Configuration source</h2>
      </div>
      {q.isError && <p className="fwarn">Couldn&apos;t load the configuration source</p>}
      {l && (
        <div className="leads">
          <Way
            current={!external || pending}
            title="minosd"
            lines={["Edited in the console or with minosctl"]}
          />
          <Way
            current={external && !pending}
            title="Git"
            lines={["Pushed by your CI. Read-only in the console."]}
          >
            {external && <GitFacts l={l} />}
            {operates && !external && (
              <Link className="btn sm" to="?lead=git">
                Manage from Git…
              </Link>
            )}
            {operates && pending && (
              <Link className="btn sm" to="?lead=git">
                Continue setup…
              </Link>
            )}
            {operates && external && (
              <button type="button" className="btn sm" onClick={() => setBack(true)}>
                {pending ? "Stop switching…" : "Stop managing from Git…"}
              </button>
            )}
          </Way>
        </div>
      )}
      {back && l && (
        <Confirm
          title={pending ? "Stop switching to Git?" : `Stop managing ${c.name} from Git?`}
          action={pending ? "Stop switching" : "Stop managing"}
          onCancel={() => setBack(false)}
          onConfirm={async () => {
            await replaceClusterLead(c.id, { by: "hub" }, { headers: { "If-Match": `"${l.etag}"` } });
            await client.invalidateQueries({ queryKey: getGetClusterLeadQueryOptions(c.id).queryKey });
            setBack(false);
          }}
        >
          {!pending && <p>The last version from Git stays, and you can edit it here.</p>}
          <p>
            The CI token <span className="mono">{l.writerId}</span> is deleted. Remove the push step from your CI.
          </p>
        </Confirm>
      )}
      {open && operates && l && (
        <Suspense fallback={null}>
          <LeadPanel c={c} lead={l} onClose={close} />
        </Suspense>
      )}
    </section>
  );
}

function Way(p: { current: boolean; title: string; lines: string[]; children?: ReactNode }) {
  return (
    <div className="way" data-current={p.current || undefined}>
      <h3>
        <span className="dot" aria-hidden="true" />
        {p.title}
        {p.current && <span className="tag">current</span>}
      </h3>
      {p.lines.map((t) => (
        <p key={t} className="fhint">
          {t}
        </p>
      ))}
      {p.children && <div className="acts">{p.children}</div>}
    </div>
  );
}

function GitFacts({ l }: { l: ClusterLead }) {
  return (
    <Details
      items={[
        ["Source", <span className="mono">{l.source}</span>],
        ["State", l.state === "pending" ? "Waiting for first push" : "Active"],
        ["Token", <span className="mono">{l.writerLive === false ? `${l.writerId} (expired or deleted)` : l.writerId}</span>],
        ...(l.changedAt ? [["Since", <span className="mono">{utc(l.changedAt)}</span>] as [string, ReactNode]] : []),
      ]}
    />
  );
}
