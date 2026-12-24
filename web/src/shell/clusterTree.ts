// The tree of a cluster in the left navigation: what a cluster's pages are,
// in order, at their stable addresses. The digits 1 … 9 open them in this
// order (ui/ClusterFrame.tsx), [ and ] the previous and the next: on a
// cluster that manages, the tenth (Attachment) is reached by ] and the tree.

import type { IconName } from "./icons";

export interface TreeItem {
  /** The address under /clusters/<id>. */
  slug: string;
  title: string;
  icon: IconName;
  /** Drawn under the item before it. */
  child?: boolean;
  /** Whether the part of an address after /clusters/<id> belongs to this item. */
  holds(rest: string): boolean;
}

const is = (slug: string) => (rest: string) => rest === slug;

const items: TreeItem[] = [
  { slug: "", title: "Overview", icon: "layout-dashboard", holds: is("") },
  { slug: "/machines", title: "Machines", icon: "server", holds: is("/machines") },
  // The intent: its text, its layers, their edit modes and the import.
  {
    slug: "/intent",
    title: "Configuration",
    icon: "file-text",
    holds: (r) => r === "/intent" || (r.startsWith("/intent/") && !r.startsWith("/intent/requests")),
  },
  { slug: "/intent/requests", title: "Apply requests", icon: "play", holds: (r) => r.startsWith("/intent/requests") },
  // Upgrades of Talos and Kubernetes: the list, the wizard and each request.
  { slug: "/upgrades", title: "Upgrades", icon: "circle-arrow-up", holds: (r) => r.startsWith("/upgrades") },
  { slug: "/history", title: "Activity", icon: "activity", holds: is("/history") },
  { slug: "/changes", title: "Changes", icon: "history", child: true, holds: is("/changes") },
  { slug: "/settings", title: "Settings", icon: "settings-2", holds: is("/settings") },
  { slug: "/access", title: "Access", icon: "shield", holds: is("/access") },
  { slug: "/attachment", title: "Attachment", icon: "link", holds: is("/attachment") },
];

/** A cluster's pages; apply requests and upgrades only where its agent manages (nothing of managing on an observe cluster). */
export function clusterTree(manage: boolean): TreeItem[] {
  return manage ? items : items.filter((i) => i.slug !== "/intent/requests" && i.slug !== "/upgrades");
}
