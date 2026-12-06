# The minosd web interface

A client-only React application over the public API
([ADR-0008](../docs/adr/0008-web-interface.md)), in the frame and the "Admin"
look of [ADR-0088](../docs/adr/0088-console-admin-look.md) (which supersedes
the look of [ADR-0031](../docs/adr/0031-interface-look-and-structure.md)).
It can do nothing the API cannot: every request goes through a client
generated from `api/openapi.yaml`.

It has every screen of the first release: the fleet overview, clusters
(with the wizards that add and remove a cluster), a
cluster (summary, machines, changes, attachment, intent, with applying the
intent and its apply requests, and its targeted layers, and its upgrades
of Talos and Kubernetes with their wizard), machines, a
machine (with the patches that reach it, and "Patch this machine"), the
changes timeline,
access and audit (users, access as role bindings, tokens, the audit log), settings and
about, and the command palette. The hub serves it: `make build`, the
release and the image embed the production build into the `minosd` binary
([the hub](../docs/hub.md#the-web-interface)).

## Layout

| Path | What |
|---|---|
| `src/main.tsx`, `src/App.tsx` | Start-up and the routes: one stable address per screen, each screen its own chunk |
| `src/shell/` | The frame (`Shell.tsx`): the dark top bar with the logo of `docs/brand` in `brand.ts`, drawn by `logo.tsx`, the scope and its menu of clusters (`scope.tsx`, loaded when the menu first opens), the search that opens the palette, the event stream's state, the keys, the theme and who is signed in with the sign-out in its menu (`session.tsx`); the left navigation, the fleet's sections (`screens.ts`) or, on a cluster's and a machine's pages, the cluster's tree with its context card (`clusterTree.ts`, in the order of the digits). Also the keyboard layer (`keys.ts`), the command palette and the keys dialog (`overlays.tsx`, loaded on demand), the theme, the icons |
| `src/table/VirtualTable.tsx` | The one table for long lists: server pages by cursor, sort and filter as request parameters, at most 60 rows in the page, fixed row height. A row that leads to an object opens it from a click anywhere on it (`rowClick.ts`), except on a control of its own, at the end of a selection or with a modifier key; its name stays a link for the keyboard, a middle click and a new tab |
| `src/table/columns.tsx`, `widths.ts` | Column widths in every table: a handle on each header's right edge, dragged, or moved with the arrow keys (Shift for steps of 50 px, Home for the narrowest), double-clicked or Enter for the default; kept per table in this browser's `localStorage`, ignored when storage is blocked. A cut cell shows its full text in a tooltip, measured when the pointer enters it. Dates use widths in `ch` that never cut them |
| `src/screens/` | The screens; each is loaded on demand. A cluster's pages are screens of their own over one frame (`src/ui/ClusterFrame.tsx`: the page header and the facts); the cluster's tree in the navigation leads to them |
| `src/wizards/` | The add and remove wizards of the Clusters screen: a panel at the right (the browser's modal `<dialog>`), opened from the address (`/clusters?wizard=add`, `?wizard=connect&cluster=ID`, `?wizard=remove&cluster=ID`). Each is a part of the Clusters screen in a chunk of its own (`src/screens/ClustersAdd.tsx`, `ClustersRemove.tsx`), loaded when first opened; the one `minosctl` command of each is composed in `src/lib/minosctl.ts` (with the four fields it keeps per cluster in the browser), the states in `src/lib/attachlink.ts` and `detachcmds.ts`, from what the API gives |
| `src/screens/LayerPanel.tsx` | A targeted layer of the intent: the target, the text with the hub's validation (`src/ui/validation.tsx`), Save, Delete. Inline as the Intent tab's edit mode of a layer (`ClusterIntentLayer.tsx`, `/clusters/<id>/intent/layers/<layer>` or `.../new`); a right-side panel loaded on demand on a machine's Patches tab (`MachinePatches.tsx`, `/machines/<id>/patches?patch`), opened by "Patch this machine" (key p, and the ⋯ menu of `src/ui/MachineFrame.tsx`, from either tab), with "Save and apply" to that machine alone on a manage cluster |
| `src/ui/page.tsx`, `src/ui/parts.tsx` | The parts of every page: the page header (crumbs, title, state, one line of facts, actions) and the state badge (an icon and a word), which the frame draws too and so are in the shell; the card with a tinted header, label-value details, the alert band and the ⋮ menu of a row (a popover), which load with the screens. Their styles are in `src/styles/app.css` |
| `src/ui/` | What several screens share (the dialog, `Dialog.tsx`, goes with the shared shell, by a chunk group in `vite.config.ts`, as does `src/lib/issue.ts`): the filter bar, status marks and values, dialogs, the timeline of changes, the issuing of join tokens, names for ids |
| `src/api/fetcher.ts` | The only code that makes a request; the generated client calls it |
| `src/api/gen/` | Generated by orval from `api/openapi.yaml`: do not edit, run `make web-gen` |
| `src/screens/ClusterUpgrades.tsx`, `ClusterUpgradeNew.tsx`, `src/lib/upgrade.ts` | A cluster's upgrades of Talos and Kubernetes, where its agent manages: the list (`/clusters/<id>/upgrades`, `?state=`), an upgrade's page (`/clusters/<id>/upgrades/<request>`, followed on the event stream, with its pause, Continue and run without pauses), and the wizard (`/clusters/<id>/upgrades/new`, `?kind=kubernetes`, `?step=` and `&to=` in the address), five steps on one page each; the words of the checks, the states, the pauses and the plan in `lib/upgrade.ts`, and in `manifestsLeft` the one place that says what a Kubernetes upgrade leaves to its owner |
| `src/screens/ClusterHistory.tsx`, `src/lib/linediff.ts` | A cluster's History tab (`/clusters/<id>/history`, `?kind=` for one kind): the hub's history list in words, and Text and "Diff with N" on the kept versions, compared line by line in the browser (no dependency; a pair too long to compare says so) |
| `src/api/live.ts` | The one event stream per tab |
| `src/lib/` | Logic without a screen: the filter languages, the attention rules, what of a value may be shown (`value.ts`), the ends of a timeline (`timeline.ts`), the attach inventory (`inventory.ts`, over `attach-inventory.gen.json`, generated: do not edit, run `make web-inventory-gen`), the detach dry run (`detach.ts`), formatting |
| `src/styles/` | Plain CSS: `tokens.css` (colours, sizes, both themes) and `app.css` |
| `public/` | Files served under their own names: `theme-boot.js`, which applies the theme before the first paint, and the favicon in the light and the dark theme's colour |
| `handler.go`, `embed_built.go`, `embed_placeholder.go` | Go package `web`: the hub's handler of the interface (addresses, caching, gzip, the security headers) and what it serves. With the build tag `webui` that is `dist/`, embedded; without it, `notbuilt/index.html`, a page that says the interface is not built in, so that `go build ./...` needs no Node |
| `devserver/` | A development server: the in-memory implementation of the contract with an invented fleet, and a built interface from disk through the same handler; its own paths under `/dev/` (POST only) stand in for the agent link and the clock, so that every state of the wizards can be shown (`dev.go`). Compiled only with `-tags devserver` |
| `e2e/` | The smoke tests (Playwright and axe): against the development server, and `hub.spec.ts` against the `minosd` binary |
| `scripts/` | The budget report, the dependency rules, the rule that keeps Vite on the loopback interface, and the test that the logo and the favicon are the ones of `docs/brand` |

## Developing

```sh
make web-check                     # once, to install the tools from the lock file
go run -tags devserver ./web/devserver  # the API with an invented fleet, on 127.0.0.1:8787
cd web && ./node_modules/.bin/vite      # the interface on http://127.0.0.1:5173, API proxied
```

`-fleet large` starts the development server with 1,000 clusters and five
clusters of 200 machines; `-static web/dist` also serves a production build.
The demo fleet also has invented users, role bindings, a token and audit
entries, and two clusters with an intent (`prod-us-gw`, `prod-us-batch`)
and invented reports of the agent against it, given to the in-memory
implementation as an agent's report would be (`devserver/intent.go`).
`prod-us-gw`'s agent says it manages, its cluster takes apply requests, and
it has three ended rollouts: one failed and rolled back, one canceled, one
done (`devserver/apply.go`); it runs upgrade requests, and has one upgrade
that Talos rolled back (`devserver/upgrades.go`). A demo machine's id is
made from its address, as an agent names it. It
cannot show an agent that is stale or has gone offline: the in-memory
implementation has no way to mark one, so the grey "last known" values of
such a cluster are tested only in the unit tests
(`src/screens/lastknown.test.tsx`).

The wizards wait for things that only an agent and time do. The development
server does them on request, on paths of its own outside `/api` that no
client of the contract calls (`devserver/dev.go`):

```sh
curl -X POST http://127.0.0.1:8787/dev/attach/VALUE              # something fetches the link (VALUE: the end of its address)
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/enrol         # the agent joins and reports
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/goodbye       # the agent says goodbye: detached
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/silence       # the agent stops reporting: disconnected
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/expire-links  # the unused links expire now
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/mode/manage   # the agent says it manages (or observe)
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/apply/STEP    # the agent reports a step of the newest unfinished apply request:
                                                                 # take, run, stop, done, fail, refuse, unsure, lost, nottaken
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/runs-upgrades # the agent says it runs upgrade requests, of Kubernetes too and in steps (in the manage mode)
curl -X POST http://127.0.0.1:8787/dev/clusters/ID/upgrade/STEP  # the agent reports a step of the newest unfinished upgrade request:
                                                                 # take, run, pause, step (paused before the next machine), done, rollback, stop
```

### The development server checks no credential

It accepts every request as signed in, and it issues and uses a join token
in memory to give its invented clusters an agent. What keeps that on the
developer's machine:

- **It never ships.** Every Go file of `devserver/` carries the build
  constraint `devserver`, so `go build ./...`, `go install ./...`,
  `go vet ./...` and a release build do not compile it; only a command that
  passes `-tags devserver` does, and the make targets that need it do.
  `make ship-check` fails when any command other than the shipped ones
  builds without a tag, when the built interface or the hub binary that
  embeds it mentions the development server, or when git would not ignore
  its binary.
- **It listens on a loopback address only.** `-listen` takes `127.0.0.1` or
  `[::1]` with a port. A name is refused, `localhost` included: where a name
  resolves is the machine's configuration. After binding, the address the
  listener really has is checked again.
- **It answers only its own origin.** The `Host` header must be
  `localhost`, `127.0.0.1` or `[::1]` with the port it listens on, which
  stops a page whose name was re-pointed at 127.0.0.1 (DNS rebinding). A
  request a browser makes for another site is refused whatever its method:
  `Sec-Fetch-Site` must be `same-origin` or `none`; a browser that does not
  send it is judged by `Origin`. Another port of localhost is another
  origin.

**Do not start Vite with `--host`.** Its development and preview servers
proxy `/api` to the development server, so whoever reaches Vite reaches a
server that checks no credential: `vite --host` would offer it to the whole
network. The configuration (`scripts/loopback-only.ts`) therefore refuses to
start when Vite would serve on anything but `127.0.0.1` or `::1`, when a
name was added to `server.allowedHosts` (left alone, Vite answers only
localhost, names under `.localhost` and IP addresses, which is its guard
against DNS rebinding), or under HTTPS, where Vite skips that check. The
refusal is there to be kept, not worked around.

## Checks

| Target | Fails when |
|---|---|
| `make web-check` | a version in `package.json` is not exact or differs from the lock file; a package does not come from the npm registry with an integrity hash; a licence is not on the list for what ships (MIT, ISC, Apache-2.0, BSD, 0BSD) or for tools (also MPL-2.0, BlueOak-1.0.0, Python-2.0, CC-BY-4.0, CC0-1.0, MIT-0); a package or an import renders React on a server; the lint finds a problem, including a request made outside `src/api` or an address of another origin in the code; the types do not check; a unit test fails, including the one that the logo of the top bar and the sign-in card is the logo of `docs/brand`, its two fixed-colour copies match it, and the two favicon files are the small mark of `docs/brand` in the text colours of `tokens.css`, linked by `index.html` with no `data:` address, and draw nothing but one path, and the one that the keys dialog lists every key a control names in `aria-keyshortcuts`; `src/api/gen` differs from what `api/openapi.yaml` generates |
| `make web-inventory-check` | `src/lib/attach-inventory.gen.json` differs from what `internal/attach/inventory.go` gives; `make web-inventory-gen` writes it |
| `make web-build` | the production build fails |
| `make web-embed-test` | with that build embedded (tag `webui`): a file of `dist/` is not embedded byte for byte, or something else is; a file, fetched through the hub's whole handler with and without gzip, lacks a security header, its type or its caching (`no-store` for `index.html`, a year for `assets/`), or does not answer its `ETag` with 304; `index.html` needs an inline script or style or names a file that is not served; a path under `/api` or `/auth` is answered differently than without the interface; the screens of the handler differ from the routes of `src/App.tsx` |
| `make web-smoke-hub` | the binary of `make build`, started with an identity provider that does not exist: a screen opened from a direct link is not served with its status and the hub's headers, shows a script error or a refusal of the content security policy, asks another origin or a font, or does not show the sign-in with a link that carries its address; a sign-in with the provider unreachable is not a page of the hub with its reason; the sign-out form can be redirected to an origin other than the issuer's, or not to the issuer's; the theme file does not work under the policy; a favicon link of `index.html` is not a file of the hub answered 200 with its type and the hub's headers; a hashed asset is not kept for a year, an unknown asset is a page, or an unknown path of the API is not problem details |
| `make web-budget` | the build is missing, contains a web font, or a stylesheet declares one. It prints the gzip size of the shared shell, of each screen and of a direct link to each screen, and of the styles on first load, against the limits of ADR-0008 (shell 140 kB, a screen 50 kB, a direct link 190 kB, styles 20 kB), and fails over any of them |
| `make web-timing` | alone, on one worker, with the processor slowed four times: a screen opened from a direct link is not usable within 2 s on 9 Mbit/s with 100 ms round trips or within 4 s on 1 Mbit/s with 150 ms, a repeat visit within 1.5 s on the first, or moving between screens exceeds 150 ms at the median or 200 ms once (every screen of the demo fleet, and the lists of 1,000). A time over its limit is tried once more |
| `make web-smoke` | in headless Chromium, on the production build served under a strict content security policy: a screen opened from a direct link shows an error, a failed request or an HTTP error; any request goes to another origin or asks for a font; axe finds a WCAG 2.2 AA violation on the overview or the clusters list, in either theme; anything on those screens moves when data arrives; the keyboard cannot jump, filter, move through rows, open a row, show the keys or search; the clusters list does not sort on the server; a list of 1,000 keeps more than 60 rows in the page or does not page from the server; in a window 1,600 or 2,600 px tall the rows leave blank space in the table; the clusters list scrolls sideways at 1,440 px; the theme override is not applied or not kept; a column of the clusters list cannot be narrowed from the keyboard, widened by dragging its header's edge, kept after a reload and reset by a double click, or its cut text has no tooltip; a date or an instant in a table of the list screens, a cluster's changes and attachment, or a machine is cut at the default widths in a 1,440 px window; a drag or an arrow key on a column's edge does not work with the processor slowed four times and 60 rows in the page (its times against 50 ms at the median and 100 ms at most are reported, and fail only with `MINOSD_ENFORCE_TIMING=1`, like the budget's `--enforce`). For every other screen (each tab of a cluster, the intent's edit mode and a new layer's, machines, a machine and its patches, changes, each tab of access and a user's page, settings, the add and the remove wizard opened from their address): it shows an error or asks another origin from a direct link; axe finds a violation in either theme; anything moves when data arrives; 1,000 machines keep more than 60 rows in the page or do not page and filter on the server; a cluster's changes, the fleet's changes or the overview show a digest of any change of the fleet, or any eight consecutive characters of one; a cluster's pages do not switch with the digits and [ ] in the order of its tree, or the attachment page lacks the detach dry run of `minosctl detach` or shows the inventory that belongs to the wizards; the timeline does not mark where its record starts, or sends a cluster name it could not find; the palette does not find a machine by its hostname through the API; a join token, a hub token or an attach link's address is still in the page, the address, the title, `localStorage` or `sessionStorage` after its dialog or panel closes, or any read of the hub returns it; the add wizard does not open with n and the focus in Name, go on with Enter, fill command 1 from the addresses typed, give command 2 with the pin, pass axe, show "waiting" once the link is fetched and a green "Connected ✓" once the agent joins; the remove wizard does not give the Deployment first, gives the rest of the commands or offers removal from the hub before the goodbye, or moves the focus to that button when the goodbye comes; `/attach` does not open the clusters; an address under a screen that names nothing (`/access/nonsense`) does not show "not found"; a cluster that is gone can be removed from the hub without typing its name; a cluster's intent tab does not move through its paths from the keyboard, a refused intent shows any of its text, or the intent scrolls sideways at 360 px; applying the intent does not open its confirmation with a and the focus on its heading, close it with Esc and give the focus back, start a request with Tab and Enter and land on Cancel at the request's own address, follow the agent's reports over the event stream to a failed end with what to do, keep a request followed from the tab at its own address when it ends, say a refusal (409) in one line naming the rule, cancel in one click, or disable Apply with its reason when requests are off; a machine's Patches tab does not list the cluster's text, its role's layer and its own in that order, p does not open the panel on the machine's own layer, the hub's validation does not say the saved text is valid, a text with an unknown field does not list a problem and hold "Save and apply" while Save stays, the panel fails axe, or Esc closes it with typed text; the history of apply requests does not filter on the server with the filter in its address, or a row does not open its request; a load without a session does not show the sign-in with a link that carries its address or reads anything else, a 503 or no answer shows the sign-in, sign-out (in the menu of who is signed in, in the top bar) is not a form the browser posts with no field, or the page moves when `GET /me` answers late; the palette loses a key typed at full speed on a slow processor; any element of a screen, a panel or a dialog other than the page and the long lists scrolls on its own; a click outside does not close a panel that would lose nothing, or closes one that holds typed data or an unused link instead of saying why at its foot. The tests that add, issue or remove run against a development server of their own |

`make check` runs all of them, `make ship-check` (see "The development
server checks no credential" above), and `make build`, which fails when the
hub binary does not carry the interface of `dist/` (`build/interface-check.sh`;
the release and the image run it too).

## Known limits

- The budget's timings (moving between screens, reaction to a keystroke,
  scrolling, a slow link) are not measured yet; only sizes are, and only as
  a report.
- The contract has no fleet summary and no total in a list. The overview
  counts from the first page of clusters (up to 200) and says so when there
  are more; a list shows how many rows are loaded.
- The clusters list cannot put problems first: the contract sorts clusters
  by name or by creation only. The quick filters stand in for it.
- The palette finds a cluster or a machine by its whole name only. A
  list's filter finds any part: its bare words are sent together as the
  search `q`, and `key:value` words stay filters of their own
  (`name:` and `host:` for a whole name). The match is not highlighted in
  the rows.
- A long list is at most 1,760 px tall (55 rows), so that the 60 rows in the
  page always cover what is shown; in a taller window the space below it is
  empty.
- An event makes a list read again every page it has loaded, at most once a
  second: after scrolling through 1,000 clusters that is ten requests in a
  row for each burst of events. Reading only the object an event names
  needs the list's order and filter to be applied to it, and comes later.
- The contract cannot tell a gap inside a timeline. An agent that was cut
  off and came back (more than its buffer holds) leaves a stretch the hub
  did not observe, and the link protocol knows it, but no field of the
  public API says so: the timeline marks only the ends it can know, the
  time since an agent stopped reporting and the start of the record.
- A change and an audit entry name their machine, cluster or actor by id.
  The names are looked up through the API: the first page of clusters, and
  each other id in the page once. A fleet timeline of many machines asks
  for each machine in the rows it shows.
- The attach inventory in the remove wizard's fold comes
  from the code of `minosctl attach` (`internal/attach/inventory.go`): `make
  web-inventory-gen` writes it to `src/lib/attach-inventory.gen.json`, and a
  Go test (`make web-inventory-check`, also part of `make check`) fails when
  the committed file is not what that code gives. It is what attach
  creates, not what was read from the cluster: the contract has no read of
  the objects of attach in a cluster. `minosctl detach --dry-run`, named on
  the attachment tab, reads them.
- The remove wizard cannot tell on which Talos line a cluster was attached
  (a cluster attached on 1.13 and upgraded keeps the field of 1.13), so it
  gives the removal of both forms, as two commands (Talos 1.13 refuses a
  patch that names the 1.14 document), and a read of the feature that
  prints no key. The control plane addresses are the ones the agent
  reported, as IP addresses or host names only, and can be changed; the
  add wizard has none (no agent has reported) and takes them typed. Every
  command names the kube or Talos context typed, or a placeholder.
- The add wizard tells apart what the API shows: a link unused, expired,
  fetched; an agent joined; the join token the fetch issued expired before
  an agent joined. It cannot say why an agent did not come (an image not
  pulled, a hub out of reach, an enrolment the hub refused for another
  reason): the API has no read of a refused enrolment, so after two minutes
  it shows the two `kubectl` checks for both.
- A Talos setting that lets in more than the agent (a field of the
  owner's own, written before attach) is not shown: the API does not say
  what the feature's lists hold. The remove wizard says to skip command 3
  when the setting was there before attach.
- The favicon is the small mark of `docs/brand`, as two files of the hub
  (`public/favicon-light.svg`, `public/favicon-dark.svg`), each filled with
  the text colour of one theme, with no style and no reference, so the
  content security policy needs no exception for them. `index.html` links
  both with `media="(prefers-color-scheme: ...)"`, so the mark follows the
  system's choice, not the override in the settings: a favicon cannot see
  the page.
  - Chromium honours `media` on an icon link. Firefox ignores it and takes
    the last icon link, and Safari has been reported to do the same. The
    light theme's file is therefore linked last: in those browsers the mark
    is always dark, visible on a light tab bar and faint on a dark one.
  - A colour switch inside one file (`@media` in the SVG) is not used: it
    needs a style element, and Safari ignores it in a favicon.
- The top bar and the sign-in card draw the whole logo,
  `docs/brand/minosd-logo.svg` (the mark with the word), 20 px high, inline
  in the page's script: 2.4 kB of path data (1.1 kB compressed), no font. Its accessible
  name is "minosd".
- A machine's hostname and addresses are text that an agent reported; the
  contract gives them no pattern. They go into a command the page offers
  only when they are an IP address or an RFC 1123 host name
  (`src/lib/commands.ts`); otherwise the command carries a placeholder and
  the reported text is shown apart, quoted. The hub does not refuse such a
  report: that is a change of the contract and of the report check, not
  made here.
- The interface grants, changes and removes role bindings, and disables
  and enables users (`src/ui/access.tsx`, `src/screens/AccessUser.tsx`).
  It issues hub tokens for the whole fleet only; a token limited to some clusters is
  issued through the API.
- A secret issued by the hub (a join token, a hub token) is shown once, in
  a dialog, and kept only in the state of that dialog's owner: never in the
  query or mutation cache, the address, the history entry, browser storage
  or a log. The unit tests issue both kinds on the real screens and walk
  the caches, the history entry, storage and new globals; the lint refuses
  the mutation hooks of the two creates; the smoke test checks the page,
  the address, the title, the history entry and browser storage of the
  production build. A copy held in a closure or a module variable would be
  seen by none of them.
- The dialog of a secret closes only by its buttons: Esc and a click
  outside do nothing but say so at its foot, and the focus starts on Copy. Closing it forgets the value and leaves the
  token valid; the dialog says to revoke a token that was not copied. The
  value is dropped when the page is left for another document. Leaving the
  screen inside the interface (Back, a link) also drops it: the token then
  stays valid, unseen, until it is revoked or expires.
- The copy button needs the browser's clipboard permission; without it the
  value is selected by hand. The clipboard is not cleared afterwards, and
  the dialog says so.
- A create that issues a secret carries an Idempotency-Key. When no answer
  of the hub arrives, the screen says the token may have been issued, and
  the next attempt with the same form repeats the same request, which the
  hub answers with 409 and the id of the first token instead of making a
  second. The interface does not revoke that token itself: the person does,
  in the list.
- The interface signs out through the hub and shows a page at
  `/signed-out`. A 401 of any read or write makes it ask `/me` again, and
  it shows the sign-in card when `/me` answers 401 too
  (`src/api/client.ts`, `src/shell/session.tsx`).
- Two inline style elements of react-aria are allowed by their hashes in
  the content security policy of the hub (`handler.go`), which the
  development server sends too: the one `usePress` adds wherever a
  pressable element is shown, and the one `usePreventScroll` adds while a
  dialog is open, on iPhone and iPad WebKit only. A new version of the
  library that changes the first fails the smoke test until the hash is
  updated. The second is never added in the smoke test's Chromium: a new
  version that changes it is caught by no check, and on an iPhone or an
  iPad a dialog would then raise a refusal of the policy and lose its
  scroll containment. Both hashes were computed from the texts in the
  bundle of `react-aria-components` 1.22.1; a new version of it means
  computing them again.
- A read refused because no role binding grants it shows as a failed
  read with the hub's reason. Who is signed in is read from `GET /me`
  before any screen; the sign-in card and sign-out are described in
  [the hub's documentation](../docs/hub.md#in-the-console).
- The agent of this release does not yet report against an intent: on a
  real hub every machine of a cluster with an intent shows as not compared,
  and the tab says "Not compared yet". The development server's demo fleet
  shows the other states with invented reports.
- A cluster's intent tab counts its nodes and opens a path's nodes from
  the reports of at most 1,000 machines (five pages); past that it says
  the count is of the first 1,000. The counts of each path come from the
  hub and cover every machine. A fold names at most 12 nodes per state and
  says how many more, and names only nodes that differ, lack the path or
  cannot take it. Its paths are read whole, up to the contract's 1,000.
- Applying the intent: the confirmation names the version and the
  cluster's machine count and lists the order as counts of control planes
  and workers; the contract has no read of the planned order, so the agent's
  real order is seen only once it reports. Machines of a request are named
  by their hostname when the request gives the machine's id and the intent's
  reports know it, else by the address the agent reported. The contract carries
  no end of a machine's try window, which is 2 minutes, or 5 when the
  change restarts a control-plane pod: the console says how long the
  machine has been under its try (from the step's start, by the agent's
  clock) and never counts the window down. The
  history shows the newest 100 requests the hub keeps, and has no total.
  Who asked or canceled is shown by kind and id ("user us-2"): a viewer
  cannot read the users list. The Apply button and the setting are shown
  only to an operator or an admin of the cluster, read from `GET /me`.
- The intent's targeted layers (`src/lib/layers.ts` orders them as the hub
  does: roles, then labels, then a machine, then position and id) are
  listed on the Intent tab once there is one, each with its target; a
  machine's Patches tab lists the parts that reach it. The contract does
  not give a node's labels, so a labels layer is listed on every machine's
  tab with what it asks of the node ("if its node has pool=gpu"): whether
  it reaches the machine is the agent's to say. Each part (the text, each
  layer) has a state line. On the Intent tab it counts machines from the
  reports: a machine once per part, by the worst of the part's paths its
  current report names (a report names a path under the last layer that
  reaches the machine and names it, so a machine a part does not reach, or
  whose every path of it a later part overrides, is not counted); the not
  compared are the most the hub counts for any path of the part. On a
  machine's tab it says how many of the part's paths do not match there,
  "not compared" without a current report, and "none of its paths here"
  when the report names none of them. Both name the first path not
  matched. The counts are of the first 1,000 reports, as the tab's are.
- An intent that holds only layers has no paths of its text; the tab then
  says "Not compared yet" and lists the layers.
- The editors validate through the hub (`POST .../intent/validation`) as
  the text is typed, 500 ms after the last key, each new text calling off
  the call before; again before a save and an apply. A problem is shown at
  its line (a button that selects the line), and the line's number is
  marked in the gutter; the text field cannot underline inside a line. A
  save goes with warnings and errors (the hub does not refuse it for
  them); "Save and apply" is held back while the hub finds an error, and
  "Apply" of a saved layer while the agent finds the current version
  invalid on the machine. The panel applies only the version its own save
  made: when the intent's version moved by more than one meanwhile, it
  says so and applies nothing.
- Format and "Rewrite for this Talos line" of the mock-ups are not built:
  without a YAML parser in the browser (a new dependency) a format of the
  text can change a block scalar's value, and the hub has no operation
  that rewrites a text for a line. The panel says the version a save
  makes and which machine an apply changes, not each field's change in
  words, for the same reason.
- The Edit button of the intent tab is shown to everyone who can read the
  cluster; the hub refuses a viewer's save, and the screen says that the
  role does not allow it.
- A refused save of the intent shows the parts the hub refused, each by its
  line, path and reason, and none of the hub's other words: the detail of
  the problem is not shown. The text area cannot mark the refused lines; a
  line number moves the caret to its line.
- `make web-smoke-hub` cannot sign in (there is no identity provider in
  it), so against the real binary it checks the serving and the failed
  reads only; the screens with data are checked against the development
  server, which serves the same build through the same handler.
