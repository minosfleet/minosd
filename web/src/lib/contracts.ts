// The Talos versions a new text of settings can be a difference from: the
// newest line the cluster's machines run and the two before it, which a
// cluster made earlier and upgraded may still be closest to. The hub
// refuses one it makes no defaults for.

/** "v1.14.7" and others as contracts, the likeliest first; none when no version was read. */
export function contractsOf(talosVersions: readonly string[] | undefined): string[] {
  const minors = (talosVersions ?? []).map((v) => /^v?(\d+)\.(\d+)/.exec(v)).flatMap((m) => (m ? [[Number(m[1]), Number(m[2])] as const] : []));
  const newest = minors.sort((a, b) => b[0] - a[0] || b[1] - a[1])[0];
  return newest ? [0, 1, 2].filter((d) => newest[1] >= d).map((d) => `${newest[0]}.${newest[1] - d}`) : [];
}
