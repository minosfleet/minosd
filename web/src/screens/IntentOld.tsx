// A cluster's configuration an earlier release saved in a form this one no
// longer applies: its text, read-only, and the two ways on. Convert reads the
// machines and proposes settings in its place; nothing is lost before that is
// saved. The cluster itself runs as it did.

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";

import type { Cluster, ClusterIntent } from "../api/gen/minosd.schemas";
import { canOperate } from "../lib/applyStart";
import { utc } from "../lib/format";
import { inOrder, targetWords } from "../lib/layers";
import { ROLE_WHY } from "../lib/roles";
import { meQuery } from "../shell/session";
import { CodeLines } from "../ui/code";
import { DESCRIBED_WHY } from "../ui/description";
import { Gated } from "../ui/gated";
import { PageHead } from "../ui/head";
import { useIntentLayers } from "../ui/intent";
import { Alert, Card } from "../ui/parts";
import { Who } from "../ui/who";
import { DeleteIntent } from "./IntentDelete";

/** Why the machines cannot be read now, or "" when they can. */
function noImport(c: Cluster): string {
  return c.attachment.configImport === "allowed"
    ? ""
    : c.attachment.configImport === "forbidden"
      ? "Import is disabled (--config-import=forbidden). Use configuration files with base: generated."
      : "Import requires a newer agent.";
}

export default function OldIntent({ c, intent }: { c: Cluster; intent: ClusterIntent }) {
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const layers = useIntentLayers(c.id);
  const [deleting, setDeleting] = useState(false);
  const [said, setSaid] = useState("");
  const described = intent.descriptionVersion !== undefined;
  const why = !operator ? ROLE_WHY.declare : described ? DESCRIBED_WHY : "";
  const cannotRead = noImport(c);
  const parts = [
    { key: "", name: "All machines", text: intent.patches },
    ...inOrder(layers.data?.items ?? []).map((l) => ({ key: l.id, name: targetWords(l.target), text: l.patches })),
  ].filter((p) => p.text || !operator || p.key === "");
  return (
    <div className="cfg">
      <PageHead
        badge={<span className="tag">version {intent.version}</span>}
        facts={
          <>
            Saved {utc(intent.savedAt)} by <Who a={intent.savedBy} />
          </>
        }
      />
      <Alert
        tone="warn"
        title="This configuration is read-only"
        action={
          why ? (
            <Gated why={why}>Convert…</Gated>
          ) : (
            <>
              <button type="button" className="btn" onClick={() => setDeleting(true)}>
                Delete…
              </button>
              {cannotRead ? (
                <Gated why={cannotRead}>Convert…</Gated>
              ) : (
                <Link className="btn primary" to={`/clusters/${c.id}/intent/config-import`}>
                  Convert…
                </Link>
              )}
            </>
          )
        }
      >
        {described ? (
          <p>
            Version {intent.version} uses an old format that can&apos;t be applied. The cluster keeps running. Run <code>minosctl describe convert</code> to create new files, then push them.
          </p>
        ) : (
          <p>
            Version {intent.version} uses an old format that can&apos;t be applied. The cluster keeps running. Convert it to edit and apply it again: minosd reads the machines, and you review the result.
          </p>
        )}
      </Alert>
      {said && (
        <p className="note stale" role="alert">
          {said}
        </p>
      )}
      {layers.isError && !layers.data && (
        <Alert tone="err" title="Couldn't load patches">
          <p>Only the patch for all machines is shown.</p>
        </Alert>
      )}
      {parts.map((p) => (
        <Card key={p.key} title={p.name} actions={<span className="tag">Read-only</span>}>
          {p.text ? <CodeLines text={p.text} label={`YAML of ${p.name}`} kept /> : <p className="body dim">{operator ? "Empty" : "Requires the operator role"}</p>}
        </Card>
      ))}
      {deleting && (
        <DeleteIntent
          c={c}
          base={intent}
          onClose={() => setDeleting(false)}
          onKept={(w) => setSaid(w === "moved" ? "Couldn't delete: a newer version exists. Reload the page." : `Couldn't delete: ${DESCRIBED_WHY}`)}
          onDeleted={() => undefined}
        />
      )}
    </div>
  );
}
