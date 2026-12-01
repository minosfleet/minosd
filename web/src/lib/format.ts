// Small formatting helpers shared by the screens.

const numbers = new Intl.NumberFormat("en-US");

/** 1234 as "1,234". */
export function count(n: number): string {
  return numbers.format(n);
}

/** "1 cluster", "2 clusters". */
export function plural(n: number, one: string, many = `${one}s`): string {
  return `${count(n)} ${n === 1 ? one : many}`;
}

/**
 * How long ago an instant was, in at most two units: "0s", "42s", "17m",
 * "3h 12m", "2d 4h". An instant in the future reads "0s".
 */
export function ago(iso: string | undefined, now: number): string {
  if (!iso) {
    return "—";
  }
  const s = Math.max(0, Math.floor((now - Date.parse(iso)) / 1000));
  if (s < 60) {
    return `${s}s`;
  }
  const m = Math.floor(s / 60);
  if (m < 60) {
    return `${m}m`;
  }
  const h = Math.floor(m / 60);
  if (h < 24) {
    return m % 60 ? `${h}h ${m % 60}m` : `${h}h`;
  }
  const d = Math.floor(h / 24);
  return h % 24 ? `${d}d ${h % 24}h` : `${d}d`;
}

/** An instant as "2026-11-21 14:32 UTC". */
export function utc(iso: string): string {
  return `${iso.slice(0, 10)} ${iso.slice(11, 16)} UTC`;
}

/** "v1.14.5" as its minor line, "v1.14"; anything else as it is. */
export function minorLine(version: string): string {
  const m = /^(v?\d+\.\d+)\./.exec(version);
  return m?.[1] ?? version;
}
