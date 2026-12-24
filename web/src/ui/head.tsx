// The parts of a cluster page's header that the page itself knows (ADR
// 0088): the frame (ui/ClusterFrame.tsx) draws the header with empty places
// for them, and the page fills them from anywhere inside it, so that the
// state they depend on (a request being canceled, a draft) stays where it is.
// Its own module, so that a part loaded outside a cluster's frame (the patch
// panel of a machine) does not bring the frame with it.

import { createContext, useContext, useLayoutEffect, type ReactNode } from "react";
import { createPortal } from "react-dom";

import type { Cluster } from "../api/gen/minosd.schemas";
import { ago } from "../lib/format";

/** A crumb a page adds after its own: plain text, so that a page can name it from what it read. */
export interface TrailCrumb {
  label: string;
  to?: string;
}

export interface Head {
  badge: HTMLElement | null;
  facts: HTMLElement | null;
  actions: HTMLElement | null;
  name(n: { title?: string; trail?: TrailCrumb[] } | undefined): void;
}

export const HeadSlots = createContext<Head | null>(null);

/**
 * The parts of a cluster page's header that the page itself knows: a title
 * and crumbs after the page's own (when it is one thing under the page, as an
 * apply request), badges after the title, the line of facts under it, and
 * the actions on the right. Rendered anywhere inside the page; one PageHead
 * per page names the title.
 */
export function PageHead({ title, trail, badge, facts, actions }: { title?: string; trail?: TrailCrumb[]; badge?: ReactNode; facts?: ReactNode; actions?: ReactNode }) {
  const h = useContext(HeadSlots);
  const named = title !== undefined || trail ? JSON.stringify([title, trail]) : "";
  const name = h?.name;
  useLayoutEffect(() => {
    if (!name || !named) {
      return;
    }
    const [t, tr] = JSON.parse(named) as [string | undefined, TrailCrumb[] | undefined];
    name({ title: t, trail: tr });
    return () => name(undefined);
  }, [name, named]);
  if (!h) {
    return null;
  }
  return (
    <>
      {badge && h.badge && createPortal(badge, h.badge)}
      {facts && h.facts && createPortal(facts, h.facts)}
      {actions && h.actions && createPortal(actions, h.actions)}
    </>
  );
}

/** When the agent last reported, for a page's line of facts. */
export function reported(c: Cluster, now: number): string {
  return c.attachment.lastSeenAt ? `Last seen ${ago(c.attachment.lastSeenAt, now)} ago` : "Waiting for agent";
}

