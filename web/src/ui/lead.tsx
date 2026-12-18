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
        <h2 id="lead-h">Who changes the configuration</h2>
      </div>
      <p className="note">One writer at a time. talosctl keeps working: its changes show as differences.</p>
      {q.isError && <p className="fwarn">The lead could not be read.</p>}
      {l && (
        <div className="leads">
          <Way
            current={!external || pending}
            title="This hub"
            lines={["Edit here or with minosctl."]}
            note={pending ? "Leads until Git sends a version equal to this one." : undefined}
          />
          <Way
            current={external && !pending}
            title="Git, through your CI"
            lines={["A merge sends the next version; the console only reads.", "Writer: one CI token for this description."]}
          >
            {external && <GitFacts l={l} />}
            {operates && !external && (
              <Link className="btn sm" to="?lead=git">
                Lead from Git…
              </Link>
            )}
            {operates && pending && (
              <Link className="btn sm" to="?lead=git">
                Continue…
              </Link>
            )}
            {operates && external && (
              <button type="button" className="btn sm" onClick={() => setBack(true)}>
                {pending ? "Cancel the switch…" : "Take the lead back…"}
              </button>
            )}
          </Way>
          <Way current={false} title="Terraform" lines={["terraform apply sends the next version."]} note="Not released yet." />
        </div>
      )}
      {back && l && (
        <Confirm
          title={pending ? "Cancel the switch to Git?" : "Take the lead back to this hub?"}
          action={pending ? "Cancel the switch" : "Take the lead"}
          onCancel={() => setBack(false)}
          onConfirm={async () => {
            await replaceClusterLead(c.id, { by: "hub" }, { headers: { "If-Match": `"${l.etag}"` } });
            await client.invalidateQueries({ queryKey: getGetClusterLeadQueryOptions(c.id).queryKey });
            setBack(false);
          }}
        >
          <p>{pending ? "The hub keeps leading, as it does now." : "The last version from Git becomes the hub's, and editing opens here."}</p>
          <p>
            The token <span className="mono">{l.writerId}</span> is deleted: stop the CI step too, or its next push fails.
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

function Way(p: { current: boolean; title: string; lines: string[]; note?: string; children?: ReactNode }) {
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
      {p.note && <p className="fhint dim">{p.note}</p>}
      {p.children && <div className="acts">{p.children}</div>}
    </div>
  );
}

function GitFacts({ l }: { l: ClusterLead }) {
  return (
    <Details
      items={[
        ["Source", <span className="mono">{l.source}</span>],
        ["State", l.state === "pending" ? "waiting for the first version equal to the hub's" : "leads"],
        ["Token", <span className="mono">{l.writerLive === false ? `${l.writerId} · gone: take the lead back` : l.writerId}</span>],
        ...(l.changedAt ? [["Since", <span className="mono">{utc(l.changedAt)}</span>] as [string, ReactNode]] : []),
      ]}
    />
  );
}
