// The head of every page (ADR 0088): the page header and a state as an icon
// and a word. The frame draws them too, so they are part of the shell; the
// parts only screens use are in parts.tsx. Plain markup over the styles in
// src/styles/app.css.

import { Fragment, type ReactNode } from "react";
import { Link } from "react-router";

import { Icon, type IconName } from "../shell/icons";

export interface Crumb {
  label: ReactNode;
  /** Where the crumb leads; the last crumb, the page itself, has none. */
  to?: string;
}

/**
 * The head of a page: where it is (crumbs), its title with its state, one
 * line of facts, and its actions on the right (primary blue, dangerous red
 * outline). The crumbs and the line of facts keep their height while they
 * are empty, so that nothing moves when they arrive (a page whose crumbs
 * wait for a read passes none yet); leave either undefined for a page
 * without it.
 */
export function PageHeader({
  crumbs,
  title,
  badge,
  facts,
  actions,
  frame = false,
}: {
  crumbs?: Crumb[];
  title: ReactNode;
  badge?: ReactNode;
  facts?: ReactNode;
  actions?: ReactNode;
  /**
   * Part of a cluster's frame, counted once by the word budget, not per
   * page: the whole header ("all", the Overview's), or only its crumbs and
   * title ("name", a page that fills in the rest itself).
   */
  frame?: false | "all" | "name";
}) {
  const named = frame === "name" ? "" : undefined;
  return (
    <div className="phead" data-frame={frame === "all" ? "" : undefined}>
      {/* Kept at its height while it is empty, so that the title does not move when the crumbs arrive. */}
      {crumbs && (
        <nav className="crumbs" aria-label="Breadcrumbs" data-frame={named}>
          {crumbs.map((c, i) => (
            <Fragment key={i}>
              {i > 0 && <Icon name="chevron-right" />}
              {c.to ? <Link to={c.to}>{c.label}</Link> : <span>{c.label}</span>}
            </Fragment>
          ))}
        </nav>
      )}
      <div className="ptitle">
        <h1 data-frame={named}>{title}</h1>
        {badge}
        {actions && (
          <>
            <span className="push" />
            <div className="acts">{actions}</div>
          </>
        )}
      </div>
      {facts !== undefined && <p className="pdesc">{facts}</p>}
    </div>
  );
}

const stateIcon: Record<string, IconName> = {
  ok: "circle-check",
  warn: "triangle-alert",
  crit: "circle-x",
  acc: "clock",
};

/**
 * A state as an icon and a word, never colour alone. A state the agent
 * reported while its cluster is not connected (`known`, see lastKnown) is
 * grey and says how old it is: in full where there is room, as a title and
 * to a screen reader elsewhere.
 */
export function StateBadge({ tone, word, known, full = false }: { tone: string; word: string; known?: string; full?: boolean }) {
  const t = known ? "off" : tone;
  return (
    <span className={`s st ${t}`} title={known} data-last-known={known ? "" : undefined}>
      <Icon name={stateIcon[t] ?? "circle"} />
      {word}
      {known && (full ? <span className="lk">{known}</span> : <span className="vh">, {known}</span>)}
    </span>
  );
}
