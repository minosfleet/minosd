// Lint of the interface. Besides the usual rules: only the fetcher of the
// API (src/api) may make a request, so the interface calls nothing that is
// not in the contract, and no code loads anything from another origin.

import js from "@eslint/js";
import reactHooks from "eslint-plugin-react-hooks";
import globals from "globals";
import tseslint from "typescript-eslint";

const requests = ["fetch", "XMLHttpRequest", "EventSource", "WebSocket", "Request"].map((name) => ({
  name,
  message: "Requests go through the generated client and src/api only.",
}));

// The creates that answer with a secret shown once (a hub token, a join
// token, an attach link's address). Their mutation hooks keep the response in
// the mutation cache: the screens call the create itself.
const secretHooks = [
  "useCreateToken",
  "getCreateTokenMutationOptions",
  "useCreateJoinToken",
  "getCreateJoinTokenMutationOptions",
  "useCreateAttachLink",
  "getCreateAttachLinkMutationOptions",
];

export default tseslint.config(
  { ignores: ["dist", "src/api/gen", "node_modules"] },
  {
    files: ["src/**/*.{ts,tsx}"],
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    plugins: { "react-hooks": reactHooks },
    languageOptions: { globals: globals.browser },
    rules: {
      ...reactHooks.configs.recommended.rules,
      // A note for the React Compiler, which the interface does not use.
      "react-hooks/incompatible-library": "off",
      "no-restricted-globals": ["error", ...requests],
      "no-restricted-properties": [
        "error",
        { object: "window", property: "fetch", message: "Requests go through the generated client and src/api only." },
        { object: "navigator", property: "sendBeacon", message: "No beacons: no analytics, ever." },
      ],
      "no-restricted-imports": [
        "error",
        {
          patterns: [
            {
              group: ["**/api/gen/minosd"],
              importNames: secretHooks,
              message: "A secret shown once never goes through the mutation cache: call createToken, createJoinToken or createAttachLink directly (see src/ui/ShownOnce.tsx).",
            },
          ],
        },
      ],
      "no-restricted-syntax": [
        "error",
        {
          selector: `MemberExpression[property.name=/^(${secretHooks.join("|")})$/]`,
          message: "A secret shown once never goes through the mutation cache: call createToken, createJoinToken or createAttachLink directly (see src/ui/ShownOnce.tsx).",
        },
        { selector: "JSXOpeningElement[name.name='select']", message: "Every choice is one menu: use Choice of src/ui/Choice.tsx." },
        { selector: "AssignmentExpression:matches([left.property.name='fetch'], [left.property.value='fetch'])", message: "Stub fetch with vi.stubGlobal: its answers are held to the contract (src/test/contract.ts)." },
        { selector: "Literal[value=/^(https?:)?\\/\\//]", message: "No address of another origin in the interface." },
        { selector: "TemplateElement[value.raw=/^(https?:)?\\/\\//]", message: "No address of another origin in the interface." },
      ],
    },
  },
  {
    files: ["src/api/**/*.ts"],
    rules: { "no-restricted-globals": "off" },
  },
  {
    files: ["src/**/*.test.{ts,tsx}", "src/test/**"],
    languageOptions: { globals: { ...globals.browser, ...globals.node } },
    rules: { "no-restricted-globals": "off" },
  },
  {
    files: ["*.{js,mjs,ts}", "scripts/**/*.{mjs,ts}", "e2e/**/*.ts"],
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    languageOptions: { globals: globals.node },
  },
);
