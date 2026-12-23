// A targeted layer of a cluster's intent: its target, its text with the
// hub's validation as it is typed, Save, and Delete. On a machine's Patches
// tab it is a right-side panel, "Patch this machine": the target is that
// machine and its own layer is the one edited. On the cluster's Intent tab it
// is the edit mode of any layer or a new one, inline
// (screens/ClusterIntentLayer.tsx). On a cluster that manages, the machine's
// panel also applies: "Save and apply" saves the layer, which gives the
// intent its next version, and asks for an apply request of that version
// limited to this machine. On an observed cluster nothing of applying is
// shown: saving changes no node.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useNavigate } from "react-router";

import { ApiError, describedClusterText, intentTooLargeText, isDescribedCluster, isIntentTooLarge } from "../api/fetcher";
import {
  createApplyRequest,
  createIntentLayer,
  deleteIntentLayer,
  getGetApplyRequestQueryKey,
  getGetClusterIntentQueryOptions,
  getGetIntentLayerQueryOptions,
  getGetMachineIntentReportQueryOptions,
  getListMachinesQueryOptions,
  replaceIntentLayer,
} from "../api/gen/minosd";
import type { Cluster, IntentLayer, IntentLayerMatch, IntentLayerMatched, IntentLayerTarget, IntentRefusedPart, MachineRole } from "../api/gen/minosd.schemas";
import { blocked, canOperate, failure } from "../lib/applyStart";
import { useOnceTrue } from "../lib/roles";
import { ResumeLink } from "../ui/ManageSwitch";
import { plural } from "../lib/format";
import { checkedForm, textFormatted } from "../lib/intent";
import { labelsText, machineLayer, matchedWords, parseLabels, roleWords, targetWords } from "../lib/layers";
import { useScreenKey } from "../shell/keys";
import { meQuery } from "../shell/session";
import { Confirm, Dialog } from "../ui/Dialog";
import { useDraftGuard } from "../ui/draftGuard";
import { Card } from "../ui/parts";
import { PageHead } from "../ui/head";
import { useIntentLayers } from "../ui/intent";
import { useFormat } from "../ui/format";
import { isWhole } from "../lib/intentform";
import { PatchText, type EditorHandle } from "../ui/lazyText";
import { errorsOf, Problems, selectLine, useValidation, type Validation } from "../ui/validation";
import { SaveStopsApply } from "../ui/saveStops";

export interface PanelMachine {
  id: string;
  hostname: string;
  role: MachineRole;
}

/** Whether this browser names the command key Cmd. */
const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

export default function LayerPanel(p: { c: Cluster; layerId?: string; machine?: PanelMachine; inline?: boolean; onClose(): void }) {
  // The words follow the form: a whole-form configuration has parts, a patches one has patches.
  const intent = useQuery({ ...getGetClusterIntentQueryOptions(p.c.id), retry: false });
  const word = isWhole(intent.data) ? "part" : "patch";
  const title = p.machine ? (word === "part" ? `Part for ${p.machine.hostname}` : `Patch ${p.machine.hostname}`) : p.layerId && p.layerId !== "new" ? `Edit a ${word}` : `Add a ${word}`;
  // Typed text that is not saved keeps the panel open on Esc and a click outside; the ✕ drops it.
  const [dirty, setDirtyState] = useState(false);
  const [asked, setAsked] = useState(false);
  // Text saved, or typed back to what was saved: a later Cancel asks again.
  const setDirty = useCallback((d: boolean) => {
    setDirtyState(d);
    if (!d) {
      setAsked(false);
    }
  }, []);
  // A viewer reads no text of a patch and changes none: the panel says who does, and offers no editor.
  const who = useQuery(meQuery());
  // An editor once shown stays, with its text, when the role is read again and is lower.
  const edited = useOnceTrue(who.data !== undefined && canOperate(who.data, p.c.id));
  const viewOnly = who.data !== undefined && !edited;
  const body = viewOnly ? (
    <p className="note" role="note">
      Your role reads this cluster and does not change it: an operator of {p.c.name} adds, edits and deletes {word === "part" ? "parts" : "patches"}, and reads their text.
    </p>
  ) : p.machine ? <ForMachine c={p.c} m={p.machine} onClose={p.onClose} onDirty={setDirty} /> : <ForId c={p.c} id={p.layerId ?? "new"} onClose={p.onClose} onDirty={setDirty} />;
  // Inline, Esc goes back to the tab unless typed text would be lost; Cancel with typed text asks
  // once, then drops it.
  useScreenKey("Escape", () => (dirty ? undefined : p.onClose()), { enabled: Boolean(p.inline) });
  const cancel = () => (dirty && !asked ? setAsked(true) : p.onClose());
  // Inline, the text is in the page: a link, a key of the console or closing the tab asks first.
  const guard = useDraftGuard(dirty && Boolean(p.inline), "Your text of the patch is not saved.");
  if (p.inline) {
    return (
      <>
      {guard.question}
      <PageHead title={title} trail={[{ label: title }]} />
      <Card
        title="The patch"
        icon="file-text"
        className="lpc"
        actions={
          <>
            {dirty && asked && (
              <span className="dim small" role="alert">
                Your text is not saved.
              </span>
            )}
            <button type="button" className="btn sm" onClick={cancel}>
              {dirty && asked ? "Drop the text" : "Cancel"}
            </button>
          </>
        }
      >
        <div className="body">{body}</div>
      </Card>
      </>
    );
  }
  return (
    <Dialog title={title} panel wide onClose={p.onClose} keep={dirty ? "Your text is not saved. Close with ✕ to drop it." : undefined}>
      {body}
    </Dialog>
  );
}

function ForMachine({ c, m, onClose, onDirty }: { c: Cluster; m: PanelMachine; onClose(): void; onDirty(d: boolean): void }) {
  const layers = useIntentLayers(c.id);
  // The layer read first stays: a read in the background does not replace the text typed here.
  const [first, setFirst] = useState<{ layer: IntentLayer | undefined } | null>(null);
  if (!first && layers.data) {
    setFirst({ layer: machineLayer(layers.data.items, m.id) });
  }
  if (first) {
    return <Editor c={c} base={first.layer} machine={m} onClose={onClose} onDirty={onDirty} />;
  }
  return layers.isError ? <p className="note">The patches were not read: {failure(layers.error)}.</p> : <p className="note dim">Loading…</p>;
}

function ForId({ c, id, onClose, onDirty }: { c: Cluster; id: string; onClose(): void; onDirty(d: boolean): void }) {
  const read = useQuery({ ...getGetIntentLayerQueryOptions(c.id, id), enabled: id !== "new" });
  // A new patch starts on a role that has no layer yet: the layers are read first.
  const layers = useIntentLayers(c.id);
  const [first, setFirst] = useState<{ layer: IntentLayer | undefined; initial?: Form } | null>(null);
  if (!first && id === "new" && (layers.data || layers.isError)) {
    setFirst({ layer: undefined, initial: newForm(layers.data?.items ?? []) });
  }
  if (!first && read.data) {
    setFirst({ layer: read.data });
  }
  if (first) {
    return <Editor c={c} base={first.layer} initial={first.initial} onClose={onClose} onDirty={onDirty} />;
  }
  if (read.isError) {
    return <p className="note">{read.error instanceof ApiError && read.error.status === 404 ? "The hub has no such patch: it was deleted." : `The patch was not read: ${failure(read.error)}.`}</p>;
  }
  return <p className="note dim">Loading…</p>;
}

/** What the last save or apply came to. */
type Outcome =
  | { kind: "refused"; parts: IntentRefusedPart[] }
  | { kind: "moved" }
  | { kind: "notDeleted" }
  | { kind: "failed"; text: string }
  | { kind: "notApplied"; version: number; text: string }
  | { kind: "unseen" }
  | null;

/** A save that did not go through, in words; never the hub's detail of a refused text. */
function outcomeOf(e: unknown): Outcome {
  if (e instanceof ApiError) {
    const refused = (e.problem as { refused?: IntentRefusedPart[] } | undefined)?.refused;
    if (e.status === 422 && Array.isArray(refused) && refused.length) {
      return { kind: "refused", parts: refused };
    }
    if (e.status === 412) {
      return { kind: "moved" };
    }
    if (isDescribedCluster(e)) {
      return { kind: "failed", text: describedClusterText };
    }
    if (isIntentTooLarge(e)) {
      return { kind: "failed", text: intentTooLargeText };
    }
    if (e.status === 409) {
      return { kind: "failed", text: "the cluster holds as many patches as it may (100), their texts would pass 1 MiB, or it has no configuration any more" };
    }
    if (e.status === 422) {
      return { kind: "failed", text: "the hub refused the target: the machine is no longer in the cluster, or the labels are not valid" };
    }
  }
  return { kind: "failed", text: failure(e) };
}

/**
 * The target a form gives, or null while it is not one. A target the form
 * cannot write (a machine named by its keys, or a kind this console does not
 * know) is kept as it is: the panel then edits only the text.
 */
type Form = { kind: "role"; role: MachineRole } | { kind: "labels"; text: string } | { kind: "machine"; machineId: string } | { kind: "kept"; target: IntentLayerTarget };

function formOf(t: IntentLayerTarget | undefined): Form {
  if (!t) {
    return { kind: "role", role: "worker" };
  }
  switch (t.kind) {
    case "role":
      return { kind: "role", role: t.role };
    case "labels":
      return { kind: "labels", text: labelsText(t.labels) };
    case "machine":
      return { kind: "machine", machineId: t.machineId };
    default:
      return { kind: "kept", target: t };
  }
}

/** The target a new patch starts on: workers, else control planes, while that role has no layer; else one machine, to be chosen. */
export function newForm(layers: readonly Pick<IntentLayer, "target">[]): Form {
  const has = (role: MachineRole) => layers.some((l) => l.target.kind === "role" && (l.target as { role: string }).role === role);
  if (!has("worker")) {
    return { kind: "role", role: "worker" };
  }
  return has("controlplane") ? { kind: "machine", machineId: "" } : { kind: "role", role: "controlplane" };
}

function targetOf(f: Form): IntentLayerTarget | null {
  switch (f.kind) {
    case "role":
      return { kind: "role", role: f.role };
    case "labels": {
      const labels = parseLabels(f.text);
      return labels ? { kind: "labels", labels } : null;
    }
    case "machine":
      return f.machineId ? { kind: "machine", machineId: f.machineId } : null;
    case "kept":
      return f.target;
  }
}

function Editor({ c, base: start, initial, machine, onClose, onDirty }: { c: Cluster; base: IntentLayer | undefined; initial?: Form; machine?: PanelMachine; onClose(): void; onDirty(d: boolean): void }) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const [base, setBase] = useState(start);
  const [text, setText] = useState(start?.patches ?? "");
  const [form, setForm] = useState<Form>(() => (machine ? { kind: "machine", machineId: machine.id } : (initial ?? formOf(start?.target))));
  const [outcome, setOutcome] = useState<Outcome>(null);
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const area = useRef<EditorHandle>(null);
  const keys = useRef(new Map<string, string>());
  const ids = useId();
  const target = targetOf(form);
  const intent = useQuery({ ...getGetClusterIntentQueryOptions(c.id), retry: false });
  const whole = isWhole(intent.data);
  // The whole form is checked when it is saved.
  const { v, check } = useValidation(c.id, whole ? "" : text, target ?? undefined, checkedForm(intent.data));
  // Format and Rewrite answer a new text; it replaces this one only on the person's word.
  const fmt = useFormat({
    clusterId: c.id,
    // A text Format does not read is not sent.
    text: textFormatted(intent.data, text) ? text : "",
    target: target ?? undefined,
    v,
    onReplace: (t) => {
      setText(t);
      area.current?.focus();
    },
  });
  const version = intent.data?.version;
  const me = useQuery(meQuery()).data;
  const manage = Boolean(machine) && c.attachment.mode === "manage" && !whole;
  const report = useQuery({ ...getGetMachineIntentReportQueryOptions(machine?.id ?? ""), enabled: manage });
  const machines = useQuery({ ...getListMachinesQueryOptions({ clusterId: [c.id], pageSize: 200 }), enabled: !machine });

  // A new layer is unsaved once it has text; a saved one once its text or its target moved.
  const dirty = base ? text !== (base.patches ?? "") || JSON.stringify(target) !== JSON.stringify(base.target) : text.trim() !== "";
  useEffect(() => onDirty(dirty), [dirty, onDirty]);
  const shown: Validation = outcome?.kind === "refused" ? { state: "refused", parts: outcome.parts } : v;

  // Why this machine cannot be applied to now, or "": the hub's errors for the text, the rules of applying,
  // and the agent's word that the current version is invalid here (only when the text is the saved one).
  const errors = errorsOf(v);
  const invalidHere =
    !dirty && report.data?.comparison === "current" && report.data.intentVersion === version && report.data.paths.some((x) => x.state === "invalid")
      ? "The agent finds the intent invalid on this machine: nothing would be applied."
      : "";
  const applyWhy = manage ? blocked(c, canOperate(me, c.id)) || (errors ? `The hub finds ${plural(errors, "error")}: fix ${errors === 1 ? "it" : "them"} to apply. Save keeps the text.` : invalidHere) : "";
  const appliesSaved = manage && Boolean(base) && !dirty;

  const versionNow = async () => {
    try {
      return (await client.fetchQuery({ ...getGetClusterIntentQueryOptions(c.id), staleTime: 0 })).version;
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        return 0;
      }
      throw e;
    }
  };
  // A save makes a new version: the intent's reads and every machine's report (of the version before) are read again.
  const refresh = () =>
    client.invalidateQueries({
      predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) || String(q.queryKey[0]).endsWith("/intent-report"),
    });
  const keyOf = (what: string) => {
    let k = keys.current.get(what);
    if (!k) {
      k = crypto.randomUUID();
      keys.current.set(what, k);
    }
    return k;
  };

  const save = async (apply: boolean) => {
    if (busy || !target || !text.trim()) {
      return;
    }
    setBusy(true);
    setOutcome(null);
    try {
      // Validated again before the save, and an apply waits for it: errors keep it from going. What the
      // hub says that was not on the screen when the button was pressed is shown first: the next press saves.
      const seen = v.state === "done" || v.state === "refused";
      const now = await check();
      if (apply && errorsOf(now)) {
        return;
      }
      if (!seen && now.state === "done" && (now.result.problems.length > 0 || now.result.applyWarnings.length > 0 || now.result.neverApplied > 0)) {
        setOutcome({ kind: "unseen" });
        return;
      }
      let before = 0;
      let saved = base;
      if (!appliesSaved || !apply) {
        try {
          before = apply ? await versionNow() : 0;
          const body = { target, patches: text, position: base?.position ?? 0 };
          saved = base
            ? await replaceIntentLayer(c.id, base.id, body, { headers: { "If-Match": `"${base.etag}"` } })
            : await createIntentLayer(c.id, body, { headers: { "Idempotency-Key": keyOf(JSON.stringify(body)) } });
          setBase(saved);
        } catch (e) {
          setOutcome(outcomeOf(e));
          return;
        } finally {
          await refresh();
        }
      }
      if (!apply || !machine) {
        onClose();
        return;
      }
      let after = 0;
      try {
        after = await versionNow();
        // The version applied is the one this save made: one saved by someone else meanwhile is never applied unseen.
        if (!appliesSaved && after !== before + 1) {
          setOutcome({ kind: "notApplied", version: after, text: "another version was saved meanwhile. Look at it on the cluster's Intent tab before applying" });
          return;
        }
        const r = await createApplyRequest(c.id, { intentVersion: after, machineIds: [machine.id] }, { headers: { "Idempotency-Key": keyOf(`apply:${after}`) } });
        client.setQueryData(getGetApplyRequestQueryKey(c.id, r.id), r);
        onClose();
        navigate(`/clusters/${c.id}/intent/requests/${r.id}`, { state: { focus: "cancel" } });
      } catch (e) {
        setOutcome({ kind: "notApplied", version: after, text: failure(e) });
      }
    } finally {
      setBusy(false);
    }
  };

  const onKey = (e: KeyboardEvent) => {
    // Format reads the patches form only: with the whole form its key does nothing, as its buttons are not shown.
    if (!whole && fmt.onKey(e)) {
      return;
    }
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      void save(false);
    }
  };
  const next = version !== undefined ? version + 1 : 1;
  const host = machine?.hostname ?? "";

  return (
    <div className="lp">
      {machine ? (
        <p className="dim">
          A patch of this machine alone, in the cluster&apos;s intent; it wins over the cluster&apos;s text, roles and labels on the same field. {roleWords(machine.role)}.
        </p>
      ) : form.kind === "kept" ? (
        <KeptTarget target={form.target} machines={machines.data?.items ?? []} matched={base?.matched} />
      ) : (
        <Target c={c} form={form} onForm={setForm} machines={machines.data?.items} unread={machines.isError ? "machines not read" : "…"} ids={ids} />
      )}
      <PatchText area={area} value={text} onChange={setText} onKeyDown={onKey} v={shown} rows={14} focus whole={whole} talosVersions={c.observed?.talosVersions} />
      <Said outcome={outcome} />
      {dirty && <SaveStopsApply clusterId={c.id} />}
      <p className="fhint">
        {dirty
          ? `Saving makes version ${next} of the intent.`
          : base
            ? `Saved; version ${version ?? "…"} of the intent holds it.`
            : "Write the patch."}{" "}
        {whole && "A line marked in the gutter stays on the machine; $patch: delete removes what broader parts set. "}
        {manage ? (appliesSaved ? `Applying changes ${host} only, in Talos's try mode.` : `Save and apply changes ${host} only, in Talos's try mode.`) : "Saving changes no node."}
      </p>
      {applyWhy && (
        <p className="no">
          {applyWhy} {manage && <ResumeLink c={c} />}
        </p>
      )}
      <div className="acts">
        {manage && (
          <button type="button" className="btn primary" disabled={busy || Boolean(applyWhy) || !target || !text.trim()} onClick={() => void save(true)}>
            {appliesSaved ? `Apply version ${version ?? ""} to ${host}` : `Save and apply to ${host}`}
          </button>
        )}
        <button
          type="button"
          className={manage ? "btn" : "btn primary"}
          disabled={busy || !target || !text.trim() || (!dirty && Boolean(base))}
          onClick={() => void save(false)}
          aria-keyshortcuts="Control+Enter Meta+Enter"
        >
          {manage ? "Save only" : "Save"} <kbd aria-hidden="true">{mac ? "⌘ Enter" : "Ctrl Enter"}</kbd>
        </button>
        {!whole && fmt.buttons}
        <span className="sp" />
        {base && (
          <button type="button" className="btn" onClick={() => setDeleting(true)}>
            Delete…
          </button>
        )}
      </div>
      {/* Below the buttons, so that nothing above them moves when the hub's answer arrives. */}
      <Problems v={shown} onLine={(l) => selectLine(area.current, l)} />
      {fmt.dialog}
      {deleting && base && (
        <Confirm
          title="Delete this patch?"
          text={`${targetWords(base.target, (id) => (id === machine?.id ? host : id))} lose it; the intent gets its next version. Nothing changes in the cluster until applied.`}
          action="Delete the patch"
          onCancel={() => setDeleting(false)}
          onConfirm={async () => {
            // The layer as this panel read it is the one deleted: one saved since stays.
            try {
              await deleteIntentLayer(c.id, base.id, { headers: { "If-Match": `"${base.etag}"` } });
            } catch (e) {
              if (e instanceof ApiError && e.status === 412) {
                setDeleting(false);
                setOutcome({ kind: "notDeleted" });
                return;
              }
              // Already gone (deleted elsewhere, or a first answer was lost): what was asked for is done.
              if (!(e instanceof ApiError && e.status === 404)) {
                throw e;
              }
            }
            await refresh();
            onClose();
          }}
        >
          <SaveStopsApply clusterId={c.id} act="Deleting" />
        </Confirm>
      )}
    </div>
  );
}

function Said({ outcome }: { outcome: Outcome }) {
  if (!outcome || outcome.kind === "refused") {
    return outcome ? (
      <p className="refused" role="alert">
        <b>Not saved.</b> The hub refused {plural(outcome.parts.length, "part")}, listed above.
      </p>
    ) : null;
  }
  switch (outcome.kind) {
    case "moved":
      return (
        <p className="refused" role="alert">
          <b>Not saved.</b> The patch was changed meanwhile. Copy your text, close and open it again.
        </p>
      );
    case "notDeleted":
      return (
        <p className="refused" role="alert">
          <b>Not deleted.</b> The patch was changed meanwhile, and it stays. Close and open it again to see it.
        </p>
      );
    case "failed":
      return (
        <p className="refused" role="alert">
          <b>Not saved:</b> {outcome.text}.
        </p>
      );
    case "notApplied":
      return (
        <p className="refused" role="alert">
          <b>Saved{outcome.version ? ` as version ${outcome.version}` : ""}, not applied:</b> {outcome.text}.
        </p>
      );
    case "unseen":
      return (
        <p className="refused" role="alert">
          <b>Not saved yet.</b> Read what the hub says of the text, under it; press again to save.
        </p>
      );
  }
}

/** The four targets of a patch, as cards with the machines each reaches. */
const KINDS: { kind: Form["kind"]; role?: MachineRole; title: string }[] = [
  { kind: "role", role: "controlplane", title: "Control planes" },
  { kind: "role", role: "worker", title: "Workers" },
  { kind: "labels", title: "By node labels" },
  { kind: "machine", title: "One machine" },
];

/** The machines named under the cards; the rest are counted. */
const CHIPS = 8;

type TargetMachine = { id: string; hostname: string; addresses: string[]; role: MachineRole };

/** A target the panel keeps as it is: shown, not chosen; for a machine named by its keys, what the agent last matched. */
function KeptTarget({ target, machines, matched }: { target: IntentLayerTarget; machines: TargetMachine[]; matched?: IntentLayerMatched }) {
  const nameOf = (id: string) => machines.find((m) => m.id === id)?.hostname ?? id;
  return (
    <div className="tgt">
      <span className="lbl">Reaches</span>
      <p>
        <b>{targetWords(target, nameOf)}</b>
        {target.kind === "match" && <span className="dim"> · {matchedWords(matched, nameOf, (target as { role?: string }).role, (target as { match: IntentLayerMatch }).match)}</span>}
      </p>
      <p className="dim">The target is kept as it is: change it through the API.</p>
    </div>
  );
}

/** The target of a layer opened from the Intent tab: a role, node labels, or one machine. */
function Target({ c, form, onForm, machines: read, unread, ids }: { c: Cluster; form: Exclude<Form, { kind: "kept" }>; onForm(f: Form): void; machines: TargetMachine[] | undefined; /** What a count says while the machines are not read. */ unread: string; ids: string }) {
  const machines = read ?? [];
  const labelsBad = form.kind === "labels" && form.text.trim() !== "" && !parseLabels(form.text);
  const [q, setQ] = useState("");
  const ofRole = (r: MachineRole) => machines.filter((m) => m.role === r);
  const on = (k: (typeof KINDS)[number]) => form.kind === k.kind && (k.kind !== "role" || (form.kind === "role" && form.role === k.role));
  const sub = (k: (typeof KINDS)[number]) =>
    k.kind === "role" ? !read ? unread : plural(ofRole(k.role as MachineRole).length, "machine") : k.kind === "labels" ? "machines whose labels match" : "wins over the rest";
  const reached = form.kind === "role" ? ofRole(form.role) : form.kind === "machine" ? machines.filter((m) => m.id === form.machineId) : [];
  const found = q.trim() ? machines.filter((m) => [m.hostname, ...m.addresses].some((x) => x.toLowerCase().includes(q.trim().toLowerCase()))).slice(0, 8) : [];
  return (
    <div className="tgt">
      <span className="lbl" id={`${ids}-k`}>
        Reaches
      </span>
      <div className="tgc" role="radiogroup" aria-labelledby={`${ids}-k`}>
        {KINDS.map((k) => (
          <button
            key={k.title}
            type="button"
            role="radio"
            aria-checked={on(k)}
            className={on(k) ? "on" : undefined}
            onClick={() => onForm(k.kind === "role" ? { kind: "role", role: k.role as MachineRole } : k.kind === "labels" ? { kind: "labels", text: form.kind === "labels" ? form.text : "" } : { kind: "machine", machineId: form.kind === "machine" ? form.machineId : "" })}
          >
            <b>{k.title}</b>
            <small>{sub(k)}</small>
          </button>
        ))}
      </div>
      {form.kind === "labels" && (
        <div className="lt">
          <input
            aria-label="Node labels"
            className="mono"
            placeholder="pool=gpu, zone=a"
            value={form.text}
            aria-invalid={labelsBad || undefined}
            onChange={(e) => onForm({ kind: "labels", text: e.target.value })}
          />
          <span className={labelsBad ? "no" : "dim"}>{labelsBad ? "Write key=value, joined by commas, each key once." : "Matched by the agent on each Node, before a rollout."}</span>
        </div>
      )}
      {form.kind === "machine" && (
        <div className="lt">
          <input aria-label="Find a machine" placeholder={`a machine of ${c.name}, by name or address`} value={q} onChange={(e) => setQ(e.target.value)} />
          {found.map((m) => (
            <button key={m.id} type="button" className="btn sm" aria-pressed={form.machineId === m.id} onClick={() => onForm({ kind: "machine", machineId: m.id })}>
              {m.hostname}
              {m.addresses[0] && m.addresses[0] !== m.hostname ? <span className="dim mono"> {m.addresses[0]}</span> : null}
            </button>
          ))}
        </div>
      )}
      {/* One line, its place held from the first draw: nothing moves when the machines arrive. */}
      <p className="chips" aria-label="Machines it reaches" title={reached.map((m) => m.hostname).join(", ")}>
        {reached.slice(0, CHIPS).map((m) => (
          <span key={m.id} className="chip2 mono">
            {m.hostname}
          </span>
        ))}
        {reached.length > CHIPS && <span className="dim">+{reached.length - CHIPS}</span>}
      </p>
    </div>
  );
}
