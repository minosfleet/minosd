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
      ? "This cluster's owner does not allow imports (--config-import=forbidden): keep the configuration in Git with base: generated."
      : "The cluster's agent is older than imports: update it first.";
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
            It uses a format this version of minosd no longer applies. The cluster keeps running as it is. Its files lead: <code>minosctl describe convert</code> writes them anew from the machines, and a push of those replaces it.
          </p>
        ) : (
          <p>
            It uses a format this version of minosd no longer applies. The cluster keeps running as it is. Convert the configuration to edit and apply it again: minosd reads the machines, and you review the result before saving.
          </p>
        )}
      </Alert>
      {said && (
        <p className="note stale" role="alert">
          {said}
        </p>
      )}
      {layers.isError && !layers.data && (
        <Alert tone="err" title="The patches were not read">
          <p>Only the common part is shown. Machines may have more.</p>
        </Alert>
      )}
      {parts.map((p) => (
        <Card key={p.key} title={p.name} actions={<span className="tag">Read-only</span>}>
          {p.text ? <CodeLines text={p.text} label={`The text of ${p.name}`} kept /> : <p className="body dim">{operator ? "No text." : "Only operators and admins of this cluster read the text."}</p>}
        </Card>
      ))}
      {deleting && (
        <DeleteIntent
          c={c}
          base={intent}
          onClose={() => setDeleting(false)}
          onKept={(w) => setSaid(w === "moved" ? "Not deleted: another version was saved meanwhile, and it stays." : `Not deleted: ${DESCRIBED_WHY}`)}
          onDeleted={() => undefined}
        />
      )}
    </div>
  );
}
