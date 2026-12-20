import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

import { loopbackOnly } from "./scripts/loopback-only.ts";

// The development server proxies the API to the in-memory server of the
// contract, which runs on its own ("Developing" in README.md); the
// production build is plain files that the hub will serve.
//
// That server checks no credential, so Vite must stay on the loopback
// interface: loopbackOnly stops "vite --host" and anything else that would
// serve the proxy to the network or to other names. changeOrigin sends the
// request under the server's own Host, the only one it answers; the headers
// by which it tells another site (Sec-Fetch-Site, Origin) pass unchanged.
export default defineConfig({
  plugins: [react(), loopbackOnly()],
  build: {
    target: "es2022",
    // The budget check reads the manifest to tell the shell from the screens.
    manifest: true,
    sourcemap: false,
    // Every asset is a file of its own origin; nothing is inlined as a data:
    // URL, so the budget sees all of it.
    assetsInlineLimit: 0,
    // Browsers that run this interface support module preloading.
    modulePreload: { polyfill: false },
    reportCompressedSize: false,
    rollupOptions: {
      output: {
        // The dialog of the screens (src/ui/Dialog.tsx) and the retry of a
        // create whose answer was lost (src/lib/issue.ts) are part of the
        // shared shell: several screens and the wizards use them, and the
        // shell has the room. They go into one chunk with the shell's frame,
        // which the entry loads at start.
        // Prism's tokenizer and the read views' colours (src/ui/yaml.tsx) go
        // there too: every screen that shows a text uses them.
        // So do the small parts nearly every screen draws with: the cards,
        // states and value cells (src/ui/parts.tsx, src/ui/bits.tsx), the
        // row menu (src/ui/menu.tsx) and the role checks (src/lib/roles.ts).
        // Left to themselves they are four chunks of a few hundred bytes
        // each that every screen loads on demand, each compressed apart.
        // The YAML editor (CodeMirror, src/ui/editor.tsx and its completion
        // of Talos fields) is one chunk of its own, loaded with the two
        // screens that edit a text; the budget check holds it to its own
        // limit by this name.
        codeSplitting: {
          groups: [
            { name: "frame", test: /\/src\/(shell\/Shell\.tsx|ui\/Dialog\.tsx|lib\/issue\.ts|ui\/yaml\.tsx|ui\/prismSetup\.ts|lib\/kept\.ts|ui\/parts\.tsx|ui\/bits\.tsx|ui\/menu\.tsx|lib\/roles\.ts)$|\/node_modules\/prismjs\// },
            { name: "editor", test: /\/node_modules\/(@codemirror|@lezer|@marijn|style-mod|crelt|w3c-keyname)\/|\/src\/(ui\/editor\.tsx|ui\/fieldCompletion\.ts|lib\/yamlPath\.ts)$/ },
          ],
        },
      },
    },
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    proxy: { "/api": { target: "http://127.0.0.1:8787", changeOrigin: true } },
  },
});
