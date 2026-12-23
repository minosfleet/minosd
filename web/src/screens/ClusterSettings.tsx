// A cluster's settings (ADR 0088): the fields Talos
// lets the manage mode change without a reboot, in sections, each with the
// value its agent read where the type says no secret can be in it, or only
// "set", on how many machines, and where they differ. Edits gather in a
// draft; "Review N changes" shows them as one patch, saved into the cluster's
// text or a chosen layer through the intent's own API, and applied from the
// Intent tab as any version is. A value not shown is replaced by writing a
// new one: the old one is never seen here.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link } from "react-router";

import { ApiError, describedClusterText, intentTooLargeText, isDescribedCluster, isIntentTooLarge } from "../api/fetcher";
import {
  createClusterIntent,
  editClusterIntent,
  editIntentLayer,
  getGetClusterIntentQueryOptions,
  getGetClusterSettingsQueryOptions,
  getListIntentLayersQueryOptions,
} from "../api/gen/minosd";
import type { Cluster, Setting, SettingKind } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { ago, plural } from "../lib/format";
import { draftEdits, draftPatch, editable, rowName, sectionTitle, type Draft } from "../lib/settings";
import { useOnceTrue } from "../lib/roles";
import { modeWord } from "../lib/tone";
import { useNow } from "../lib/useNow";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useDraftGuard } from "../ui/draftGuard";
import { LeadSection } from "../ui/lead";
import { PageHead } from "../ui/head";
import { useClusterMachines } from "../ui/clusterMachines";
import { Alert } from "../ui/parts";
import { SaveStopsApply } from "../ui/saveStops";
import { Icon } from "../shell/icons";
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
  const names = useClusterMachines(c.id, Boolean(c.observed)).hostnames;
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
  const mayEdit = manage && operator;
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
          <p>Review shows them as one patch of the declared configuration before anything is saved or applied.</p>
        </Alert>
      )}
      {reviewing && draft.size > 0 ? <Review c={c} draft={draft} onDone={() => (setDraft(new Map()), setReviewing(false))} onBack={() => setReviewing(false)} /> : null}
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
        {!manage ? <p className="cl-note dim">Changing them needs the manage mode.</p> : !operator ? <p className="cl-note dim">Your role views only: an operator of the cluster changes them.</p> : null}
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

function Review({ c, draft, onDone, onBack }: { c: Cluster; draft: Draft; onDone(): void; onBack(): void }) {
  const client = useQueryClient();
  const layers = useQuery(getListIntentLayersQueryOptions(c.id));
  const [into, setInto] = useState("");
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState<string | null>(null);
  const patch = draftPatch(draft);
  const save = async () => {
    setBusy(true);
    setSaid(null);
    try {
      // The hub merges the edits into the one document of their kind of the
      // part chosen, with every check of a save; the console writes no text.
      const body = { edits: draftEdits(draft) };
      if (into) {
        const l = layers.data?.items.find((x) => x.id === into);
        if (!l) {
          throw new Error("gone");
        }
        await editIntentLayer(c.id, l.id, body, { headers: { "If-Match": `"${l.etag}"` } });
      } else {
        let base = await client.fetchQuery({ ...getGetClusterIntentQueryOptions(c.id), staleTime: 0 }).catch((e: unknown) => {
          if (e instanceof ApiError && e.status === 404) {
            return null;
          }
          throw e;
        });
        if (base?.refused) {
          throw new Error("refused");
        }
        // A cluster without an intent declares one with no text first.
        base ??= await createClusterIntent(c.id, {}, { headers: { "Idempotency-Key": crypto.randomUUID() } });
        await editClusterIntent(c.id, body, { headers: { "If-Match": `"${base.etag}"` } });
      }
      await client.invalidateQueries({ predicate: (x) => String(x.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
      onDone();
    } catch (e) {
      setSaid(
        isDescribedCluster(e)
          ? `Not saved: ${describedClusterText}.`
          : e instanceof ApiError && e.status === 422
            ? "The hub refused the text: see the paths in the Configuration editor."
            : e instanceof ApiError && e.status === 412
              ? "The text changed meanwhile: review again."
              : e instanceof Error && e.message === "refused"
                ? "The cluster's text is refused: replace it under Configuration first."
                : e instanceof Error && e.message === "gone"
                  ? "Not saved: the layer chosen is no longer there. Choose again."
                  : `Not saved: ${isIntentTooLarge(e) ? intentTooLargeText : failure(e)}.`,
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="panel st-rv" aria-label="Review">
      <pre className="diffl">{patch}</pre>
      <label>
        Save into{" "}
        <select value={into} onChange={(e) => setInto(e.target.value)}>
          <option value="">the cluster's text</option>
          {(layers.data?.items ?? [])
            .filter((l) => l.patches)
            .map((l) => (
              <option key={l.id} value={l.id}>
                layer {l.target.kind} {"role" in l.target ? String(l.target.role) : l.id}
              </option>
            ))}
        </select>
      </label>{" "}
      <SaveStopsApply clusterId={c.id} />
      <button type="button" className="btn primary" disabled={busy} onClick={() => void save()}>
        Save
      </button>{" "}
      <button type="button" className="btn" onClick={onBack}>
        Back
      </button>
      {said ? <p role="alert">{said}</p> : <p className="dim small">Then apply it from <Link to={`/clusters/${c.id}/intent`}>Configuration</Link>.</p>}
    </section>
  );
}
