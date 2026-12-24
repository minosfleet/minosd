// How a cluster is attached (ADR 0088): its mode with the
// applying switch of a cluster that manages, its agent, what attach created
// in the cluster (the generated inventory: what the command makes, not what
// was read from the cluster), the join tokens, and Detach, which opens the
// one detach wizard (the frame's Remove…) with the minosctl commands the
// owner runs with their own credentials. Nothing on
// this page runs in the cluster: `minosctl detach --dry-run` reads the
// cluster and is the one place that says what is there. A cluster whose
// agent manages has a line that pauses applying (the hub's setting `apply`
// at report) while the agent stays in the manage mode.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";

import { deleteJoinToken, getListJoinTokensQueryOptions } from "../api/gen/minosd";
import type { Cluster, JoinToken } from "../api/gen/minosd.schemas";
import { agentState, agentTone, modeWord } from "../lib/tone";
import { ago, minorLine, utc } from "../lib/format";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { meQuery } from "../shell/session";
import { operates } from "../lib/manage";
import { useApplyWrite } from "../ui/applyWrite";
import { Status } from "../ui/bits";
import { Card, Details } from "../ui/parts";
import { AgentUpdateLine, RESUME } from "../ui/AgentUpdate";
import { switchable } from "../ui/ManageSwitch";
import { useInventory } from "../api/inventory";
import { plain, removalWords } from "../lib/inventory";
import { Ticks } from "../wizards/parts";
import "../styles/cluster.css";
import { ClusterFrame } from "../ui/ClusterFrame";
import { Confirm } from "../ui/Dialog";
import { IssueJoinToken } from "../ui/JoinToken";
import { ColGroup, Th, useColumnWidths } from "../table/columns";
import { UTC_WIDTH } from "../table/widths";

const TOKEN_COLUMNS = [{ id: "token" }, { id: "state", width: "100px" }, { id: "issued", width: "110px" }, { id: "expires", width: UTC_WIDTH }, { id: "used", width: UTC_WIDTH }, { id: "actions", width: "96px" }];


/** Applying of a manage cluster: on request, or paused with the agent still in the manage mode. */
function Applying({ c }: { c: Cluster }) {
  const me = useQuery(meQuery()).data;
  const { write, busy, error } = useApplyWrite();
  const on = (c.apply ?? "report") === "onRequest";
  return (
    <span className="acts-in" data-applying={on ? "on" : "paused"}>
      <span>{on ? "On" : "Paused"}</span>
      {operates(me, c.id) && (
        <button type="button" id={RESUME} className="btn sm" disabled={busy} title={on ? "Also cancels a running apply or upgrade" : undefined} onClick={() => void write(c, on ? "report" : "onRequest")}>
          {on ? "Pause applying" : "Resume applying"}
        </button>
      )}
      {error && (
        <span className="fwarn" role="alert">
          {error}
        </span>
      )}
    </span>
  );
}


/**
 * What attach creates in a cluster, from the generated inventory, and what Talos creates and keeps.
 * Before an agent joined, the hub cannot tell how much of it is there: the list is what attach will create.
 */
function Created({ c }: { c: Cluster }) {
  const before = c.attachment.state === "pending";
  const gone = c.attachment.state === "detached";
  const inv = useInventory();
  const d = inv.data;
  // The lines of the versions the cluster reports; every line when none is known (as lib/inventory's linesFor, on the fetched data).
  const seen = new Set((c.observed?.talosVersions ?? []).map((v) => minorLine(v).replace(/^v/, "")));
  const hit = (d?.lines ?? []).filter((l) => seen.has(l.line));
  const lines = hit.length ? hit : (d?.lines ?? []);
  const all = (d?.objects ?? []).filter((o) => o.by !== "the agent");
  // On a cluster that observes, the manage mode's rights are gone (minosctl
  // manage off) or left empty (manage-off.yaml): a group of their own says so.
  const observes = c.attachment.mode !== "manage";
  const manageOnly = observes ? all.filter((o) => o.why.startsWith("in the manage mode")) : [];
  const objects = all.filter((o) => !manageOnly.includes(o));
  const remains = d?.remains ?? [];
  return (
    <section className="panel" aria-labelledby="inv-h">
      <div className="ph">
        <h2 id="inv-h">{before || gone ? "Objects created by attach" : "Objects in the cluster"}</h2>
      </div>
      <table className="t inv2" aria-label={before || gone ? "Objects created by attach" : "Objects in the cluster"}>
        <colgroup>
          <col style={{ width: "18%" }} />
          <col style={{ width: "40%" }} />
          <col style={{ width: "12%" }} />
          <col />
        </colgroup>
        <thead>
          <tr>
            <th>Kind</th>
            <th>Name</th>
            <th>Created by</th>
            <th>On detach</th>
          </tr>
        </thead>
        <tbody>
          {!d || !d.objects ? (
            <tr key="load">
              <td colSpan={4} className="load">
                {inv.isError ? "Couldn't load the list of objects. See docs/attach.md." : "Loading…"}
              </td>
            </tr>
          ) : (
            <>
              <tr className="grp">
                <th colSpan={4}>Talos configuration</th>
              </tr>
              {lines.map((l) => (
                <tr key={l.line} data-row>
                  <td>Talos {l.line}</td>
                  <td className="mono">{plain(l.forms[0]?.name ?? l.change).replace(/^the (field|document) /, "")}</td>
                  <td>attach</td>
                  <td>Restored</td>
                </tr>
              ))}
              <tr className="grp">
                <th colSpan={4}>Kubernetes · {objects.length} objects</th>
              </tr>
              {objects.map((o) => (
                <tr key={o.ref} data-row>
                  <td>{o.kind}</td>
                  <td className="mono">{o.namespace ? `${o.namespace}/${o.name}` : o.name}</td>
                  <td>{o.by}</td>
                  <td>{removalWords[o.removal]}</td>
                </tr>
              ))}
              {manageOnly.length > 0 && (
                <>
                  <tr className="grp">
                    <th colSpan={4}>Only with management on · {manageOnly.length}</th>
                  </tr>
                  {manageOnly.map((o) => (
                    <tr key={o.ref} className="dim" data-row>
                      <td>{o.kind}</td>
                      <td className="mono">{o.namespace ? `${o.namespace}/${o.name}` : o.name}</td>
                      <td>{o.by}</td>
                      <td>{removalWords[o.removal]}</td>
                    </tr>
                  ))}
                </>
              )}
              <tr className="grp">
                <th colSpan={4}>Created by Talos · {remains.length}</th>
              </tr>
              {remains.map((r) => (
                <tr key={r.what} data-row>
                  <td colSpan={2}>
                    <Ticks s={r.what} />
                  </td>
                  <td>Talos</td>
                  <td>Kept</td>
                </tr>
              ))}
            </>
          )}
        </tbody>
      </table>
    </section>
  );
}

export default function ClusterAttachment() {
  return <ClusterFrame>{(c) => <Attachment c={c} />}</ClusterFrame>;
}

/** What the agent said of config imports, and where the owner's switch is. */
function importLine(setting: Cluster["attachment"]["configImport"], pending: boolean): string {
  if (pending && setting === undefined) {
    return "—";
  }
  switch (setting) {
    case "allowed":
      return "Allowed";
    case "forbidden":
      return "Forbidden in the cluster";
    default:
      return setting ?? "Unknown · agent outdated";
  }
}

function Attachment({ c }: { c: Cluster }) {
  const now = useNow();
  const client = useQueryClient();
  const tokens = useQuery(getListJoinTokensQueryOptions(c.id, { sort: "-createdAt", pageSize: 50 }));
  // The token to revoke, with the cluster it belongs to: the request is made of this pair, whatever the screen shows by then.
  const [revoking, setRevoking] = useState<{ clusterId: string; token: JoinToken } | null>(null);
  const tokenCols = useColumnWidths(TOKEN_COLUMNS, "attachment.tokens");
  const state = c.attachment.state;
  const gone = state === "detached";
  const inv = useInventory();
  const manage = c.attachment.mode === "manage";
  const operator = operates(useQuery(meQuery()).data, c.id);
  // Drawn once the inventory (a file of the console's own build) answered, so that nothing moves when its rows arrive.
  if (inv.isPending) {
    return null;
  }
  return (
    <div className="stack">
      <div className="two">
        <Card title={state === "pending" ? "Waiting for agent" : state === "detached" ? "Detached" : "Attached"}>
          {gone ? (
            <div className="body">
              <p>
                The configuration, history and access of this cluster are kept.
              </p>
              {operator && (
                <Link className="btn primary" to={`/clusters?wizard=connect&cluster=${encodeURIComponent(c.id)}`}>
                  Attach again…
                </Link>
              )}
            </div>
          ) : (
            <Details
              items={[
                [
                  "Management",
                  <span className="acts-in">
                    <span>{modeWord(c.attachment.mode)}</span>
                    {switchable(c) ? (
                      <Link className="btn sm" to={`?manage=${manage ? "off" : "on"}`}>
                        {manage ? "Turn off management…" : "Turn on management…"}
                      </Link>
                    ) : (
                      <span className="dim">Available after the agent connects</span>
                    )}
                  </span>,
                ],
                ...(manage ? [["Applying", <Applying c={c} />] as [string, ReactNode]] : []),
              ]}
            />
          )}
        </Card>
        <Card
          title={
            <>
              Agent <Status tone={agentTone(state)} word={agentState(state)} />
            </>
          }
        >
          <Details
            items={[
              ["Version", c.attachment.agentVersion ? <span className="mono">{c.attachment.agentVersion}</span> : "—"],
              ...(c.attachment.agentImage ? [["Image", <span className="mono">{c.attachment.agentImage}</span>] as [string, ReactNode]] : []),
              ...(gone
                ? []
                : ([
                    ["Update", <AgentUpdateLine c={c} />],
                    ["Deployment", <span className="mono">{inv.data?.namespace ?? "minosd-system"}/minosd-agent</span>],
                  ] as [string, ReactNode][])),
              ["Last seen", c.attachment.lastSeenAt ? <span>{ago(c.attachment.lastSeenAt, now)} ago · <span className="mono">{utc(c.attachment.lastSeenAt)}</span></span> : "—"],
              ["Attached", c.attachment.attachedAt ? <span className="mono">{utc(c.attachment.attachedAt)}</span> : "—"],
              ...(gone
                ? []
                : ([
                    ["Talos access", "os:admin"],
                    ["Config import", importLine(c.attachment.configImport, state === "pending")],
                  ] as [string, ReactNode][])),
            ]}
          />
        </Card>
      </div>
      <Created c={c} />
      <section className="panel" aria-labelledby="jt-h">
        <div className="ph">
          <Icon name="key-round" />
          <h2 id="jt-h">Join tokens</h2>
          <span className="sub">Single use</span>
        </div>
        <div className="hx">
          <table className="t" {...tokenCols.table} aria-label="Join tokens">
            <ColGroup cols={tokenCols} />
            <thead>
              <tr>
                <Th cols={tokenCols} id="token" label="Token" />
                <Th cols={tokenCols} id="state" label="State" />
                <Th cols={tokenCols} id="issued" label="Created" />
                <Th cols={tokenCols} id="expires" label="Expires" />
                <Th cols={tokenCols} id="used" label="Used" />
                <Th cols={tokenCols} id="actions" label="Actions" className="r">
                  <span className="vh">Actions</span>
                </Th>
              </tr>
            </thead>
            <tbody>
              {!tokens.data ? (
                <tr key="load">
                  <td colSpan={6} className="load">
                    {tokens.isError ? "Couldn't load join tokens." : "Loading…"}
                  </td>
                </tr>
              ) : !tokens.data.items.length ? (
                <tr key="empty">
                  <td colSpan={6} className="empty">
                    No join tokens
                  </td>
                </tr>
              ) : (
                tokens.data.items.map((t) => (
                  <tr key={t.id} data-row>
                    <td className="mono">{t.id}</td>
                    <td>
                      <Status tone={t.state === "active" ? "ok" : "off"} word={t.state.replace(/^./, (x) => x.toUpperCase())} />
                    </td>
                    <td>{ago(t.createdAt, now)} ago</td>
                    <td>{utc(t.expiresAt)}</td>
                    <td>{t.usedAt ? utc(t.usedAt) : <span className="dim">—</span>}</td>
                    <td className="r">
                      {operator && t.state === "active" && (
                        <button type="button" className="btn sm" onClick={() => setRevoking({ clusterId: c.id, token: t })}>
                          Revoke<span className="vh"> {t.id}</span>
                        </button>
                      )}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
        {operator && (
          <div className="cl-b">
            <IssueJoinToken clusterId={c.id} clusterName={c.name} />
          </div>
        )}
      </section>
      <section className="panel dz" aria-labelledby="det-h">
        <div className="ph">
          <h2 id="det-h">{gone ? "Delete record" : "Detach"}</h2>
        </div>
        <div className="cl-b dz-b">
          <p>
            {gone
              ? "Deletes this cluster's configuration and history from minosd."
              : "Removes the agent from the cluster. The cluster keeps running."}
          </p>
          <Link className="btn danger" to={`/clusters?wizard=remove&cluster=${encodeURIComponent(c.id)}`}>
            <Icon name="log-out" />
            {gone ? "Delete record…" : `Detach ${c.name}…`}
          </Link>
        </div>
      </section>
      {revoking && revoking.clusterId === c.id && (
        <Confirm
          title={`Revoke join token ${revoking.token.id}?`}
          text="The token stops working immediately. A connected agent is not affected."
          action="Revoke"
          onCancel={() => setRevoking(null)}
          onConfirm={async () => {
            await deleteJoinToken(revoking.clusterId, revoking.token.id);
            setRevoking(null);
            void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).includes(`/clusters/${revoking.clusterId}/join-tokens`) });
          }}
        />
      )}
    </div>
  );
}
