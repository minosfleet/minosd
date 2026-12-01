// The API client of the interface, generated from the committed contract
// (../api/openapi.yaml): types, one fetch function per operation and
// TanStack Query hooks. "make web-gen" writes it to src/api/gen; "make
// web-check" generates it again under a scratch root and fails when the
// committed files differ.
import { defineConfig } from "orval";

// The root that src/api/gen and the fetcher live under: this directory, or the
// scratch copy of the check.
const root = process.env.MINOSD_WEB_GEN_ROOT || ".";

export default defineConfig({
  minosd: {
    input: { target: "../api/openapi.yaml" },
    output: {
      mode: "split",
      target: `${root}/src/api/gen/minosd.ts`,
      client: "react-query",
      httpClient: "fetch",
      clean: true,
      override: {
        // Every request goes through one fetcher of our own: same origin,
        // the session cookie, problem details turned into an error.
        mutator: { path: `${root}/src/api/fetcher.ts`, name: "apiFetch" },
        fetch: { includeHttpResponseReturnType: false },
        query: { signal: true },
      },
    },
  },
});
