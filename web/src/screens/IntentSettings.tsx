/**
 * The configuration page's Settings view, loaded on demand (ADR 0215): the parts of the version in
 * the order they take effect, and the chosen part's text, folded under one line.
 */
import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";
import { getListApplyRequestsQueryOptions, getListMachinesQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, IntentLayer, IntentLayerMatch, IntentPathSummary, Machine } from "../api/gen/minosd.schemas";
import { canOperate, blocked, isOpen, metadataOnly, stoppedOn } from "../lib/applyStart";
import { ROLE_WHY } from "../lib/roles";
import { Gated } from "../ui/gated";
import { ago, count, plural, utc } from "../lib/format";
import { streamLostAt } from "../lib/stream";
import { isLive, viewState } from "../lib/tone";
import { readFailureWords } from "../lib/readfailure";
import { useNow } from "../lib/useNow";
import { loadFiles, withFiles } from "../lib/minosctl";
import { isOff, reasonWords, states, worstOf } from "../lib/intent";
import { declaredFor, inOrder, keysText, type Part, labelsText, matchedWords, partKey, partStates, rankOf, reaches, roleWords, targetWords } from "../lib/layers";
import { Icon } from "../shell/icons";
import { useScreenKey } from "../shell/keys";
import { meQuery } from "../shell/session";
import { ApplyButton, applyingRow, ConfirmApply, invalidEverywhere } from "../ui/applyConfirm";
import { Who } from "../ui/who";
import { Cmds, TERMINAL } from "../ui/cluster";
import { Rows } from "../ui/bits";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { CodeLines } from "../ui/code";
import { isRendered, Rendering } from "../ui/rendering";
import { PartLine, useIntent, useIntentLayers, useIntentPaths, useIntentReports } from "../ui/intent";
import { StateBadge } from "../ui/page";
import { Alert, Card, Details, RowMenu } from "../ui/parts";
import { DESCRIBED_WHY, DescriptionCard, DownloadFiles, useDescription } from "../ui/description";
import { useValidation, ValidationLine } from "../ui/validate";
import { configLine, type Line, type LineKind } from "../lib/cfgline";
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
    <Card title={`Parts of version ${p.intent.version}`} actions={
        <span className="dim" data-row>
          {plural(p.parts.length, "part")} · {plural(p.items.length, "path")}
        </span>
      }>
      <table className="t tall parts" aria-label="Parts, in the order they take effect">
        <thead>
          <tr>
            <th className="w-rk">Rank</th>
            <th className="w-pt">Part</th>
            <th className="w-tg">Target</th>
            <th>Against the machines</th>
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
                  <span className={on ? "rk on" : "rk"}>{part.rank}</span>
                </td>
                <td className="pc">
                  <button type="button" className="lnk pn" onClick={() => p.onChoose(part.key)} aria-pressed={on}>
                    {part.name}
                  </button>
                  <span className="sub">{l ? plural(n, "path") : p.intent.patches || n > 0 ? `the cluster's text · ${plural(n, "path")}` : "no text: the parts carry the configuration"}</span>
                </td>
                <td>
                  {target}
                  <span className="sub">{reach}</span>
                </td>
                <td>
                  {l?.refused ? (
                    <StateBadge tone="crit" word={`refused: ${reasonWords(l.refused[0]?.reason ?? "")}`} />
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
                    label={`More for ${part.name}`}
                    items={[
                      { label: "Show its text", onSelect: () => p.onChoose(part.key) },
                      l ? { label: "Edit the layer", onSelect: () => p.onLayer(l.id) } : { label: "Edit the base", to: `/clusters/${p.c.id}/intent/edit` },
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
  // A text of the whole form is not validated as patches: the hub checked it when it was saved.
  const whole = intent.form === "whole";
  const { v } = useValidation(c.id, whole ? "" : text, l?.target);
  const lines = text ? text.replace(/\n$/, "").split("\n").length : 0;
  return (
    <Card
      title={
        <>
          {part.name} <span className="dim">text of version {intent.version}</span>
        </>
      }
      actions={
        hidden && !text ? undefined : l ? (
          <button type="button" className="btn sm" onClick={() => onLayer(l.id)} aria-label={`Edit the patch of ${part.name}`}>
            Edit layer
          </button>
        ) : (
          <Link className="btn sm" to={`/clusters/${c.id}/intent/edit`}>
            Edit text
          </Link>
        )
      }
      footer={
        <>
          {whole ? <span className="dim">checked when saved</span> : <ValidationLine v={v} />}
          <span className="sp" />
          <span data-row>{plural(lines, "line")} · YAML</span>
        </>
      }
    >
      <div className="fileh">
        <Icon name="file-text" />
        <b>{l ? "layer" : "base"}</b>
        <span className="dim">for {l ? targetWords(l.target).toLowerCase() : "all machines"}</span>
        <span className="vv" data-row>
          rank {part.rank} · <b>v{intent.version}</b>
        </span>
      </div>
      {l?.refused || (!l && intent.refused) ? (
        <p className="wy body">This hub refuses this text ({reasonWords((l?.refused ?? intent.refused)?.[0]?.reason ?? "")}): replace it.</p>
      ) : hidden && !text ? (
        <p className="body dim">Only operators and admins of this cluster read the text. Its paths and states are under Differences.</p>
      ) : text ? (
        <CodeLines text={text} label={`The text of ${part.name}`} kept={whole} />
      ) : (
        <p className="body dim">No text: the parts carry the configuration.</p>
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
    ? `${parts.map((x) => x.name).join(" · ")} · shown to operators`
    : `${parts.map((x) => `${x.name} ${count(lines(x.layer ? x.layer.patches : intent.patches))}`).join(" · ")} lines`;
  return (
    <details className="tfold" open={on} onToggle={(e) => setOn(e.currentTarget.open)}>
      <summary>
        <b>Text of the parts</b>
        <span className="dim" data-row>
          {counts}
        </span>
      </summary>
      <div className="tfold-b">{children}</div>
    </details>
  );
}
