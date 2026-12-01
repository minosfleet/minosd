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
function build(manifest: Record<string, { kb: number; screen?: boolean; entry?: boolean; lazy?: string[]; name?: string }>): string {
  const dist = mkdtempSync(join(tmpdir(), "budget-"));
  dirs.push(dist);
  mkdirSync(join(dist, ".vite"));
  mkdirSync(join(dist, "assets"));
  writeFileSync(join(dist, "index.html"), "<!doctype html><title>t</title>");
  const out: Record<string, object> = {};
  for (const [src, c] of Object.entries(manifest)) {
    const file = `assets/${src.replace(/\W+/g, "_")}.js`;
    writeFileSync(join(dist, file), randomBytes(c.kb * 1000));
    out[src] = { file, src, name: c.name ?? src, ...(c.entry ? { isEntry: true } : { isDynamicEntry: true }), dynamicImports: c.lazy ?? [] };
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
