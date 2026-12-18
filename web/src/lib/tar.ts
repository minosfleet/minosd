// A tar archive (POSIX ustar) of text files, for "Download as files": the
// browser has no zip of its own, and `tar xf` is on every machine an owner
// pushes from. Parent directories are not written: tar makes them.

const enc = new TextEncoder();

/** One file of an archive: its path, relative, with "/" between parts. */
export interface TarFile {
  path: string;
  text: string;
}

/** The ustar name and prefix of a path; undefined when it fits neither. */
export function splitPath(path: string): { name: string; prefix: string } | undefined {
  if (enc.encode(path).length <= 100) {
    return { name: path, prefix: "" };
  }
  // The prefix takes what comes before a "/", at most 155 bytes, and the name the rest.
  for (let i = path.lastIndexOf("/"); i > 0; i = path.lastIndexOf("/", i - 1)) {
    const prefix = path.slice(0, i);
    const name = path.slice(i + 1);
    if (enc.encode(prefix).length <= 155 && enc.encode(name).length <= 100 && name !== "") {
      return { name, prefix };
    }
  }
  return undefined;
}

function put(h: Uint8Array, at: number, len: number, s: string) {
  h.set(enc.encode(s).subarray(0, len), at);
}

function octal(n: number, len: number): string {
  return n.toString(8).padStart(len - 1, "0") + "\0";
}

/** The archive of the files, in their order; mtime in seconds. A path that fits no ustar header throws. */
export function tar(files: readonly TarFile[], mtime: number): Uint8Array {
  const parts: Uint8Array[] = [];
  for (const f of files) {
    const p = splitPath(f.path);
    if (!p) {
      throw new Error(`the path ${f.path} is too long for a tar archive`);
    }
    const body = enc.encode(f.text);
    const h = new Uint8Array(512);
    put(h, 0, 100, p.name);
    put(h, 100, 8, "0000644\0");
    put(h, 108, 8, "0000000\0");
    put(h, 116, 8, "0000000\0");
    put(h, 124, 12, octal(body.length, 12));
    put(h, 136, 12, octal(Math.floor(mtime), 12));
    put(h, 148, 8, "        ");
    put(h, 156, 1, "0");
    put(h, 257, 6, "ustar\0");
    put(h, 263, 2, "00");
    put(h, 345, 155, p.prefix);
    let sum = 0;
    for (const b of h) {
      sum += b;
    }
    put(h, 148, 8, sum.toString(8).padStart(6, "0") + "\0 ");
    parts.push(h, body, new Uint8Array((512 - (body.length % 512)) % 512));
  }
  parts.push(new Uint8Array(1024));
  const out = new Uint8Array(parts.reduce((n, x) => n + x.length, 0));
  let at = 0;
  for (const x of parts) {
    out.set(x, at);
    at += x.length;
  }
  return out;
}
