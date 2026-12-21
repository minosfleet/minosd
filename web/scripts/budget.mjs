// The size budget of the interface (docs/adr/0008), measured on the
// production build in dist/: what a browser must download, gzip-compressed,
// to show each screen from a direct link.
//
//   node scripts/budget.mjs            report the numbers and the limits
//   node scripts/budget.mjs --enforce  also fail when a number is over its limit
//
// It reads the build manifest: the shell is the entry chunk with everything
// it imports statically, plus the scripts index.html loads; a screen is a
// chunk loaded on demand from src/screens/ with what it imports that the
// shell does not have. What a screen loads on demand itself (not through
// the shell) counts with it: any chunk outside src/screens/ always, and a
// part (a tab in a chunk of its own under src/screens/, also when the shell
// loads it too) for the addresses that show that part. A direct link to
// such an address loads the shell, the screen and that one part: sibling
// parts are never summed, since no address shows two tabs, but each screen
// with each of its parts (through parts of parts) is held to the screen and
// the direct-link limits. Chunks the shell loads on demand (the command
// palette) are reported, not counted for any screen. It fails in either mode when the
// build is missing, when a web font is in it, or when a stylesheet declares
// one.

import { readFileSync, readdirSync } from "node:fs";
import { join, relative } from "node:path";
import { gzipSync } from "node:zlib";

const KB = 1000;
const limits = { link: 190 * KB, shell: 140 * KB, screen: 50 * KB, styles: 20 * KB, editor: 150 * KB };

const dist = process.argv.find((a) => a.startsWith("--dist="))?.slice(7) ?? "dist";
const enforce = process.argv.includes("--enforce");

function fail(msg) {
  console.error(`web-budget: ${msg}`);
  process.exit(1);
}

let manifest;
try {
  manifest = JSON.parse(readFileSync(join(dist, ".vite/manifest.json"), "utf8"));
} catch (e) {
  fail(`cannot read ${dist}/.vite/manifest.json (${e.code ?? e.message}); run make web-build first`);
}

// No web fonts: no font file in the build and no @font-face in any stylesheet.
function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((d) => (d.isDirectory() ? walk(join(dir, d.name)) : [join(dir, d.name)]));
}
const files = walk(dist);
const fonts = files.filter((f) => /\.(woff2?|ttf|otf|eot)$/i.test(f));
if (fonts.length) {
  fail(`web fonts are not allowed, found ${fonts.map((f) => relative(dist, f)).join(", ")}`);
}
for (const f of files.filter((f) => f.endsWith(".css"))) {
  if (/@font-face/i.test(readFileSync(f, "utf8"))) {
    fail(`web fonts are not allowed: ${relative(dist, f)} declares @font-face`);
  }
}

const gz = new Map();
function size(file) {
  if (!gz.has(file)) {
    gz.set(file, gzipSync(readFileSync(join(dist, file)), { level: 6 }).length);
  }
  return gz.get(file);
}
const sum = (fs) => [...fs].reduce((n, f) => n + size(f), 0);

function closure(key, into = new Set()) {
  if (into.has(key)) {
    return into;
  }
  const rec = manifest[key];
  if (!rec) {
    fail(`the manifest names ${key} but has no entry for it`);
  }
  into.add(key);
  for (const i of rec.imports ?? []) {
    closure(i, into);
  }
  return into;
}
const scriptsOf = (keys) => new Set([...keys].map((k) => manifest[k].file));
const stylesOf = (keys) => new Set([...keys].flatMap((k) => manifest[k].css ?? []));

const entries = Object.keys(manifest).filter((k) => manifest[k].isEntry);
if (entries.length !== 1) {
  fail(`expected one entry in the manifest, found ${entries.length}`);
}
const shellKeys = closure(entries[0]);
const shellScripts = scriptsOf(shellKeys);
// Classic scripts that index.html loads from public/ are part of every page.
const html = readFileSync(join(dist, "index.html"), "utf8");
for (const m of html.matchAll(/<script\b[^>]*\bsrc="\/([^"]+)"/g)) {
  shellScripts.add(m[1]);
}
const shellStyles = stylesOf(shellKeys);
// The YAML editor: the chunk vite.config.ts names "editor". A screen that
// loads it is held to the screen's limit without it, the editor to its own,
// and a direct link to the link's limit and the editor's together.
const editorFiles = new Set(Object.values(manifest).filter((r) => r.name === "editor" && !r.src).map((r) => r.file));
if ([...editorFiles].some((f) => shellScripts.has(f))) {
  fail("the YAML editor is in the shell; it must load with the screens that edit a text only");
}

const isScreen = (key) => Boolean(manifest[key]?.isDynamicEntry && manifest[key].src?.startsWith("src/screens/"));

// The screens that load the editor beside themselves: their routes start its
// load with theirs (src/App.tsx, src/screens/MachinePatches.tsx), from the
// shell, so the manifest does not show it as theirs. Each is counted with
// what the editor's loader (the chunk loaded on demand that imports the
// editor) brings, the editor apart; the editor alone is held to its limit.
const BESIDE_EDITOR = ["src/screens/ClusterIntentEdit.tsx", "src/screens/ClusterIntentLayer.tsx", "src/screens/LayerPanel.tsx"];
const besideEditor = new Set(BESIDE_EDITOR.filter((k) => manifest[k]));
const editorLoaders = Object.keys(manifest).filter((k) => manifest[k].isDynamicEntry && !isScreen(k) && [...scriptsOf(closure(k))].some((f) => editorFiles.has(f)));
if (besideEditor.size) {
  if (besideEditor.size !== BESIDE_EDITOR.length) {
    fail(`a screen that loads the YAML editor is not in the build: ${BESIDE_EDITOR.filter((k) => !manifest[k]).join(", ")}; correct BESIDE_EDITOR`);
  }
  if (!editorFiles.size || !editorLoaders.length) {
    fail("the YAML editor is not a chunk named editor, loaded on demand: it would be held to no limit");
  }
}
/** The keys, with the editor's loader added where one of them is a screen that loads it beside itself. */
const withEditor = (keys) => ([...keys].some((k) => besideEditor.has(k)) ? new Set([...keys, ...editorLoaders.flatMap((k) => [...closure(k)])]) : keys);
// Who loads each chunk on demand. A chunk that only screen chunks load is
// not a screen of its own address: it is counted only with those screens.
const importers = new Map();
for (const [key, rec] of Object.entries(manifest)) {
  for (const d of rec.dynamicImports ?? []) {
    importers.set(d, [...(importers.get(d) ?? []), key]);
  }
}
const partOf = (key) => {
  const by = importers.get(key) ?? [];
  return by.length > 0 && by.every(isScreen) ? by : null;
};

const screens = [];
const onDemand = [];
for (const [key, rec] of Object.entries(manifest)) {
  if (!rec.isDynamicEntry) {
    continue;
  }
  const own = closure(key);
  const scripts = [...scriptsOf(own)].filter((f) => !shellScripts.has(f));
  const styles = [...stylesOf(own)].filter((f) => !shellStyles.has(f));
  const item = { key, name: rec.name ?? key, src: rec.src ?? key, own, script: sum(scripts), styles: sum(styles), part: partOf(key) !== null };
  (isScreen(key) ? screens : onDemand).push(item);
}

// What chunks of a screen (not the shell's) load on demand.
const lazyOf = (keys) => [...keys].filter((k) => !shellKeys.has(k)).flatMap((k) => manifest[k].dynamicImports ?? []);

// The keys with every chunk outside src/screens/ that they load on demand, and what those load.
function withLazy(keys) {
  const all = new Set(keys);
  for (let grew = true; grew; ) {
    grew = false;
    for (const d of lazyOf(all)) {
      if (!isScreen(d) && !all.has(d)) {
        closure(d, all);
        grew = true;
      }
    }
  }
  return all;
}

// What a direct link to an address of a screen loads: the shell, the screen,
// and the part of the screen that address shows, if any.
function links(s) {
  const out = [];
  // Through parts of parts too: a direct link to a part of a part loads all three.
  // A part of a part is what the part's own chunks load on demand: a part that
  // imports from its screen's chunk does not make the screen's other parts its own.
  const walk = (key, base, via, before) => {
    const keys = withEditor(base);
    const own = [...scriptsOf(keys)].filter((f) => !shellScripts.has(f));
    out.push({
      via: via.join(" and "),
      script: sum(new Set([...shellScripts, ...scriptsOf(keys)])),
      // What the screen loads on demand: its chunks and those of its parts, apart from the shell's and the editor's.
      onDemand: sum(new Set(own.filter((f) => !editorFiles.has(f)))),
      editor: sum(new Set(own.filter((f) => editorFiles.has(f)))),
      styles: sum(new Set([...shellStyles, ...stylesOf(keys)])),
    });
    const loads = lazyOf([...closure(key)].filter((k) => !before.has(k)));
    for (const p of screens.filter((x) => loads.includes(x.key) && x.key !== s.key && !via.includes(x.name))) {
      walk(p.key, withLazy(new Set([...keys, ...closure(p.key)])), [...via, p.name], keys);
    }
  };
  walk(s.key, withLazy(s.own), [], new Set());
  return out;
}
if (!screens.length) {
  fail("no screen chunk found under src/screens/; the screens must be loaded on demand");
}

const shell = sum(shellScripts);
const over = [];
const kb = (n) => `${(n / KB).toFixed(1).padStart(6)} kB`;
function line(what, n, limit) {
  const bad = limit !== undefined && n > limit;
  if (bad) {
    over.push(`${what}: ${(n / KB).toFixed(1)} kB > ${limit / KB} kB`);
  }
  const lim = limit === undefined ? "".padEnd(16) : `limit ${kb(limit)}`;
  console.log(`  ${what.padEnd(44)} ${kb(n)}   ${lim}${bad ? "   OVER" : ""}`);
}

console.log(`web-budget: gzip -6 sizes of ${dist}/ against the budget of docs/adr/0008${enforce ? "" : ", REPORT ONLY"}`);
line("shared shell, scripts", shell, limits.shell);
if (editorFiles.size) {
  line("the YAML editor alone", sum(editorFiles), limits.editor);
}
for (const s of screens.sort((a, b) => a.name.localeCompare(b.name))) {
  if (s.part) {
    // A part of another screen: counted with that screen.
    continue;
  }
  for (const l of links(s)) {
    const what = l.via ? `screen ${s.name} with ${l.via}` : `screen ${s.name}`;
    line(`${what}, scripts loaded on demand`, l.onDemand, limits.screen);
    if (l.editor) {
      line(`${what}, the YAML editor`, l.editor, limits.editor);
    }
    line(`${what}, direct link (all scripts)`, l.script, limits.link + (l.editor ? limits.editor : 0));
    line(`${what}, styles on first load`, l.styles, limits.styles);
  }
}
for (const s of onDemand) {
  line(`on demand, not a screen: ${s.name}`, s.script + s.styles);
}

if (!over.length) {
  console.log("web-budget: every number is within its limit");
} else if (enforce) {
  fail(`over the budget: ${over.join("; ")}`);
} else {
  console.log(`web-budget: REPORT ONLY, not failing: ${over.join("; ")}`);
}
