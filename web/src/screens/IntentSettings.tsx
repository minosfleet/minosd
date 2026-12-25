/**
 * The configuration page's Settings view, loaded on demand (ADR 0215): the parts of the version in
 * the order they take effect, and the chosen part's text, folded under one line.
 */
import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import type { Cluster, ClusterIntent, IntentPathSummary, Machine } from "../api/gen/minosd.schemas";
import { count, plural, utc } from "../lib/format";
import { reasonWords } from "../lib/intent";
import { type Part, partKey, partStates } from "../lib/layers";
import { Who } from "../ui/who";
import { CodeLines } from "../ui/code";
import { PartLine } from "../ui/intent";
import { StateBadge } from "../ui/page";
import { Card, RowMenu } from "../ui/parts";
import { useValidation, ValidationLine } from "../ui/validate";
import { targetCell } from "../ui/target";

export default function Settings(p: {
  c: Cluster;
  intent: ClusterIntent;
  parts: Part[];
  chosen: Part;
  items: IntentPathSummary[];
  pstates: ReturnType<typeof partStates> | undefined;
  machines: Machine[];
  onChoose(key: string): void;
  onLayer(id: string): void;
  operator: boolean;
  /** The text starts open: a part was named in the address, or the intent is not in the whole form. */
  open: boolean;
}) {
  return (
    <TextFold intent={p.intent} parts={p.parts} hidden={!p.operator} open={p.open}>
      <Parts c={p.c} intent={p.intent} parts={p.parts} chosen={p.chosen} items={p.items} pstates={p.pstates} machines={p.machines} onChoose={p.onChoose} onLayer={p.onLayer} />
      <PartText c={p.c} intent={p.intent} part={p.chosen} onLayer={p.onLayer} hidden={!p.operator} />
    </TextFold>
  );
}

/** The parts of the version in the order they take effect; a row chooses the part whose text is shown below. */
function Parts(p: {
  c: Cluster;
  intent: ClusterIntent;
  parts: Part[];
  chosen: Part;
  items: IntentPathSummary[];
  pstates: ReturnType<typeof partStates> | undefined;
  machines: Machine[];
  onChoose(key: string): void;
  onLayer(id: string): void;
}) {
  const name = (id: string) => p.machines.find((m) => m.id === id)?.hostname ?? id;
  return (
    <Card title="Patches" actions={
        <span className="dim" data-row>
          {plural(p.parts.length, "patch", "patches")}, {plural(p.items.length, "field")}
        </span>
      }>
      <table className="t tall parts" aria-label="Patches by priority">
        <thead>
          <tr>
            <th className="w-rk" title="When patches set the same field, the highest priority wins.">
              Priority
            </th>
            <th className="w-pt">Patch</th>
            <th className="w-tg">Applies to</th>
            <th>State</th>
            <th className="w-sv">Saved</th>
            <th className="w-mn">
              <span className="vh">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody data-row>
          {p.parts.map((part) => {
            const l = part.layer;
            const n = p.items.filter((x) => partKey(x) === part.key).length;
            const [target, reach] = targetCell(l, p.machines, name);
            const on = part.key === p.chosen.key;
            const s = p.pstates?.get(part.key);
            return (
              <tr key={part.key || "base"} className={on ? "on" : undefined} aria-current={on ? "true" : undefined} onClick={() => p.onChoose(part.key)}>
                <td>
                  <span className={on ? "rk on" : "rk"}>
                    <span className="nb">{part.rank}</span>
                  </span>
                </td>
                <td className="pc">
                  <button type="button" className="lnk pn" onClick={() => p.onChoose(part.key)} aria-pressed={on}>
                    {part.name}
                  </button>
                  <span className="sub">{l || p.intent.patches || n > 0 ? plural(n, "field") : "Empty"}</span>
                </td>
                <td>
                  {target}
                  <span className="sub">{reach}</span>
                </td>
                <td>
                  {l?.refused ? (
                    <StateBadge tone="crit" word="Invalid" />
                  ) : !l && !p.intent.patches && n === 0 ? (
                    <span className="dim">—</span>
                  ) : (
                    <PartLine s={s} />
                  )}
                </td>
                <td className="sv">
                  <span data-row>{utc((l ?? p.intent).savedAt).slice(0, 10)}</span>
                  <span className="sub">
                    <span data-row>{utc((l ?? p.intent).savedAt).slice(11, 16)}</span> · <Who a={(l ?? p.intent).savedBy} compact />
                  </span>
                </td>
                <td onClick={(e) => e.stopPropagation()}>
                  <RowMenu
                    label={`Actions for ${part.name}`}
                    items={[
                      { label: "View YAML", onSelect: () => p.onChoose(part.key) },
                      // The files lead: no Edit here either.
                      ...(p.intent.descriptionVersion !== undefined ? [] : [l ? { label: "Edit", onSelect: () => p.onLayer(l.id) } : { label: "Edit", to: `/clusters/${p.c.id}/intent/edit` }]),
                    ]}
                  />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </Card>
  );
}

/**
 * The chosen part's text with its line numbers, and the hub's validation of it at its footer. hidden:
 * the caller is not an operator of the cluster, and the hub gives a viewer no text.
 */
function PartText({ c, intent, part, onLayer, hidden }: { c: Cluster; intent: ClusterIntent; part: Part; onLayer(id: string): void; hidden: boolean }) {
  const l = part.layer;
  const text = (l ? l.patches : intent.patches) ?? "";
  const { v } = useValidation(c.id, text, l?.target, undefined, l?.id);
  const lines = text ? text.replace(/\n$/, "").split("\n").length : 0;
  return (
    <Card
      title={
        <>
          {part.name} <span className="dim">version {intent.version}</span>
        </>
      }
      actions={
        // The files lead: the way to change this text is the files, so no Edit.
        intent.descriptionVersion !== undefined || (hidden && !text) ? undefined : l ? (
          <button type="button" className="btn sm" onClick={() => onLayer(l.id)} aria-label={`Edit the patch of ${part.name}`}>
            Edit
          </button>
        ) : (
          <Link className="btn sm" to={`/clusters/${c.id}/intent/edit`}>
            Edit
          </Link>
        )
      }
      footer={
        <>
          <ValidationLine v={v} />
          <span className="sp" />
          <span data-row>{plural(lines, "line")} · YAML</span>
        </>
      }
    >
      {l?.refused || (!l && intent.refused) ? (
        <p className="wy body">Invalid: {reasonWords((l?.refused ?? intent.refused)?.[0]?.reason ?? "")}</p>
      ) : hidden && !text ? (
        <p className="body dim">Requires the operator role</p>
      ) : text ? (
        <CodeLines text={text} label={`YAML of ${part.name}`} kept />
      ) : (
        <p className="body dim">Empty</p>
      )}
    </Card>
  );
}

/** The parts and the chosen part's text, folded under one line that counts each part's lines. */
function TextFold({ intent, parts, open, hidden, children }: { intent: ClusterIntent; parts: Part[]; open: boolean; hidden: boolean; children: ReactNode }) {
  const [on, setOn] = useState(open);
  const lines = (t: string | undefined) => (t ? t.replace(/\n$/, "").split("\n").length : 0);
  // A viewer is given no text: no line is counted, since "0 lines" would say the parts are empty.
  const counts = hidden
    ? `${parts.map((x) => x.name).join(" · ")} · requires the operator role`
    : `${parts.map((x) => `${x.name} ${count(lines(x.layer ? x.layer.patches : intent.patches))}`).join(" · ")} lines`;
  return (
    <details className="tfold" open={on} onToggle={(e) => setOn(e.currentTarget.open)}>
      <summary>
        <b>Patches and YAML</b>
        <span className="dim" data-row>
          {counts}
        </span>
      </summary>
      <div className="tfold-b">{children}</div>
    </details>
  );
}
