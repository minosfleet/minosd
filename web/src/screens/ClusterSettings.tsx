// A cluster's settings (ADR 0088): the fields Talos
// lets the manage mode change without a reboot, in sections, each with the
// value its agent read where the type says no secret can be in it, or only
// "set", on how many machines, and where they differ. Edits gather in a
// draft; "Review N changes" shows where each goes (SettingsReview), saved
// through the intent's own API, and applied from the Intent tab as any
// version is. A value not shown is replaced by writing a
// new one: the old one is never seen here.

import { useQuery } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link } from "react-router";

import { getGetClusterSettingsQueryOptions } from "../api/gen/minosd";
import type { Cluster, Setting, SettingKind } from "../api/gen/minosd.schemas";
import { canOperate } from "../lib/applyStart";
import { ago, plural } from "../lib/format";
import { editable, rowName, sectionTitle, type Draft } from "../lib/settings";
import { useOnceTrue } from "../lib/roles";
import { modeWord } from "../lib/tone";
import { useNow } from "../lib/useNow";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useDraftGuard } from "../ui/draftGuard";
import { LeadSection } from "../ui/lead";
import { PageHead } from "../ui/head";
import { useClusterMachines } from "../ui/clusterMachines";
import { useIntent } from "../ui/intent";
import { Alert } from "../ui/parts";
import { Icon } from "../shell/icons";
import { SettingsReview } from "./SettingsReview";
import "../styles/cluster.css";

export default function ClusterSettings() {
  return (
    <ClusterFrame>
      {(c) => (
        <div className="stack">
          <LeadSection c={c} />
          <Settings c={c} />
        </div>
      )}
    </ClusterFrame>
  );
}

const HIDDEN: Partial<Record<SettingKind, string>> = { text: "set · not shown", list: "set · not shown", secret: "a secret · not compared" };

function Settings({ c }: { c: Cluster }) {
  const q = useQuery(getGetClusterSettingsQueryOptions(c.id));
  const fleet = useClusterMachines(c.id, Boolean(c.observed));
  const names = fleet.hostnames;
  const now = useNow();
  const [draft, setDraft] = useState<Draft>(new Map());
  const [editing, setEditing] = useState<string | null>(null);
  const [reviewing, setReviewing] = useState(false);
  const [text, setText] = useState("");
  // Text typed into an open field and not kept in the draft yet.
  const [typed, setTyped] = useState(false);
  const manage = c.attachment.mode === "manage";
  // The buttons once shown stay, with the draft, when the role is read again and is lower: the hub refuses the save.
  const operator = useOnceTrue(canOperate(useQuery(meQuery()).data, c.id));
  // An edit is a change of the configuration: without one it has nowhere to go.
  const none = useIntent(c.id).state === "none";
  const mayEdit = manage && operator && !none;
  const guard = useDraftGuard(draft.size > 0 || typed);
  const s = q.data;
  // A read that fails later keeps the draft and what is being typed, and is said in a line.
  if (q.isError && !s) {
    return <Alert tone="err" title="The settings could not be read." />;
  }
  if (!s) {
    return <p className="note dim">Reading…</p>;
  }
  if (s.read === "notReported" && c.attachment.state === "pending") {
    return (
      <Alert tone="info" title="No agent has joined yet">
        <p>
          The settings are read by the agent: they show here after its first report. <Link to={`/clusters/${c.id}/attachment`}>Attachment</Link> has the steps to attach the cluster.
        </p>
      </Alert>
    );
  }
  if (s.read === "notReported") {
    return (
      <Alert tone="info" title="No settings from this agent">
        <p>The agent sends no settings: update it (minosctl manage, or attach again).</p>
      </Alert>
    );
  }
  const close = () => {
    setEditing(null);
    setTyped(false);
  };
  const keep = (st: Setting, value: string) => {
    const n = new Map(draft);
    n.set(st.document + " " + st.path, { document: st.document, path: st.path, kind: st.kind, value });
    setDraft(n);
    close();
  };
  const filter = text.trim().toLowerCase();
  const sections = s.sections
    .map((sec) => ({ ...sec, settings: sec.settings.filter((st) => !filter || rowName(sec.name, st.path).toLowerCase().includes(filter) || (st.variants[0]?.value ?? "").toLowerCase().includes(filter)) }))
    .filter((sec) => sec.settings.length);
  const fields = s.sections.reduce((n, sec) => n + sec.settings.length, 0);
  return (
    <div className="stack">
      {guard.question}
      {q.isError && (
        <p className="note stale" role="status">
          The hub did not answer the last read ({String(q.error.message)}): what is shown may be out of date.
        </p>
      )}
      {draft.size > 0 && (
        <Alert
          tone="info"
          title={`${plural(draft.size, "unsaved change")}`}
          action={
            <button type="button" className="btn" onClick={() => (setDraft(new Map()), setReviewing(false))}>
              Discard
            </button>
          }
        >
          <p>Review shows them, and the machines each goes to, before anything is saved or applied.</p>
        </Alert>
      )}
      {reviewing && draft.size > 0 ? (
        <SettingsReview
          c={c}
          draft={draft}
          settings={new Map(s.sections.flatMap((sec) => sec.settings.map((st) => [st.document + " " + st.path, st])))}
          read={s.machines}
          notRead={s.notRead}
          fleet={fleet}
          onSaved={(saved) => setDraft((d) => new Map([...d].filter(([k]) => !saved.includes(k))))}
          onBack={() => setReviewing(false)}
        />
      ) : null}
      <section className="panel" aria-labelledby="st-h">
        <PageHead
          badge={<span className="tag">{modeWord(c.attachment.mode)}</span>}
          facts={`node labels, annotations and taints · read ${ago(s.observedAt, now)} ago from ${plural(s.machines, "machine")}${s.notRead.length > 0 ? ` · ${s.notRead.length} not read` : ""}${s.tooMany ? " · more than are shown" : ""}`}
          actions={
            mayEdit && (
              <button type="button" className="btn primary" disabled={draft.size === 0} onClick={() => setReviewing(true)}>
                Review {draft.size} changes
              </button>
            )
          }
        />
        <div className="ph">
          <h2 id="st-h">Changed without a reboot</h2>
        </div>
        <div className="toolbar">
          <div className="fld">
            <Icon name="search" />
            <input className="filter" value={text} onChange={(e) => setText(e.target.value)} placeholder="Filter keys and values" aria-label="Filter keys and values" spellCheck={false} autoComplete="off" />
          </div>
          <span className="sp" />
          <span className="count">{plural(fields, "field")}</span>
        </div>
        {!manage ? <p className="cl-note dim">Changing them needs the manage mode.</p> : !operator ? <p className="cl-note dim">Your role views only: an operator of the cluster changes them.</p> : none ? (
          <p className="cl-note dim">
            Changing them needs a configuration: <Link to={`/clusters/${c.id}/intent`}>import the cluster first</Link>.
          </p>
        ) : null}
        {sections.map((sec) => (
          <div key={sec.name} className="st-s">
            <h3>{sectionTitle(sec.name)}</h3>
            <table className="t" aria-label={sectionTitle(sec.name)}>
              <colgroup>
                <col style={{ width: "34%" }} />
                <col />
                <col />
                <col style={{ width: "120px" }} />
              </colgroup>
              <thead>
                <tr>
                  <th>Key</th>
                  <th>Value</th>
                  <th>On machines</th>
                  <th className="r">
                    <span className="vh">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {sec.settings.map((st) => {
                  const k = st.document + " " + st.path;
                  const d = draft.get(k);
                  const first = st.variants[0];
                  const odd = st.variants.slice(1).flatMap((v) => v.machineIds.map((id) => names.get(id) ?? id));
                  return (
                    <tr key={k} data-row className={d ? "new" : undefined}>
                      <td className="mono">{rowName(sec.name, st.path)}</td>
                      <td className={first?.value === undefined ? "dim" : "mono"}>
                        {d ? <b>{d.value}</b> : (first?.value ?? (editing === k ? null : HIDDEN[st.kind]))}
                        {d && <span className="tag acc">new · unsaved</span>}
                        {editing === k ? <Edit st={st} onKeep={(v) => keep(st, v)} onCancel={close} onTyped={setTyped} /> : null}
                      </td>
                      <td>
                        {st.machines === s.machines ? `all ${st.machines}` : `${st.machines} of ${s.machines}`}
                        {st.differs > 0 ? (
                          <span className="warn small" title={odd.join(", ")}>
                            {" "}
                            · differs on {st.differs}
                          </span>
                        ) : st.kind !== "secret" && st.machines > 1 ? (
                          <span className="dim"> · same</span>
                        ) : null}
                      </td>
                      <td className="r">
                        {mayEdit && editable(st) && editing !== k ? (
                          <button type="button" className="btn sm" onClick={() => (setEditing(k), setTyped(false))}>
                            {first?.value === undefined ? "Replace" : "Edit"}
                          </button>
                        ) : mayEdit && !editable(st) ? (
                          <span className="dim">not editable</span>
                        ) : null}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ))}
        <div className="pf">
          <Icon name="info" />
          Fields Talos changes only with a reboot are not here.
        </div>
      </section>
    </div>
  );
}

function Edit({ st, onKeep, onCancel, onTyped }: { st: Setting; onKeep(v: string): void; onCancel(): void; onTyped(on: boolean): void }) {
  const [was] = useState(st.variants[0]?.value ?? "");
  const [v, setText] = useState(was);
  const setV = (x: string) => {
    setText(x);
    onTyped(x !== was);
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (v.trim() !== "") {
      onKeep(v.trim());
    }
  };
  return (
    <form onSubmit={submit} onKeyDown={(e) => e.key === "Escape" && onCancel()}>
      {st.kind === "bool" ? (
        <select aria-label="New value" value={v} onChange={(e) => setV(e.target.value)} autoFocus>
          <option>true</option>
          <option>false</option>
        </select>
      ) : (
        <input className="filter plain" aria-label="New value" value={v} onChange={(e) => setV(e.target.value)} autoFocus autoComplete="off" spellCheck={false} />
      )}{" "}
      <button type="submit" className="btn sm">
        Keep
      </button>
    </form>
  );
}
