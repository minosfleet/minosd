// The fleet's sections in the left navigation, with their stable addresses
// and the letter after g that jumps to each.

import type { IconName } from "./icons";

export interface Screen {
  path: string;
  title: string;
  icon: IconName;
  /** The letter after "g" that jumps here. */
  key: string;
}

export const screens: Screen[] = [
  { path: "/", title: "Overview", icon: "layout-dashboard", key: "h" },
  { path: "/clusters", title: "Clusters", icon: "layers", key: "c" },
  { path: "/machines", title: "Machines", icon: "server", key: "m" },
  { path: "/changes", title: "Changes", icon: "history", key: "t" },
  { path: "/access", title: "Access", icon: "shield", key: "u" },
  { path: "/settings", title: "Settings", icon: "settings-2", key: "s" },
];

/** The screen an address belongs to: the longest path that is a prefix of it. */
export function screenOf(pathname: string): Screen | undefined {
  return screens
    .filter((s) => (s.path === "/" ? pathname === "/" : pathname === s.path || pathname.startsWith(s.path + "/")))
    .sort((a, b) => b.path.length - a.path.length)[0];
}
