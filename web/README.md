# The minosd web interface

A client-only React application over the public API. Every request goes
through a client generated from `api/openapi.yaml`, so it can do nothing
the API cannot. `make build`, the release and the image embed the
production build into the `minosd` binary, which serves it.

## Developing

```sh
make web-check                          # once, installs the tools from the lock file
go run -tags devserver ./web/devserver  # the API with an invented fleet, on 127.0.0.1:8787
cd web && ./node_modules/.bin/vite      # the interface on http://127.0.0.1:5173, API proxied
```

`-fleet large` gives the development server 1,000 clusters. The development
server checks no credential and is never built into a release
(`make ship-check`).

## Checks

| Target | Fails when |
|---|---|
| `make web-check` | a package is not pinned with an integrity hash, its licence is not allowed, or lint, types or unit tests fail |
| `make web-build` | the production build fails |
| `make web-budget` | a size over the budget: scripts for a direct link 190 kB gzip, the shell 140 kB, a screen 50 kB, styles 20 kB; any web font |
| `make web-timing` | with the processor slowed to the reference machine slowed four times (calibrated each run), a screen from a direct link is not usable in 2 s on 9 Mbit/s or 4 s on 1 Mbit/s, or a move between screens takes over 150 ms at the median or 200 ms once |
| `make web-smoke` | in headless Chromium under a strict content security policy, a screen shows an error or a failed request, a request leaves the origin, something moves when data arrives, axe finds a WCAG 2.2 AA violation, or the keyboard cannot do what the mouse does |
| `make web-embed-test` | the binary does not serve the build byte for byte |

`make check` runs all of them. The interface makes no third-party request
and loads no web font.
