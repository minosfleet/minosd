import { spawnSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { afterEach, describe, expect, it } from "vitest";

// The size budget run against made-up builds: what a screen loads on demand
// itself (a part, a part the shell also loads, a chunk outside src/screens/)
// counts with that screen, and the script fails over a limit with --enforce.

const script = fileURLToPath(new URL("./budget.mjs", import.meta.url));
const dirs: string[] = [];

/** A build whose chunks have these sizes in kB (random bytes: gzip barely shrinks them). */
function build(manifest: Record<string, { kb: number; screen?: boolean; entry?: boolean; lazy?: string[]; name?: string; imports?: string[]; chunk?: boolean }>): string {
  const dist = mkdtempSync(join(tmpdir(), "budget-"));
  dirs.push(dist);
  mkdirSync(join(dist, ".vite"));
  mkdirSync(join(dist, "assets"));
  writeFileSync(join(dist, "index.html"), "<!doctype html><title>t</title>");
  const out: Record<string, object> = {};
  for (const [src, c] of Object.entries(manifest)) {
    const file = `assets/${src.replace(/\W+/g, "_")}.js`;
    writeFileSync(join(dist, file), randomBytes(c.kb * 1000));
    out[src] = c.chunk
      ? // A chunk the bundler made of shared modules: no source of its own.
        { file, name: c.name ?? src, imports: c.imports ?? [] }
      : { file, src, name: c.name ?? src, ...(c.entry ? { isEntry: true } : { isDynamicEntry: true }), dynamicImports: c.lazy ?? [], imports: c.imports ?? [] };
  }
  writeFileSync(join(dist, ".vite/manifest.json"), JSON.stringify(out));
  return dist;
}

function run(dist: string) {
  const r = spawnSync(process.execPath, [script, `--dist=${dist}`, "--enforce"], { encoding: "utf8" });
  return { status: r.status, out: r.stdout + r.stderr };
}

afterEach(() => {
  for (const d of dirs.splice(0)) {
    rmSync(d, { recursive: true, force: true });
  }
});

describe("web-budget", () => {
  it("counts a screen with its part, a part the shell also loads, and a lazy chunk outside src/screens/, and fails over 50 kB", () => {
    const dist = build({
      "index.html": { kb: 10, entry: true, lazy: ["src/screens/A.tsx", "src/screens/B.tsx", "src/screens/C.tsx", "src/screens/Shared.tsx"] },
      "src/screens/A.tsx": { kb: 30, name: "A", lazy: ["src/screens/APart.tsx"] },
      "src/screens/APart.tsx": { kb: 25, name: "APart" },
      "src/screens/B.tsx": { kb: 30, name: "B", lazy: ["src/ui/heavy.tsx"] },
      "src/ui/heavy.tsx": { kb: 25, name: "heavy" },
      "src/screens/C.tsx": { kb: 30, name: "C", lazy: ["src/screens/Shared.tsx"] },
      "src/screens/Shared.tsx": { kb: 25, name: "Shared" },
    });
    const r = run(dist);
    expect(r.status).toBe(1);
    expect(r.out).toMatch(/screen A with APart, scripts loaded on demand\s+5\d\.\d kB\s+limit\s+50\.0 kB\s+OVER/);
    expect(r.out).toMatch(/screen B, scripts loaded on demand\s+5\d\.\d kB\s+limit\s+50\.0 kB\s+OVER/);
    expect(r.out).toMatch(/screen C with Shared, scripts loaded on demand\s+5\d\.\d kB\s+limit\s+50\.0 kB\s+OVER/);
    // Alone, each is within the limit; sibling parts are never summed.
    expect(r.out).toMatch(/screen A, scripts loaded on demand\s+30\.\d kB\s+limit\s+50\.0 kB\n/);
    expect(r.out).toMatch(/screen Shared, scripts loaded on demand\s+25\.\d kB\s+limit\s+50\.0 kB\n/);
  });

  it("holds a screen that edits a text to 50 kB without the editor, the editor to its own limit, and its link to both", () => {
    const dist = build({
      "index.html": { kb: 100, entry: true, lazy: ["src/screens/Edit.tsx", "src/screens/Big.tsx"] },
      "src/screens/Edit.tsx": { kb: 45, name: "Edit", imports: ["_editor.js"] },
      "_editor.js": { kb: 120, name: "editor", chunk: true },
      "src/screens/Big.tsx": { kb: 30, name: "Big", imports: ["_big.js"] },
      "_big.js": { kb: 25, name: "big", chunk: true },
    });
    const r = run(dist);
    expect(r.out).toMatch(/screen Edit, scripts loaded on demand\s+45\.\d kB\s+limit\s+50\.0 kB\n/);
    expect(r.out).toMatch(/screen Edit, the YAML editor\s+12\d\.\d kB\s+limit\s+150\.0 kB\n/);
    expect(r.out).toMatch(/screen Edit, direct link \(all scripts\)\s+26\d\.\d kB\s+limit\s+340\.0 kB\n/);
    // Another shared chunk counts with its screen as before.
    expect(r.out).toMatch(/screen Big, scripts loaded on demand\s+5\d\.\d kB\s+limit\s+50\.0 kB\s+OVER/);
    expect(r.status).toBe(1);
    // An editor over its limit is over, and one in the shell is refused.
    const over = run(build({ "index.html": { kb: 10, entry: true, lazy: ["src/screens/Edit.tsx"] }, "src/screens/Edit.tsx": { kb: 10, name: "Edit", imports: ["_editor.js"] }, "_editor.js": { kb: 160, name: "editor", chunk: true } }));
    expect(over.out).toMatch(/the YAML editor\s+16\d\.\d kB\s+limit\s+150\.0 kB\s+OVER/);
    const shell = run(build({ "index.html": { kb: 10, entry: true, imports: ["_editor.js"], lazy: ["src/screens/A.tsx"] }, "_editor.js": { kb: 10, name: "editor", chunk: true }, "src/screens/A.tsx": { kb: 10, name: "A" } }));
    expect(shell.out).toContain("the YAML editor is in the shell");
    expect(shell.status).toBe(1);
  });

  it("passes the same shape when every sum is within the limits", () => {
    const dist = build({
      "index.html": { kb: 10, entry: true, lazy: ["src/screens/A.tsx"] },
      "src/screens/A.tsx": { kb: 10, name: "A", lazy: ["src/screens/APart.tsx", "src/screens/AOther.tsx", "src/ui/heavy.tsx"] },
      "src/screens/APart.tsx": { kb: 9, name: "APart" },
      "src/screens/AOther.tsx": { kb: 9, name: "AOther" },
      "src/ui/heavy.tsx": { kb: 9, name: "heavy" },
    });
    const r = run(dist);
    expect(r.out).toContain("every number is within its limit");
    expect(r.status).toBe(0);
  });
});
