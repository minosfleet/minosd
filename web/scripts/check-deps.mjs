// Checks the dependencies of the interface against the project's rules:
//
// - every version in package.json is exact, and the lock file is in step;
// - every package comes from the npm registry with an integrity hash;
// - every licence is on the list below: the stricter list for what ships in
//   the interface, a wider one for build and test tools; BSL, SSPL, the GPL
//   family and an unknown licence fail;
// - nothing renders React on a server: no server-side React package is in
//   the lock file and no source file imports a server renderer.

import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";

const shipped = new Set(["MIT", "ISC", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "0BSD"]);
// Build and test tools only, each reviewed: MPL-2.0 (axe-core, lightningcss),
// BlueOak-1.0.0, Python-2.0 (argparse), CC-BY-4.0 (caniuse-lite data),
// CC0-1.0 and MIT-0.
const tools = new Set([...shipped, "MPL-2.0", "BlueOak-1.0.0", "Python-2.0", "CC-BY-4.0", "CC0-1.0", "MIT-0", "(MIT OR CC0-1.0)"]);

const serverSide = [
  /^react-server-dom-/,
  /^next$/,
  /^@react-router\/(dev|node|serve|express|architect|cloudflare|fs-routes)$/,
  /^@remix-run\/(node|serve|server-runtime|express|dev|react)$/,
  /^@tanstack\/(react-start|start)/,
];
const serverImports = /from\s+["'](react-dom\/server(\.[a-z]+)?|react-dom\/static|react-server-dom-[^"']+)["']|import\(["']react-dom\/server/;

const dir = process.argv[2] ?? ".";
const pkg = JSON.parse(readFileSync(join(dir, "package.json"), "utf8"));
const lock = JSON.parse(readFileSync(join(dir, "package-lock.json"), "utf8"));
const errors = [];

const root = lock.packages?.[""];
if (!root) {
  errors.push("package-lock.json has no root package");
}
for (const field of ["dependencies", "devDependencies"]) {
  for (const [name, version] of Object.entries(pkg[field] ?? {})) {
    if (!/^\d+\.\d+\.\d+$/.test(version)) {
      errors.push(`${field}: ${name} is "${version}", not an exact version`);
    }
    if (root?.[field]?.[name] !== version) {
      errors.push(`${field}: ${name} ${version} differs from the lock file (${root?.[field]?.[name] ?? "absent"}); run npm install`);
    }
  }
  for (const name of Object.keys(root?.[field] ?? {})) {
    if (!(name in (pkg[field] ?? {}))) {
      errors.push(`${field}: ${name} is in the lock file and not in package.json`);
    }
  }
}

let nShipped = 0;
let nTools = 0;
for (const [path, p] of Object.entries(lock.packages ?? {})) {
  if (!path) {
    continue;
  }
  const name = path.slice(path.lastIndexOf("node_modules/") + "node_modules/".length);
  if (p.link) {
    errors.push(`${name}: a linked package, not one from the registry`);
    continue;
  }
  if (!p.resolved?.startsWith("https://registry.npmjs.org/") || !p.integrity) {
    errors.push(`${name}: not from https://registry.npmjs.org/ with an integrity hash (${p.resolved ?? "no resolved URL"})`);
  }
  const allowed = p.dev ? tools : shipped;
  if (p.dev) {
    nTools++;
  } else {
    nShipped++;
  }
  if (!p.license || !allowed.has(p.license)) {
    errors.push(`${name}@${p.version}: licence ${JSON.stringify(p.license ?? null)} is not allowed for ${p.dev ? "a build or test tool" : "what ships in the interface"}`);
  }
  if (serverSide.some((re) => re.test(name))) {
    errors.push(`${name}: renders React on a server; the interface is client only`);
  }
}

function walk(d) {
  return readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(d, e.name)) : [join(d, e.name)]));
}
for (const f of walk(join(dir, "src")).filter((f) => /\.(m?[jt]sx?)$/.test(f))) {
  if (serverImports.test(readFileSync(f, "utf8"))) {
    errors.push(`${f}: imports a server renderer of React; the interface is client only`);
  }
}

if (errors.length) {
  for (const e of errors) {
    console.error(`web-deps: ${e}`);
  }
  process.exit(1);
}
console.log(`web-deps: ${nShipped} packages ship in the interface, ${nTools} are build and test tools; versions exact, licences allowed, nothing server-side`);
