// Run by `make api-lint` before the lint: refuses to go on unless
// api/redocly.yaml switches every rule of the contract on as an error and
// nothing next to it switches a finding off. The lint reads its rules from
// that file, so a rule set to "off" or "warn" there would pass a document
// the rule exists to refuse.
//
// It reads the file as text, line by line, on purpose: no YAML parser is
// needed, and a line it does not find is a failure, never a guess.
const fs = require('node:fs');
const path = require('node:path');

const dir = path.join(__dirname, '..');
const config = path.join(dir, 'redocly.yaml');

// The rules of Redocly CLI itself that the contract relies on.
const BUILT_IN = [
  'struct',
  'no-unresolved-refs',
  'operation-operationId',
  'operation-operationId-unique',
  'operation-operationId-url-safe',
];
const plugin = require('./minosd-rules.js')();
const own = Object.keys(plugin.rules.oas3).map((name) => `${plugin.id}/${name}`);

const lines = fs.readFileSync(config, 'utf8').split('\n');
const problems = [];
// Redocly CLI reports usage to its vendor unless told not to.
if (!lines.includes('telemetry: "off"')) problems.push('it must contain the line telemetry: "off"');
if (!lines.includes('  - ./lint/minosd-rules.js')) problems.push('it must load the plugin ./lint/minosd-rules.js');
for (const rule of [...BUILT_IN, ...own]) {
  if (!lines.includes(`  ${rule}: error`)) problems.push(`it must contain the line "  ${rule}: error"`);
}
// Settings that change which rules run, or on what, without touching a line above.
for (const line of lines) {
  if (/^(extends|apis|decorators|preprocessors|overrides)\s*:/.test(line)) {
    problems.push(`it must not have the setting "${line.split(':')[0]}"`);
  }
}
// Redocly CLI drops every finding listed in an ignore file next to the configuration.
for (const name of fs.readdirSync(dir)) {
  if (/^\.redocly\.lint-ignore\.ya?ml$/.test(name)) problems.push(`the ignore file ${name} next to it must not exist`);
}

if (problems.length > 0) {
  for (const p of problems) console.error(`api-lint: api/redocly.yaml: ${p}`);
  process.exit(1);
}
