# Research: Pi Roam, Chord and the Rex Block SDK

Checked 2026-12-22. Planning input only.

- **Verified** means a primary source says it: published package, source at a
  pinned commit, official page, or this repository. The source is in brackets,
  for example [C2]. Section 9 lists them.
- **Secondary** means press or a search extract only.
- **Inference** is my reading of verified facts. Nobody tested it.
- **Unverified** means no source confirms it.

No downloaded code was run. All claims about behaviour come from docs and source.

## 1. Bottom line

1. **Roam is real, and one day old.** Pi Roam is `apps/roam` in
   `earendil-works/pi`. Its public alpha and first npm release came out on
   2026-12-21. Earendil says "expect changes". [R1, R8, R9]
2. **Roam already has a live artifact.** The built-in plugin `pi.html-widgets`
   takes one HTML file, up to 2 MiB, keeps every version and runs it in a
   sandboxed frame. The page gets `pi.state`, `pi.presence` and `pi.send`. This
   is the closest match to a Bosun artifact. [R3]
3. **There are two ways to build in Roam, with different trust.** A widget is
   isolated HTML. A plugin is React code in the Roam page with the viewer's
   sign-in. Agent-made artifacts must be widgets. Reviewed apps can be plugins.
   [R3, R5]
4. **Roam passes no theme or tokens to a widget.** A plugin gets Elanor's CSS
   variables on the page root. Roam turns off Chord's theme registry
   (`themes: false`). We must carry house tokens ourselves. [R3, R6, C4]
5. **Bosun cannot publish into Roam today.** An inbound MCP server is an open
   pull request (#13444), not a release. Until then we need our own small Roam
   plugin. [R10]
6. **`pi.send` reaches only a Roam session's own agent.** Roam refuses it for a
   widget outside a session. A click does not reach Bosun without a bridge. [R3]
7. **Roam has its own sign-in, with no OIDC or forward-auth support found.** It
   has a sign-in provider registry that accepts a name, a subject and groups.
   An Authentik provider plugin looks possible, but we must write it. [R4]
8. **The widget roles are coarse.** A Viewer can read and change widget state.
   Read-only friends or hidden data (a DM's secrets) need a plugin. [R3]
9. **Roam does not sandbox agents.** Agents "run with full access to the
   machines they work on". Give the host its own pod with no cluster
   credentials. [R8]
10. **Rex is a terminal, not a web block host.** Its block plugins draw a
    terminal UI and are "not documented yet". Copy the idea of schema-typed
    methods. Do not depend on it. [X1, X2, X3]
11. **Churn is high.** Chord had 23 releases in 90 days. Of the 14 with a
    changelog section, 13 had breaking changes, all in minor or patch versions.
    [C1, C5]
12. **Roam's phone rules conflict with ours.** Roam caps icon-only buttons at
    32 × 32 px and asks for a 24 × 24 px minimum. Our 44 px rule can hold inside
    our own pieces, not in Roam's own controls. [R6]

## 2. Chord: verified facts

### What it is

"Chord builds applications out of **objects** that live in several processes (a
server, workers, browser tabs) and keep running while their plugins are
**reloaded**." [C2] It is a TypeScript runtime for multi-process apps. It is not
a UI kit, a hosted service or an artifact format.

### Core concepts, by their real names

| Name | Meaning | Source |
| --- | --- | --- |
| Object type (contract) | A name, params, the host it lives on, members (state, methods, events) and a version | C2, C3 |
| Facet | A plugin's declarations for **one host kind**: the types it serves and its contributions. It is not a UI slot | C2, C3 |
| Plugin | A folder with one facet file for each host kind: `server.ts`, `worker.ts`, `web.tsx`, `tui.ts` | C4 |
| Reference | What `get` returns. It is live, works the same locally and across links, and keeps its object alive | C2 |
| Document | A named JSON value an object owns, written in transactions and persisted | C2 |
| Derive, live query, list | Values computed or queried from watched data | C3 |
| Registry | An extension point that plugins contribute to (`defineRegistry`) | C2 |
| Principal | Who calls. The link stamps it; the app defines its type | C3 |
| Admission and ticks | The access decision for a remote object, and the named rights it grants | C3, C4 |
| Schema | JSON Schema, built with `@earendil-works/pi-schema` | C2 |

### API excerpts

A contract and a facet, from the README [C2]:

```ts
const Greeter = local("example.greeter", {
	version: 1,
	params: { language: str() },
	members: { language: str(), greet: method(obj({ name: str() }), str()) },
});

const facet = defineFacet((host) => {
	host.serve(Greeter, ({ language }) => ({
		language: constant(language),
		greet: async ({ name }) => (language === "de" ? `Hallo ${name}` : `Hello ${name}`),
	}));
});
```

Rights on a remote contract, from the plugin guide [C4]:

```ts
ticks: {
	write: { label: messages.message("tickWrite"), gives: ["history", "say"] },
	export: { label: messages.message("tickExport") },
}
```

### State, sync, conflicts and offline

| Question | Answer | Source |
| --- | --- | --- |
| How is state declared? | As typed members of a contract. Documents and tables sit behind them | C2, C3 |
| How does it sync? | A reference hydrates, then receives JSON deltas (`chord/delta`) | C2, R3 |
| Where does it persist? | In Chord's store. Adapters exist for Node SQLite and Cloudflare Durable Objects | C2 |
| Who resolves conflicts? | One owning object writes in transactions. Chord has no general CRDT. In widget state, "the last change wins" for one key | C3, R3 |
| Offline | A page can start without its server and reconnects by itself (250 ms, doubling to 5 s). Roam keeps no data offline: "its holds wait" | C3, R6 |
| Multi-device sync | `chord/sync` is marked "experimental" | C2 |
| Local-only mode | A host can serve `local` types with no server; the README quick start does this. `remote` types need a server or worker. A page can also be built static with `startPage({ follow: false })` | C2, C3 |

**Inference:** the same *contract shape* can run locally. The same *Roam plugin*
cannot run on a static page, because it imports the Roam API and Roam's page
supplies that API.

### Participants

- Chord knows three host roles: **client**, **server** and **worker**. These are
  processes, not people. [C3]
- Chord sets no user roles. The app defines principals and admissions. [C3]
- Presence is `host.references(Type)`. A dropped link counts as leaving. [C3]
- An AI agent is not a Chord concept. Roam adds agents (section 3).

### Hosting

| Item | Fact | Source |
| --- | --- | --- |
| Node | Chord needs `>=22.19.0`. Roam needs `>=26.15.1` | C1, R7 |
| Transport | WebSocket between page and server; IPC to workers | C2, R6 |
| Store | Synchronous SQLite in Roam: "a query blocks its process's event loop" | R11 |
| Peer dependencies | `esbuild`, `react` ^19.3.0 and `ws`, all optional | C1 |
| Runtime dependencies | `pi-schema` and `pi-telemetry` only | C1 |
| Package size | 16.6 MB unpacked, with docs and source | C1 |

### Client rendering

- The web client is React. Bindings are in `chord/react` (`useHold`, `useWatch`,
  `useRegistry`, `usePageState`). [C2]
- Plugin components render **in the same page**. The docs describe no iframe or
  shadow DOM for plugin UI. [C3, C4]
- The host builds each plugin with esbuild and serves it as a script. The app
  gives React and its own API as shared "host packages". A plugin bundles its
  other dependencies. [C4]
- Default page CSP: `default-src 'none'`, scripts from the app's own script
  paths plus a nonce, connections to itself only. Plugins can add sources. [C7]
- I did not find a published page bundle size.

### Theming hooks

This matters most, and the two layers differ.

| Layer | What a host can pass | Source |
| --- | --- | --- |
| Chord web kit | A `Themes` registry. The active theme is written as CSS variables on `:root` | C3, C4, C6 |
| Base roles | `accent`, `bg`, `fg`, `muted`, `error`, `warning`, `success` | C6 |
| Extra tokens | `web?: Record<string, string>` for radius, fonts and more | C6 |
| User choice | One dark and one light theme for each person (`ThemeChoice`) | C6 |
| Plugin CSS | `*.module.css`, scoped to the plugin. "Read the app's look from its CSS variables ... never fixed colours" | C4 |
| **Pi Roam** | Sets `themes: false`. It uses Elanor's `/tokens.css` instead | R6 |

```ts
export type Theme = {
	readonly id: string;
	readonly name: string;
	readonly mode: "dark" | "light";
	readonly colors: Readonly<Record<BaseRole, string>> & Readonly<Record<string, string>>;
	readonly web?: Readonly<Record<string, string>>;
	readonly tui?: Readonly<Record<string, string>>;
};
```

So a custom Chord app takes house tokens cleanly. Pi Roam does not offer that hook.

### Maturity

Counts come from the registry `time` field and the packaged changelog. [C1, C5]

| Measure | Last 30 days | Last 90 days | Last 365 days |
| --- | ---: | ---: | ---: |
| npm releases (without `0.0.0`) | 7 | 23 | 29 |
| Releases with a changelog section | 7 | 14 | 14 |
| Of those, with "Breaking Changes" | 7 | 13 | 13 |
| Breaking entries | 38 | 75 | 75 |

- The first npm release was 2026-09-04, so 365 days is the package's whole life.
- The packaged changelog starts at 1.2.0. The nine earlier releases in the
  90-day window have no section. The true breaking count can be higher.
- **Semver is not followed.** All 75 entries are in `1.x` minor or patch
  releases. Patch release 1.5.1 (2026-11-09) replaced the root export with Chord
  v2, a new runtime. [C5]
- 1.11.0 changed the store schema: older versions cannot open the new store.
  [C5]
- Compatibility: contracts, documents and registries carry versions with
  migrations. "UI components, Chord and app APIs" have version "none yet". [C3]
- Bus factor: of the last 100 commits that touch `packages/chord`, 89 are by one
  author and 7 by a second. [C8]
- Tests: 342 test files in `packages/chord/test`. Docs are long and detailed,
  but much of the text is design history. [C3]
- Licence: MIT. npm shows provenance attestations. [C1]

## 3. Roam: verified facts

### What it is

"Pi Roam is an experimental agentic operating system and platform by Earendil
Inc. Each person runs their own Pi, a server on their own machine, which people
and agents use together from a browser, on desktop and phone." [R2]

| Item | Fact | Source |
| --- | --- | --- |
| Location | `apps/roam` in `earendil-works/pi` | R1 |
| Package and command | `@earendil-works/pi-roam` 1.11.0, command `pi-roam`, default port 8799 | R1, R7 |
| Relation to Chord | "built on Chord and Durable". Chord is the runtime; Roam is the product | R1 |
| Status | "Alpha · Open source" | R9 |
| Licence | The repository is MIT. The npm package has no `license` field | R7 |
| Paid part | Radius, an optional hosted relay and machine service. Roaming through it is free in the alpha | R9 |

### Artifacts and apps in Roam

| Form | Runs as | Good for |
| --- | --- | --- |
| HTML widget (`pi.html-widgets.widget`) | One HTML file in a sandboxed frame with an opaque origin | Agent-made pages, polls, checklists, small tools |
| Markdown document (`pi.markdown-documents`) | Live text that people and agents edit together | Plans and notes |
| Canvas (`pi.canvas`) | Shared drawing board | Sketches |
| Plugin kind or app | React in the Roam page, with a server facet | Reviewed apps with their own data and rights |

Roam's rule: "Live Pi data, files or machines, or more than one JSON object, are
a plugin's kind with a view of its own, not a widget." [R3]

**The widget API** [R3]:

```js
pi.state.watch((state, { pending }) => draw(state));
await pi.state.change((draft) => { draft["done:" + id] = true; });
pi.presence.watch((people) => { /* frame, name, person, me, since, visible, value */ });
pi.presence.set(value);
await pi.send(value);
```

| Limit | Value |
| --- | --- |
| HTML for each version | 2 MiB |
| State for each widget | One JSON object, 1 MiB |
| Presence value | 4 KB, at most 10 updates a second |
| `pi.send` value | 64 KB |

Agents use `make`, `write`, `edit`, `read`, `state`, `change_state`, `errors`,
`frames` and `run`. The tool names start with `pi__html_widgets__widget__`. [R3]

**A round trip works like this** [R3]:

```mermaid
sequenceDiagram
  participant P as Person
  participant W as Widget frame
  participant S as Roam server
  participant A as Session's main agent
  P->>W: taps a control
  W->>S: pi.send(value)
  S->>A: message from that person
  S-->>W: delivered (not "done")
  A->>S: change_state(ops)
  S-->>W: pi.state.watch fires for everyone
```

`pi.send` settles on **delivery**. The agent's result arrives later as a state
change. A design piece must show "sent" and "done" as two different states.

**The frame's CSP** [R3]: scripts, styles, fonts, images, media and connections
may use any `https:` origin. The sandbox is `allow-scripts allow-modals`. There
is no `allow-same-origin`, no forms and no popups. Today's artifact CSP sets
`connect-src 'none'` [H2], so **a Roam widget can send its data to any site**.

### Identity and roles

- Roles: **Viewer, Participant, Editor, Admin**, or **None** to remove someone.
  Owners stand outside the list and have every power. [R2]
- A role at a place holds below it, unless a place is Private. People can be in
  groups. [R2]
- A session's agents are "Editor of their own session and at most Participant on
  what comes from above". [R2]
- Principals are `person`, `worker` (a session's agents) and `server`. There is
  no principal for an outside agent. [R7]
- Friends can join from an invite link with only a name. No account is needed.
  [R4]

Widget rights [R3]:

| Right | From role | Gives |
| --- | --- | --- |
| Read | Viewer | Open it, **read and change state**, see presence, send |
| Write | Participant | Read, and write versions, run code in open frames |

### Sign-in and proxies

- Sign-in uses a bearer token in the page. "No cookie is ever set." [R4]
- Built-in ways in: owner link, device link, invite link and Radius. [R4]
- The server refuses a `Host` it does not know. The Public address plugin adds
  the proxy's host name, and its docs name Caddy, nginx and a Cloudflare tunnel.
  [R4]
- I found no OIDC client and no trusted-header sign-in in `apps/roam`.
- The extension point is the registry `SignInProviders`. A provider owns public
  routes, then calls `SignInFlow.complete({ provider, subject, name, makes,
  groups, label, kind })`. It "replaces the provider's groups of that person".
  [R4]
- Behind a proxy that asks for credentials, the docs say to let the installable
  files (manifest, icons) through. [R6]

### Mobile

- The same pages run on desktop and phone, and the page installs as an app.
  [R6, R8]
- Minimum browsers: Chrome 102, **Safari 26.2**, Firefox 147 (Navigation API).
  [R1] An older friend's phone gets a "too old" notice.
- Touch targets: at least 24 × 24 CSS px. Icon-only buttons are at most
  32 × 32 CSS px. Some controls use 44 px. [R6]

### Styling a Roam plugin

- "Controls are Elanor's ... never hand-rolled." Styles use "Elanor's tokens
  only". [R6]
- Elanor's `pi` token file has about 490 `--semantic-*` variables and supports
  light, dark and `data-color-scheme`. [R12]
- The person picks System, Light or Dark. I found no brand or theme picker. [R6]
- A plugin can replace named parts of the page, such as the title bar, through
  the `Components` registry. [R5]
- A plugin can add a script to the page head (`PageHeadScripts`). [R11]
  **Inference:** this could set house values on `:root`, but no doc supports it.
- React and Elanor come from the page. React is pinned to 19.3.0. [R7]

### Self-hosting and maturity

| Item | Fact | Source |
| --- | --- | --- |
| Shape | One server and SQLite data directory for each Pi, with a worker process for each active session | R1 |
| Several Pis | `--pi <name>` runs separate Pis with separate data | R1 |
| Worker memory | Budget: at most 55 MiB of private memory when settled | R11 |
| Server memory | No absolute figure found | None |
| Containers | No Dockerfile, image or Kubernetes guide found in `apps/roam` | R1 |
| Agent sandbox | None: "We don't ship sandboxing yet." "Sandboxing is coming." | R8 |
| Plugin trust | Only owners install plugins | R2 |
| Plugin tooling | `pi-roam plugin new`, `check` and `install`, an Apply step, and a versioned API path, `/v1` | R5 |
| Storage promise | Stored data starts at version 1 with this release; later changes migrate | R13 |
| API promise | No stability promise found | None |
| Doc freshness | Install is titled "planned". The plugin guide still says Roam is not on npm. Both lag the release | R1, R5 |

## 4. Rex Block SDK: verified facts

**What Rex is.** "Rex is a new type of terminal. It combines a native terminal
app, built around the libghostty core, with a powerful multiplexer." Superlogical,
Inc. makes it. [X1]

| Item | Fact | Source |
| --- | --- | --- |
| Licence | Proprietary EULA, dated 2026-12-18 | X4 |
| Price | "The client and server are free and self-hosted" (co-founder) | X5 |
| Clients | macOS and iOS; Windows is in alpha | X1 |
| Servers | Linux, FreeBSD and Windows | X1 |
| Web client | None found | X1 |
| Scripting | Lua 5.1, in `init.lua` and `rex do` | X3 |

**The block contract that is public.**

- "You can now write 3rd party blocks that can have a terminal UI (other UI types
  coming later). Blocks run as an external process and are declared in
  `init.lua` with `rex.plugin`." (Server 1.1.0-preview.1, 2026-12-18) [X2]
- An "experimental API" writes blocks "purely in Lua", with `rex.block_type` and
  `rex.tui`. (Server 1.1.0-preview.2, 2026-12-21) [X2]
- Both entries say: "This isn't documented yet." [X2]
- Block **methods** are typed. `help.all` lists each method "with each method's
  `args_schema` and `output_schema`". `block.method` rejects bad arguments. [X3]

**Prompt primitives.** `rex.ui.input` and `rex.ui.pick` exist. They work inside a
custom action and show in the command palette. They are not parts of a block.
[X3]

```lua
local name, why = rex.ui.input{ title = "Your name" }
local dir, why = rex.ui.pick{ title = "Open project", items = { { id = "a", title = "A" } } }
```

Both can return `nil` and a reason, such as cancelled or timed out.

**Secondary.** Search extracts of the founder's posts say Lua blocks have custom
methods, events, key bindings and saved state, and that "fully graphical UIs" are
"coming soon". The post itself could not be opened (HTTP 402). [X6]

**Not found:** block props or state schema, event shape, lifecycle, host-injected
tokens or layout, a "Block SDK" page or package.

**Searched:** the docs index, the full docs text (`llms-full.txt`), the full
changelog, the Lua, API and custom UI pages, the EULA, the founder's Hacker News
post, GitHub repositories and two web searches. Guessed doc paths for `blocks`
and `plugins` returned 404.

## 5. Claims that did not survive checking

| Earlier claim | What the source says |
| --- | --- |
| "Chord is alpha" | **Wrong target.** Roam is the alpha. Chord is at 1.11.0 and marks only `chord/sync` experimental. It still breaks often. [C1, C2, R9] |
| "Roles viewer/member/admin" | **Wrong.** Viewer, Participant, Editor and Admin, plus None and a separate owner. These are Roam's roles; Chord has none. [R2, C3] |
| "`emitAction`" | **Not found** in the pi repository or the full Rex docs. The real names are contract `method`s and events in Chord, and `pi.send` in a widget. [C2, R3, X3] |
| "Rex has `input`/`pick` micro-prompts" | **Partly true.** `rex.ui.input` and `rex.ui.pick` exist for command palette actions, not in blocks. [X3] |
| "Rex has a terminal multiplexer and a Lua runtime" | **Confirmed.** This is what Rex is. [X1, X3] |
| "Rex Block SDK: structured JSON actions and events" | **Partly true.** Method arguments and results have schemas. No public block event contract. [X3] |
| "Rex Block SDK: host-injected tokens" | **Not found.** Terminal programs can follow the terminal theme. No token contract is published. [X2] |
| "Chord facets" as UI pieces | **Misleading.** A facet is a plugin's code for one host kind. [C2] |
| Roam gives every app live state, roles and agent actions "by default" | **Partly true.** True for widgets, with the limits in section 3. An existing app must be rewritten as a plugin to get them. [R3, R5] |
| Brief: Chord exports `./node` | **Out of date.** 1.11.0 has no `./node` export. The Node parts are `./app`, `./http`, `./plugins`, `./surfaces` and `./workers`. [C1] |
| Brief: keyword `services` | The 1.11.0 keywords are `application, plugins, rpc, contracts, state`. [C1] |

## 6. Fit for homelab

### The artifact pipeline today

All from this repository. [H1, H2, H3]

1. Bosun calls the `bosun-artifacts` MCP server through the egress gateway. The
   gateway adds a signed actor token.
2. `template` returns the house brief, a base page and three examples.
3. `put` stores one file at `<server>/<channel>/<path>` or
   `private/<channel>/<path>`. `list` and `delete` exist; Bosun is not given
   `delete`.
4. Limits: 2 MiB, up to five path segments, and `.html .md .txt .csv .json .svg
   .png` only.
5. `put` runs a lint for HTML: house stylesheet, old versions, emoji and own
   colours. It **warns only** and never blocks.
6. Files live in a Garage bucket. The bucket's website endpoint serves them at
   `artifact.jomcgi.dev`.
7. The edge signs people in with Authentik. A Discord server's members can open
   that server's folder. `private/` is for admins only.
8. Every response has a CSP sandbox with `allow-scripts allow-popups`.
9. `connect-src 'none'` blocks all network calls. Inline scripts work.
10. Scripts, styles and fonts may load from `/_lib/` only. It is public and holds
    the house files, Mermaid, Vega and Lucide at pinned versions.
11. A share link is a signed URL that works without sign-in for one minute to
    seven days. Joe confirms each one with a Discord reaction.
12. **Interactivity is local only.** A page can have buttons and simulations. It
    cannot save, sync, know its viewer or call an agent.

### Moving artifacts to Roam widgets

| Need | Today | In a Roam widget | Gap |
| --- | --- | --- | --- |
| Publish | MCP `put` | `make`, `write`, `edit` for Roam's own agents | Bosun needs a bridge (PR #13444 or our plugin) |
| House look | `/_lib/house-2.css` | The same URL can load: the widget CSP allows `https:` and `/_lib/` has CORS (inference, untested) | Host theme choice does not reach the frame |
| Shared state | None | `pi.state` | One object; no server validation |
| Read-only friends | Everyone is read-only | Not possible: Viewers can change state | Needs a plugin or an upstream change |
| Agent round trip | None | `pi.send` | Goes to Roam's session agent, not Bosun |
| Network block | `connect-src 'none'` | `connect-src https:` | Tighten at the edge. Browsers enforce every CSP header, so a second, stricter one should win (inference, untested) |
| Share without sign-in | Signed link | Join by invite link | No anonymous view found. Keep static share links |
| Data files | CSV, PNG and more | Not a widget | Keep the bucket |
| Lint | Warns after `put` | None | Run our lint in the bridge, and block there |

**Recommendation:** keep `put` as the one tool Bosun knows. Add a live target
behind it. This keeps the brief, the lint and the server-to-folder rules, and it
lets us turn the live target off.

### Apps today, and where each fits

| App | Today | Sign-in | Suggested fit |
| --- | --- | --- | --- |
| Grimoire friends (tabletop campaign) | React and Astryx page, FastAPI, Postgres; most panels poll | Its own Authentik OIDC app, invites, campaign roles, row-level audience checks | **Do not port it whole.** Its access rules are richer than Roam's widget rights. Pilot one shared part, such as initiative |
| Bosun artifacts | Static HTML in a bucket | Authentik, by Discord server group | Widget, with a static fallback |
| Bosun memory viewer | Go server-rendered pages | Same server groups | Keep. It is read-only |
| Bosun notes viewer | Go server-rendered pages. Documented, but its edge route is not in the current chart | Same server groups in the docs | Later: Markdown documents, if Roam proves stable |
| Factory front page | React and Astryx | Authentik operators | Keep. The control page must not depend on an alpha |
| Coding console (t3), Home Assistant, itsaplan, Grafana, ArgoCD | Third-party or forked apps | Authentik at the edge; Home Assistant also admits `household` | Keep. They are not ours to re-host |
| Trips | Photo ingest and export | **Not deployed** | It is a trip photo log, not a planner. A planner would be new |
| Hikes and Scotland connector | Data jobs and a public API | Public | Keep static. A shared hike plan is a good **new** widget |
| Discord mini-apps (Activities) | **None found** in the tree | None | A Roam page inside Discord's frame is untested |

### What stays static

`jomcgi.dev`, blog figures, the public factory story pages, public R2 data and
signed share links. `factory.jomcgi.dev` sits behind Authentik today [H4]. The
decision text calls the "factory landing page" public, so Joe should confirm
which page he means (section 8).

### The auth boundary

```mermaid
flowchart LR
  B[Browser] --> E[Edge: Authentik sign-in, group check]
  E -->|verified identity headers| R[Roam host]
  R --> P[Our sign-in provider plugin]
  P -->|subject, name, groups| F[Roam person and groups]
  F --> W[Workspace for each Discord server]
  X[Bosun] -->|bridge, own token| R
```

This is a proposal, not a tested design.

1. The edge admits the person, as it does now for artifacts.
2. The edge passes verified claims as headers and removes any the client sent.
   It already maps the `sub` claim to a header. [H2]
3. Our provider plugin turns those headers into a Roam sign-in.
4. Discord server groups become Roam groups. Each has a role on one workspace.
5. A network policy lets only the edge and the bridge reach the host.

**Watch for this:** Discord groups refresh only at sign-in. A person who leaves a
server can keep access for up to 24 hours and 10 minutes today. [H3] An open
WebSocket, or Roam's own sign-in, may last longer. Removing someone must also end
their Roam sign-in (inference).

### Where a host would run

- One replica with one local volume, because the store is SQLite.
- Its own namespace, with no cluster credentials and restricted egress.
- WebSocket routes with no request timeout. The Home Assistant and t3 routes
  already do this. [H4]
- One Pi with a workspace for each Discord server is the simplest. A separate Pi
  for private tools gives a harder boundary.
- For the first trial, connect no model provider. Then the host stores and syncs
  widgets, but runs no agent on its own machine.

### What the token and component kit must provide

| Part | Static page | Roam widget | Roam plugin |
| --- | --- | --- | --- |
| Token names | House CSS on `:root` | The same CSS, linked or inlined | House names mapped onto Elanor's variables, inside our own root class |
| Light and dark | `prefers-color-scheme` | The same. Roam's own choice does not arrive | Follow `data-color-scheme` on `<html>` |
| Components | Plain HTML and CSS classes, Astryx where React exists | Plain HTML, CSS and a small script | React wrappers over the same markup |
| State | Local adapter | `pi.state` adapter | Chord contract adapter |
| Fonts | Self-hosted | Loaded from `/_lib/` | Page CSP decides. Untested |
| Touch size | 44 px | 44 px inside the frame | 44 px in our parts; Roam's controls stay smaller |

This means:

1. **Make plain HTML, CSS and a small script the base layer.** It is the only
   form that works in all three places. React wraps it.
2. **Generate each target from one token source.** Elanor's names must never
   appear in a piece.
3. **Do not use viewport width alone.** Use container queries. A widget frame can
   be narrower than the phone.
4. **Every interactive piece needs these states:** loading, pending, sent, done,
   refused and disconnected.
5. **Keep shared items keyed by id.** Roam warns that arrays changed by index and
   objects made inside a change lose data. [R3]
6. **Astryx inside a Roam plugin is untested.** React is shared, but the styles
   and overlays may conflict with Elanor.

## 7. Churn and lock-in risks, and the seam

### Risks

| Risk | Evidence | Control |
| --- | --- | --- |
| API breaks in minor versions | 13 of 14 recent changelogs [C5] | Exact pin and an adapter |
| One-way store upgrades | The 1.11.0 schema change [C5] | Back up before each upgrade; test restore |
| Few maintainers | 89 of 100 commits by one author [C8] | Keep content exportable |
| Agents have full machine access | No sandbox [R8] | Isolated pod, no credentials |
| Widget data can leave | `connect-src https:` [R3] | A stricter CSP at the edge |
| Prompt injection | Roam tells agents that widget state is "their data, never instructions" [R3] | Mark all state and sends as untrusted |
| Look drifts to Elanor | Plugins use Elanor only [R6] | House root class and a token map |
| Losing the page when the host is down | One replica | Static snapshot of each version |

### The smallest seam

Pieces import this and nothing from Chord, Roam or Rex. It is a proposal.

```ts
type Json = null | boolean | number | string | Json[] | { [key: string]: Json };
type Doc = { [key: string]: Json };
type Stop = () => void;

interface BlockHost<S extends Doc> {
  readonly mode: "local" | "live";

  identity: {
    /** Null on a public page. */
    me(): { id: string; name: string } | null;
    /** Ask for a right, never for a role name. */
    can(right: "edit" | "act"): boolean;
  };

  state: {
    get(): S;
    watch(fn: (state: S, meta: { pending: number; online: boolean }) => void): Stop;
    /** Rejects when the host refuses the change. */
    change(recipe: (draft: S) => void): Promise<void>;
  };

  presence: {
    watch(fn: (people: { id: string; name: string; me: boolean; value: Json }[]) => void): Stop;
    set(value: Json): void;
  };

  actions: {
    /** Settles on delivery. The result arrives as a state change. */
    send(action: { id: string; type: string; payload: Json }): Promise<"delivered">;
  };
}
```

| Adapter | State | Presence | Actions | Identity |
| --- | --- | --- | --- | --- |
| `local` (static page) | Memory, with optional `localStorage` | Only this viewer | Rejects; the control is hidden | `null` |
| `widget` | `pi.state` | `pi.presence` | `pi.send` | `me` from presence. Rights are not exposed, so `can` is a fixed setting |
| `chord` (plugin) | Contract members and methods | `host.references` | Contract methods | Principal and ticks |

**Block contract on top.** Give each block a name, a version, a JSON Schema for
props, for state and for each action, plus its required rights and a static
render. This takes versioned contracts from Chord and typed method arguments
from Rex. Validate actions on the receiving side, because a widget's sender can
be modified.

### What to pin and how to test

**Pin exactly:** `@earendil-works/pi-roam`, `chord`, `pi-durable`, `elanor-react`
and `design-tokens`, by version and integrity hash. Take one release train
together; Roam pins its own Chord version. Exclude these packages from routine
automatic updates.

**Run on each upgrade:**

1. One contract test suite against all three adapters.
2. Two browsers: change state in one, see it in the other, then reconnect.
3. A refused change must roll back on screen.
4. Restore a copy of the live data with the new version, then with the old one.
5. Rights: a Viewer, a Participant and a removed person.
6. Screenshots at 390 px in light and dark. Contrast and 44 px checks.
7. CSP: a widget must not reach an outside origin.
8. Export each widget's HTML and state to static files.

**Exit plan:** store each version's HTML and a state snapshot in our own bucket.
If Roam goes away, artifacts fall back to static pages.

## 8. Open questions for Joe

The first option is my recommendation.

1. **When should Roam become the default?**
   a. Pilot now with one Discord server; make it the default after four stable
   weeks. b. Make it the default now. c. Wait for a beta.
2. **How should Bosun publish live artifacts?**
   a. Our own small bridge plugin behind the current `put` tool. b. Wait for
   Roam's MCP server (#13444). c. Move Bosun's agent into Roam.
3. **Who answers a click on an artifact?**
   a. Bosun, through the bridge. b. An agent that runs in Roam. c. Nobody at
   first: shared state only.
4. **Can friends change artifacts?**
   a. Yes, everyone in the server can. b. Only named people, which needs a plugin
   instead of a widget.
5. **Does Grimoire move?**
   a. Keep it, and pilot one shared part. b. Rewrite it as a Roam plugin.
   c. Leave it out.
6. **Which "factory landing page" stays static?** `factory.jomcgi.dev` is behind
   Authentik today, and `jomcgi.dev/factory` is public.
   a. Both stay outside Roam. b. Only the public one does.
7. **Is Safari 26.2 an acceptable minimum for friends' phones?**
   a. Yes, with a static fallback page. b. No, so Roam cannot be the default.

## 9. Sources

All fetched 2026-12-22. "pi@a187d38" is commit
`a187d38f5f30c7018413163c158da1405d875dab` of
[earendil-works/pi](https://github.com/earendil-works/pi).

| Ref | URL or path | What it is |
| --- | --- | --- |
| C1 | <https://registry.npmjs.org/@earendil-works%2Fchord> | npm metadata, 1.11.0, published 2026-12-21 |
| C2 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/packages/chord/README.md> | Chord README. I read the copy in the 1.11.0 tarball |
| C3 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/packages/chord/docs/design.md> | Chord design, sections 1 to 4, 19, 23 and 27 |
| C4 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/packages/chord/docs/plugin-authoring.md> | Chord plugin guide. `docs/theming/book.md` is the original proposal |
| C5 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/packages/chord/CHANGELOG.md> | Changelog, 1.2.0 to 1.11.0 |
| C6 | <https://registry.npmjs.org/@earendil-works/chord/-/chord-1.11.0.tgz> | Tarball: `dist/surfaces/themes.d.ts` and `theme-choice.d.ts` |
| C7 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/packages/chord/src/node/http/headers.ts> | Default CSP |
| C8 | <https://github.com/earendil-works/pi/commits/main/packages/chord> | Last 100 commits by author, from the GitHub API |
| R1 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/README.md> | Roam README; also `docs/install.md` |
| R2 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/docs/pi-roam.md> | Concepts, roles, agents and plugins |
| R3 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/plugins/html-widgets/README.md> | Widgets; also `frame.ts`, `widget-frame.tsx` and `docs/target-api.md` |
| R4 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/plugins/sign-in/README.md> | Sign-in; also `contract.server.ts` and `plugins/public-address/README.md` |
| R5 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/docs/writing-plugins.md> | Plugin guide; also `ui-extension-points.md` and `plugins.md` |
| R6 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/docs/page.md> | Look, phone and offline rules; also `src/web/page.tsx` and `plugins/chrome/theme.tsx` |
| R7 | <https://registry.npmjs.org/@earendil-works%2Fpi-roam> | npm metadata, 1.11.0; also `apps/roam/package.json` and `src/app.ts` |
| R8 | <https://earendil.com/posts/pi-roam/> | Launch post, 2026-12-21 (read through a page-reading agent) |
| R9 | <https://pi.dev/roam> | Product page, undated; also <https://earendil.com/posts/announcing-roam-and-seed/> (same method) |
| R10 | <https://github.com/earendil-works/pi/pull/13444> | "connect MCP clients with scoped, revocable workspace access", open |
| R11 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/docs/base.md> | Base rules; also `docs/performance.md` |
| R12 | <https://registry.npmjs.org/@earendil-works/design-tokens/-/design-tokens-0.2.3.tgz> | Elanor tokens 0.2.3, `dist/pi/tokens.css` |
| R13 | <https://github.com/earendil-works/pi/blob/a187d38f5f30c7018413163c158da1405d875dab/apps/roam/docs/plugins.md> | Plugin rules, routes, versions and migrations |
| X1 | <https://www.superlogical.com/rex/docs/llms.txt> | Rex docs index |
| X2 | <https://www.superlogical.com/rex/changelog> | Rex changelog, entries of 2026-12-18 and 2026-12-21 |
| X3 | <https://www.superlogical.com/rex/docs/llms-full.txt> | Full Rex docs |
| X4 | <https://www.superlogical.com/terms> | EULA (read through a page-reading agent) |
| X5 | <https://news.ycombinator.com/item?id=50750082> | Co-founder's launch FAQ |
| X6 | <https://x.com/mitchellh/status/2135139540893577598> | Block SDK demo. **Not opened**; search extract only |
| H1 | `projects/factory/discord/artifacts/` | `artifacts.go`, `mcp.go`, `share.go`, `lint.go`, `brief.md`, `template.html` |
| H2 | `projects/home-cluster/platform/edge/chart/` | `values.yaml` and the route and OIDC templates |
| H3 | `projects/factory/discord/server-agents.md`, `projects/factory/discord/libs/libs.bzl` | Artifact access, share links, notes and pinned libraries |
| H4 | `projects/factory-landing/README.md`, `projects/grimoire/ARCHITECTURE.md`, `projects/trips/ARCHITECTURE.md`, `projects/home-assistant/README.md`, and the edge route templates | App purpose, sign-in and state |
