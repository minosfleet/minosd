// What the console keeps in this browser, and how it is forgotten. Besides
// the theme and the layout of tables, the console keeps what a person typed
// into its commands for a cluster: the paths of the kubeconfig and
// talosconfig files and the names of their contexts, never a file's content.
// These say something of the person's machine, so they go at sign-out, when
// their cluster is removed, and on the person's word in Settings.

const TYPED = ["minosd.kubeconfig.", "minosd.kubeContext.", "minosd.talosconfig.", "minosd.talosContext."];
const LAYOUT = ["minosd.columns.", "minosd.clusters.columns"];

function drop(match: (key: string) => boolean): void {
  try {
    const keys: string[] = [];
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i);
      if (k && match(k)) {
        keys.push(k);
      }
    }
    for (const k of keys) {
      localStorage.removeItem(k);
    }
  } catch {
    // Blocked storage keeps nothing.
  }
}

/** Forgets the file paths and context names typed for one cluster. */
export function forgetCluster(clusterId: string): void {
  drop((k) => TYPED.some((p) => k === p + clusterId));
}

/** Forgets the file paths and context names typed for every cluster. */
export function forgetTyped(): void {
  drop((k) => TYPED.some((p) => k.startsWith(p)));
}

/** Forgets everything but the theme: what was typed, and the layout of tables. */
export function forgetAll(): void {
  drop((k) => [...TYPED, ...LAYOUT].some((p) => k.startsWith(p)));
}

const PERSON = "minosd.person";

/**
 * Notes who is signed in in this browser. When it is another person than
 * the last one noted (a session that ended without a sign-out, then a
 * sign-in by someone else), what the earlier one typed is forgotten first.
 */
export function notePerson(userId: string): void {
  try {
    const before = localStorage.getItem(PERSON);
    if (before !== null && before !== userId) {
      forgetTyped();
    }
    if (before !== userId) {
      localStorage.setItem(PERSON, userId);
    }
  } catch {
    // Blocked storage keeps nothing.
  }
}
