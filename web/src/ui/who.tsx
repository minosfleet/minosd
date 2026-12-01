// Who: the kind of a subject as an icon beside its name (ADR 0088), and who
// did something as the hub says it: a user's name with the id beside it, a
// token, or the hub itself.

import type { ReactNode } from "react";

import type { Actor } from "../api/gen/minosd.schemas";
import { Icon } from "../shell/icons";

export function WhoIcon({ kind, children }: { kind: string; children: ReactNode }) {
  return (
    <span className="who2">
      <span className="ico" aria-hidden="true">
        <Icon name={kind === "group" ? "users" : kind === "token" ? "key-round" : kind === "user" ? "user" : "server"} />
      </span>
      <span className="nm">{children}</span>
    </span>
  );
}
/** Who did something by kind and id, as data: "user us-2", "token tk-1", "the hub". */
export function actorWords(a: Actor | undefined): string {
  if (!a) {
    return "–";
  }
  if (a.kind === "system") {
    return "the hub";
  }
  return a.id ? `${a.kind} ${a.id}` : a.kind;
}

/**
 * Who did something: the user's e-mail or name when the hub gives it, with the id beside it (or as
 * its title, compact), since the name is as the identity provider sent it and not verified.
 */
export function Who({ a, compact = false }: { a: Actor | undefined; compact?: boolean }) {
  const id = actorWords(a);
  if (a?.kind !== "user" || !a.name) {
    return <span data-row>{id}</span>;
  }
  return compact ? (
    <span data-row title={id}>
      {a.name}
    </span>
  ) : (
    <>
      <span data-row>{a.name}</span> <span className="dim mono small">{id}</span>
    </>
  );
}
