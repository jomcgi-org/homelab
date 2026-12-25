# Unified design system: architecture plan

Assessment draft, 2026-12-22, on branch `t3/design-system-unification-plan`.
It changes no production file. Each rule change in it needs Joe's decision
(section 12). Joe chose direction 05 Survey on 2026-12-23 (D1), answered
D2 to D6 on 2026-12-24 and answered the last decisions on 2026-12-25.

Read it with the [audit](01-inventory-and-ux-audit.md), the
[ten directions](02-aesthetic-directions.md) and [showcase.html](showcase.html).
The showcase is the working proof of sections 4 to 6.

## 1. What changes

| Part | Today | After |
| --- | --- | --- |
| Colour and type values | Three visual families. At least nine hand copies of the values | One `tokens.json`. Each surface loads a generated file |
| Components | 8 status marks, 6 chart themes, 5 diagram styles, 5 tables, 4 segmented controls | One piece kit with two bindings: plain HTML and React |
| Interactive artifacts | Local only. A page cannot save, sync, know its reader or call an agent | A typed block. It runs local on a public page and live in Roam behind sign-in |
| Guidance | 14 files with 19 contradictions | `docs/visuals.md` is the one law. A surface guide adds only its own limits |
| Checks | The site only. The Bosun lint warns after the page is public | Token gates in CI. A blocking lint and a render gate run before a page is stored |
| Look | Each surface picks its own shape and font | One direction, Survey (D1): a token set and one grammar file |
| Motion | No rule in the guide. Each surface that moves has its own times | One motion layer in the kit. A page author writes none (section 8.1) |

The audit counts are in sections 2, 6 and 8 of the audit.

## 2. Fixed inputs

**Joe's decision, 2026-12-22.** In Joe's words: "Zero local Vs shared wood be good,
unless it's outside of Auth we should default to roam & It should be what we
use for artifacts". This plan reads it as three rules:

1. Signed-in interactive content and agent-made artifacts run in Pi Roam by
   default, with shared state.
2. Content outside sign-in is static and keeps its state local.
3. Both use the same tokens and the same pieces.

**The guide stays the law.** [docs/visuals.md](../../visuals.md) keeps the
neutral ladder, "The interface is ink", colour only in data, and the gates. A
new palette, hue, font or radius needs Joe's decision.

**The site rules stay.** `projects/jomcgi-site/web/DESIGN.md` requirement 1
keeps Astryx first on React surfaces. Rendered pages are checked at 390 px and
1360 px in both schemes.

**Roam facts that shape the plan.** The research note
[_research/roam-chord-rex.md](_research/roam-chord-rex.md) holds the sources.

- Roam is a public alpha. Its first release was 2026-12-21.
- An agent-made page fits Roam's HTML widget: one file of at most 2 MiB in a
  sandboxed frame, with shared state, presence and a send call.
- Roam passes no theme and no tokens into a widget. Our page must carry them.
- Bosun cannot publish into Roam today. A bridge is needed.
- Roam has its own sign-in. It has no OIDC client. A sign-in provider plugin
  can accept a subject, a name and groups.
- A Viewer can read and change widget state. Read-only readers or hidden data
  need a reviewed plugin.
- Chord, the runtime under Roam, had breaking changes in 13 of its last 14
  documented releases.

## 3. The layers

```mermaid
flowchart LR
  canon[docs/visuals.md] -->|sets rules for| tokens[tokens.json]
  tokens -->|generates| outputs[one file per surface]
  outputs -->|colours| pieces[piece kit]
  pieces -->|compose into| blocks[typed blocks]
  blocks -->|run in| hosts[static, Roam, sites, chat, raster]
  gates[gates] -->|stop a failing| hosts
  gates -->|measure| tokens
```

| Layer | Holds | Changes when |
| --- | --- | --- |
| Canon | Rules, gates, the chosen direction, the exceptions list | Joe decides |
| Tokens | One value for each role, light and dark | A gate fails, or Joe picks a new colourway |
| Outputs | The same values in each surface's own names | Tokens change. Never by hand |
| Pieces | Structure and behaviour of each part. No colour literal | A piece gains a state or a fix |
| Blocks | A manifest: state schema, actions, rights, static render | A new kind of interactive content appears |
| Hosts | Where a page runs and what it can reach | Infrastructure changes |
| Gates | Checks that block a failing token, piece or page | A defect class escapes |

A **direction** is two things: the token values and one stylesheet. The
stylesheet holds about 50 lines of structure tokens and at most 300 lines of
grammar. Content markup never changes. The showcase proves this: its four
pages are byte-identical under all ten directions.

## 4. Tokens: one source, generated outputs

### 4.1 One file

The canonical file holds 29 colour roles for light and dark. The prototype is
[tokens/tokens.json](tokens/tokens.json).

| Group | Roles |
| --- | --- |
| Planes | `ground`, `surface`, `band`, `inverse`, `highlight` |
| Ink | `ink`, `ink2`, `onInverse`, `onInverse2`, `onHighlight` |
| Lines | `line`, `edge`, `hairline` |
| State | `good`, `bad`, `warn` |
| Data | `focal`, `comparison`, `third`, with `onFocal`, `onComparison`, `onThird` and three tints |
| Interface | `action`, `onAction`, `select`, `focus` |

A role names a job, never a colour. The guide has no focus token today, and the
audit found four interface blues (C1, C2, C16). `action`, `select` and `focus`
close that gap. All three are ink (D3).

Structure tokens belong to the direction's grammar file: font families, title
scale, corner radius, rule weights, the spacing unit and the chart switches.

Motion tokens are a third group: six durations, three easing curves, a travel
distance and a press scale for each motion level (section 8.1). The prototype
keeps them in `showcase-src/motion.css`. They move into the canonical file in
P1.

### 4.2 Generated outputs

| Output | Consumer | Replaces |
| --- | --- | --- |
| `house-3.css` token block | Bosun artifacts, Roam widgets, notes viewer, Hindsight viewer, runbook pages, the join page | `house-2.css` values, `notes.css`, `app.css`, the runbook `STYLE` string, the join page `_STYLE` string |
| Astryx palette block | `jomcgi.dev`, the factory landing page | Two hand-kept `palette.css` files |
| `vega-lite.json`, `mermaid.json`, table constants | Discord inline images | `render/theme/` and the literals in `render/src/table.rs` |
| Go constants | Alert graphs and alert posts | Literals in `alert-relay/graph.go` and `main.go` |
| `t3-bridge.css` | Inline HTML in a chat host | Nothing today. Each reply invents its own |
| `tokens.flat.json` | A host that injects values; block manifests | Nothing today |

[tokens/out/](tokens/out/README.md) holds a prototype of each output except
the Go constants and the table constants.

### 4.3 Rules

1. **No hand copy.** A surface that cannot load a generated file gets its own
   generator. Go, Rust and Python surfaces get constants.
2. **Generated files are checked in.** A CI check generates them again and
   fails on any byte difference.
3. **Token gates run on each change.** Section 9 lists them.
4. **Published house files stay frozen.** Pages pin a version by hash, as
   today. A token change makes a new version.
5. **Data hues colour data only.** The adapters map today's blue accents onto
   `action`, which is ink.
6. **A host can own the ground.** The chat bridge and a Roam plugin take the
   neutrals from the host. The data hues are checked again at 3:1 on that
   ground.
7. **A raster has one ground.** Discord images use the light values on opaque
   `#FFFFFF`. All ten directions pass 3:1 there.

### 4.4 What the prototype measured

`tools/gates.mjs` takes 1,972 measurements over 17 views: 9 directions, and 4
colourways each for Survey and Plate. Revision 6 of the tokens has 0 hard
failures, 0 warnings and 0 hue exceptions. The full table is in [tokens/gate-report.md](tokens/gate-report.md).

The toolkit also checked the claims in `docs/visuals.md`. Seven of eight agree.
One differs: gate 4, hierarchy.

| Colourway, light | Focal contrast | Context line contrast | Gate 4 by contrast | Gate 4 by OKLab distance |
| --- | --- | --- | --- | --- |
| Jasper | 3.07:1 | 3.50:1 | fails | passes (0.370 against 0.366) |
| Peach | 3.09:1 | 3.50:1 | fails | passes (0.371) |
| Russet | 3.09:1 | 3.50:1 | fails | passes (0.368) |
| Eosine | 3.07:1 | 3.50:1 | fails | fails by 0.001 (0.365) |

A saturated orange reads stronger than a grey of slightly higher contrast,
because WCAG contrast ignores chroma. Joe chose the OKLab measure, with a
context line that is a little lighter, so that Eosine also passes (D4).

## 5. Pieces: one kit, two bindings

### 5.1 The bindings

| Binding | Surfaces | Form |
| --- | --- | --- |
| Plain | Bosun artifacts, Roam widgets, Go and Python pages, chat frames, static exports | Semantic HTML with class names, `pieces.css`, and an optional `pieces.js` |
| React | `jomcgi.dev`, the factory landing page, Roam plugins | The Astryx component where one fits, themed by the generated palette. Where none fits, a shared component that renders the plain markup |

Astryx stays first on React surfaces. The kit serves every surface that has no
React, and it fills the parts that Astryx lacks. A catalog page renders each
piece in both bindings, and a screenshot comparison keeps them equal.

### 5.2 Rules built into every piece

1. **No colour literal.** A piece reads roles only.
2. **No inline `style` attribute.** The site CSP is `style-src 'self'`.
3. **Container queries.** A widget frame can be narrower than the phone.
4. **A chart is a table.** The script draws an SVG from the table at true pixel
   size. With no script the reader gets the table.
5. **A state is a shape and a word.** Colour only repeats good, warning and bad.
6. **Touch.** A control is at least 44 × 44 px. An input uses 16 px text.
7. **Every interactive piece shows these states:** loading, stale, pending,
   sent, done, refused and disconnected.
8. **Shared items have ids.** Roam loses data when two people change an array
   by index.
9. **Motion belongs to the piece.** A page declares no animation. The kit
   binds each move to a piece, and one root attribute selects the level
   (section 8.1).
10. **A change costs its own part.** No style rule searches the whole page
    when one part changes. A `:has()` on the root, the body or the page uses
    child steps only, or the script sets an attribute on the root (section 13,
    the list of a unit plot).

### 5.3 Catalog

R is report, E is explainer, D is decision, C is console, I is inline graphic.

| Piece | Job | Replaces today | Used by |
| --- | --- | --- | --- |
| Hero | Claim title with its numbers, lede, 2 to 4 facts | `.hero`, `.factory-head`, `.kicker` + `h1` | R E D C |
| Stats | 2 to 4 numbers, one marked as the lead | `.stats`, leaderboard stat block, `.row b` | R C |
| Figure | Claim, chart or flow, one source line | `.figure`, `DashboardChart`, runbook `graph()` | R E D I |
| Chart | A table drawn as a line, columns, paired columns, ranked bars or small multiples. A line can show a range and a gap | 6 chart themes | R D C I |
| Flow | Nodes and verb edges, top to bottom on a phone | 5 diagram styles | E I |
| Steps, Timeline | Ordered steps with a state; dated events | `ol.steps`, Astryx Stepper, `.event` list | E R |
| Story | A result told step by step: a figure holds in place while short paragraphs pass, and each one changes it | Nothing today | R E |
| Compare | 2 to 4 options, the pick first and named | `.compare`, `.decision-choices` | D |
| Spec rows | Label and value rows | Chip rows, `.row` | all |
| Table | Numbers right-aligned; stacks or scrolls on a phone. A column can show a bar beside each number, and a head can sort | 5 tables | R D C |
| Callout | Note, good, warning or bad, with the word | `.callout`, `.factory-notice`, `.status-msg` | all |
| State | One mark and word for each state | 8 status marks | C R E |
| Meter | Used against a limit | Hindsight `.bar-svg`, slot counts | C R |
| Code | Scrolls inside its own box | 4 code blocks | E |
| Foot | Source, metric, as-of date, author | `.page-foot`, "Updated" sentences | all |
| Button, Segmented, Tabs, Toggle, Field, Filter bar | Controls | 4 segmented controls, 6 tab and filter styles | C D |
| Rows | A list of records that open in place | `/factory` rows, Hindsight cards | C |
| Action bar | The decision buttons, fixed to the bottom edge on a phone | Nothing shared today | D C |
| Live frame, Presence, Sync, Ballot, Dispatch, Action log, Payload | Shared state and typed actions (section 6) | Nothing today | D C |
| Empty, Loading, Stale, Failed | The states of a part of the data: what is missing and what to do (section 8.2) | Only `/factory` has "Did not load" | all |

The audit lists these as missing on every surface: a shared decision card, a
chart footer, the loading and failed marks, a sideways-scroll cue and a phone
form for a wide diagram. Compare, Foot, the four state pieces, Table and Flow
supply them.

### 5.4 Archetypes

| Archetype | The reader asks | First phone screen | Main pieces |
| --- | --- | --- | --- |
| Report | What happened, and is it good? | Claim title and the lead number | Hero, Stats, Figure, Table, Foot |
| Explainer | How does it work? | Claim title and the first step of the path | Hero, Flow, Steps, Code, Key |
| Decision | What do I pick, and why? | The question and the recommended option | Hero, Compare, Figure, Action bar, Dispatch |
| Console | What needs me now? | The count that needs action and its rows | Hero, Stats, Tabs, Filter bar, Rows, Meter |
| Inline graphic | One finding, inside a chat reply | The whole figure | Figure with one Chart or one Flow |

The audit found seven content types with no template. Each maps to an archetype.

| Missing type | Archetype | Added piece |
| --- | --- | --- |
| Decision card | Decision | none |
| Plan | Explainer | Steps with owners |
| Incident review | Report | Timeline |
| Status update | Report | none |
| Before-and-after proof | Report | Figure pair |
| Timeline of a delivery | Explainer | Timeline |
| Test evidence | Report | Table with State |

**Inline images need a phone layout.** A 760 px image in a phone chat column is
shown near 340 px wide, so 12 px text reads as 5 px. The inline archetype lays
out at 380 px and renders at 2x. Its text then keeps its true size.

### 5.5 One state language

Ten surfaces use ten vocabularies today (audit section 7.3). The kit has one.

| State | Word | Shape | Colour role |
| --- | --- | --- | --- |
| Waiting | Queued | Open square | `ink` |
| In progress | Running | Half-filled square | `ink` |
| With a reviewer | In review | Square with a cut corner | `ink` |
| Needs a person | Blocked | Triangle | `warn` |
| Went wrong | Failed | Cross | `bad` |
| Accepted | Merged | Filled square | `ink` |
| Live and verified | Shipped | Filled square with a tick | `ink` |

Only Blocked and Failed take a colour, so a hue on a state always means
"look here". A person has a round mark. An agent has a square mark. The
grammar file may redraw a shape. It may not change a word or drop one.

## 6. Blocks: typed interactive content

### 6.1 The contract

A block is a piece of interactive content with a manifest. The manifest lets a
host check the content before it runs, and lets an agent write data instead of
script.

```json
{
  "block": "decision",
  "version": 1,
  "archetype": "decision",
  "state": {
    "type": "object",
    "properties": {
      "votes": { "type": "object", "additionalProperties": { "enum": ["garage", "rustfs"] } }
    }
  },
  "actions": {
    "decision.pick": {
      "payload": { "type": "object", "required": ["option"], "properties": { "option": { "enum": ["garage", "rustfs"] } } },
      "right": "act",
      "to": "author-agent"
    }
  },
  "static": "The page shows every option and the recommended one with no script."
}
```

| Field | Rule |
| --- | --- |
| `version` | A state shape change raises it and ships a migration |
| `state` | JSON Schema. Shared items are keyed by id |
| `actions` | Each has a payload schema, the right it needs and its receiver |
| `static` | Each block must read in full with no script and no host |

This takes versioned contracts from Chord and schema-typed method arguments
from Rex. It imports nothing from either. Rex is a terminal; its block
documents are not public.

### 6.2 Behaviour without custom script

Markup binds to the manifest with two attributes. `data-bind="votes"` shows
state. `data-action="decision.pick"` with `data-payload` sends an action.
`pieces.js` does the rest, so most agent-made blocks carry no script of their
own. A block that needs its own script runs only in a sandboxed frame.

### 6.3 The seam

Pieces talk to one small interface. They import nothing from Chord or Roam.

```ts
interface BlockHost<S> {
  readonly mode: "local" | "live";
  identity: { me(): { id: string; name: string } | null; can(right: "edit" | "act"): boolean };
  state: {
    get(): S;
    watch(fn: (state: S, meta: { pending: number; online: boolean; offlineSince?: number }) => void): () => void;
    change(recipe: (draft: S) => void): Promise<void>;
  };
  presence: { watch(fn: (people: Person[]) => void): () => void; set(value: Json): void };
  actions: { send(action: { id: string; type: string; payload: Json }): Promise<"delivered"> };
  parts: {
    get(name: string): { status: "loading" | "ready" | "failed"; at?: number; cause?: string; tries: number };
    watch(fn: (name: string) => void): () => void;
    reload(name: string): void;
  };
  now(): number;
}
```

`parts` gives the state of each named part of the data, for section 8.2. `at`
is the time of the data, and `offlineSince` the time of a lost connection.
`now()` is the clock of the host, so an age is right on a device with a wrong
clock.

| Adapter | Runs | State | Actions | Identity |
| --- | --- | --- | --- | --- |
| `local` | Public static pages, share links, exports | Memory, with optional `localStorage` | Hidden: the control does not render | None |
| `widget` | Roam HTML widget | `pi.state` | `pi.send`, through the bridge | The reader's name from presence |
| `chord` | Reviewed Roam plugin | Contract members | Contract methods | Principal and rights |

The showcase holds the `local` adapter and a simulated live one, so each
direction shows the live states today.

### 6.4 The life of one action

```mermaid
stateDiagram-v2
  [*] --> Idle
  Idle --> Armed: reader presses
  Armed --> Idle: reader presses Undo
  Armed --> Sending: 4 seconds pass
  Sending --> Sent: host accepts delivery
  Sending --> Waiting: connection is down
  Waiting --> Sending: connection returns
  Sent --> Done: receiver changes state
  Sent --> Refused: receiver rejects it
  Done --> [*]
  Refused --> Idle
```

Roam settles a send on delivery. The result arrives later as a state change. A
piece must show "Sent" and "Done" as two states, with a word for each.

### 6.5 Trust rules

1. The receiver validates each action against the manifest. A reader can
   modify a widget's sender.
2. State and action payloads are data. An agent never reads them as
   instructions.
3. Widget state holds nothing secret.
4. The Armed state names what is sent and who receives it.

## 7. Roam behind sign-in

### 7.1 The boundary

| Content | Reader | Host | State |
| --- | --- | --- | --- |
| `jomcgi.dev`, blog figures, the public factory story, public R2 data, signed share links | Anyone | Static | Local |
| An agent-made artifact for a Discord server | Signed-in members of that server | Roam widget, with a static copy of each version | Shared |
| A reviewed app with its own data or finer rights | Named people | Roam plugin | Chord contract |
| `factory.jomcgi.dev` | Operators | Roam plugin, after stage R3 (D11) | Chord contract |
| The coding console, Home Assistant, Grafana, ArgoCD | Operators | As built today | Their own |

Joe chose to move the factory control page into Roam (D11). It then depends
on the Roam host. The other control pages are products with a host of their
own and stay as built.

### 7.2 Target flow

```mermaid
flowchart LR
  bosun[Bosun] -->|puts page and manifest| service[artifact service]
  service -->|stores each version| bucket[static bucket]
  service -->|publishes live copy| bridge[bridge plugin]
  bridge -->|makes the widget| roam[Roam host]
  reader[signed-in reader] -->|opens| edge[edge: Authentik and group check]
  edge -->|passes verified identity| roam
  edge -->|serves share links and fallback| bucket
  roam -->|sends reader action| bridge
  bridge -->|forwards validated action| bosun
```

`put` stays the one tool that Bosun knows. The service runs the lint and the
render gate first. A failing page reaches neither the bucket nor Roam.

### 7.3 Boundary rules

1. **The edge is the only way in.** A network policy lets only the edge and the
   bridge reach the Roam host.
2. **Authentik is the identity source.** Our sign-in provider plugin turns the
   edge's verified claims into a Roam person and groups. Roam's own invite
   links stay off for these workspaces.
3. **One workspace for each Discord server.** The server's group holds one role
   there.
4. **Removal ends the session.** Groups refresh only at sign-in today, so
   access can last 24 hours and 10 minutes after a person leaves. The removal
   job must also end that person's Roam sign-in.
5. **A widget reaches no network.** Roam's frame allows any `https:` origin.
   The edge adds a stricter policy on widget frames.
6. **The host holds no credentials.** It runs in its own namespace with
   restricted egress and no cluster access. The first trial connects no model
   provider.
7. **The bridge validates.** It checks each action against the manifest before
   the action reaches Bosun.
8. **Public content never loads from the Roam host.**
9. **Finer rights need a plugin.** A widget cannot give a read-only reader or
   hidden data.

Rules 2, 4 and 5 rest on inference from Roam's documents. Stage R0 tests them.

### 7.4 Moving Bosun artifacts

| Stage | Outcome | Exit check |
| --- | --- | --- |
| R0 Prove | A pinned Roam host in a test namespace. One hand-made widget carries house tokens and pieces at 390 px | The conformance suite in 7.5 passes. Memory use is measured. A restore works |
| R1 Bridge | `put` accepts a live target behind a flag. Each version also lands in the bucket | A page made by Bosun opens as a widget and as a static copy |
| R2 Default | Interactive artifacts are live for each signed-in server, with shared state only (D7, D9) | The static copy still serves share links and old browsers. Lost state and failed sign-ins are counted |
| R3 Round trip | A reader's action reaches Bosun through the bridge, and the result returns as state | Each state of 6.4 shows correctly in two browsers |
| R4 Control page | `factory.jomcgi.dev` runs as a reviewed plugin (D11) | An operator can do each task of the page of today |

Joe chose the default without a pilot (D7). The first plan had a pilot of four
weeks with one Discord server between R1 and the default.

Data files stay in the bucket. Reports with no shared state stay static pages,
with the same tokens and pieces. A reviewed plugin pilot comes after R2: one
shared part of Grimoire, such as initiative, or a shared hike plan.

### 7.5 Guards against churn

| Risk | Control |
| --- | --- |
| Breaking changes in minor releases | Pin Roam, Chord, Durable and Elanor by exact version and hash. Take one release train together. Exclude them from automatic updates |
| A one-way store upgrade | Back up before each upgrade. Restore with the new version and with the old one |
| Roam's API moves | Pieces use only the seam. One adapter file changes |
| The look drifts to Roam's kit | A widget carries house tokens. A plugin maps house names onto the host's variables inside our own root class |
| The host is down | The static copy of each version serves |
| Few maintainers | Each version's HTML and state snapshot stay in our bucket |

**Conformance suite, on each upgrade:**

1. One contract test suite runs against all three adapters.
2. Two browsers: a change in one appears in the other, also after a reconnect.
3. A refused change rolls back on screen.
4. Rights: a Viewer, a Participant and a removed person.
5. Screenshots at 390 px in light and dark, with the contrast and target checks.
6. A widget cannot reach an outside origin.
7. Each widget exports to static HTML and a state file.

**Exit plan.** If Roam goes away, artifacts fall back to the static copies. The
block contract and the pieces stay valid, because they depend on the seam only.

### 7.6 What the kit must carry, because Roam does not

| Gap | Kit answer |
| --- | --- |
| No tokens reach a widget | The page inlines or links the house token block |
| Roam's Light or Dark choice does not reach the frame | The page follows `prefers-color-scheme` |
| Roam's own icon buttons are at most 32 px | Our 44 px rule holds inside our pieces. Decisions never sit in Roam's bar |
| Minimum browser is Safari 26.2 | The edge serves the static copy to an older browser |
| No anonymous view | Signed share links keep the static copy |

## 8. UX and accessibility contract

Each rule sits in a piece, so an author cannot forget it. A gate proves it.

| Rule | Built into | Proved by |
| --- | --- | --- |
| No sideways page scroll at 360 to 390 px | Page; Table and Code scroll in their own box | Render gate: overflow |
| Targets of 44 px, 8 px apart | Button, Tabs, Toggle, Rows, Action bar | Render gate: target size |
| Inputs use 16 px text | Field | Render gate: computed size |
| Text of 14 px or more; chart ticks 12 px | Type scale; charts draw at true pixel size | Render gate: computed size after scaling |
| Text 4.5:1, secondary text 5:1, marks 3:1 | Token roles | Token gates; render gate on real pixels |
| The first phone screen shows the claim and the lead number | Hero, Stats | Lint: a claim title holds a number. Render gate: position |
| No blank area taller than a quarter screen | Charts fit their data; Empty names the cause | Render gate: dead space |
| A state is a shape and a word | State | Lint: a mark has a word |
| Direct labels; source, unit and date once | Chart, Figure, Foot | Lint: a figure has a claim and a source line |
| Colour is never the only carrier | Deltas carry a sign; picks carry "Recommended" | Lint; greyscale screenshot |
| Motion inside the budgets of section 8.1; reduced motion gives the still page | Motion tokens; each move belongs to a piece | Lint: a page declares no animation. Render gate: section 8.1 |
| Visible 2 px focus ring | `focus` role | Token gates; render gate |
| Light and dark are equal | `light-dark()` in every role | Render gate runs both |
| Loading, empty, late, failed and offline are designed (section 8.2) | Part; Sync | Render gate with a fixture for each state |

### 8.1 Motion

`docs/visuals.md` has no motion rule today, and each surface that moves uses
its own times ([audit 5.3](01-inventory-and-ux-audit.md#53-series-type-shape-and-motion)).
Round one of the showcase capped motion at 200 ms. Joe then asked for
transitions and interactions that feel clean and engaging, so the kit gets a
motion layer.

**The rule.** The interface is quick and quiet. The data draws. It mirrors the
colour rule: the interface is ink, and colour belongs to data.

| Level | Adds | A control | A data draw |
| --- | --- | --- | --- |
| Still | Nothing moves. It is the reduced-motion form of every level | 0 ms | 0 ms |
| Quiet | Press, Slide, Unfold, Swap, Wash, Turn, Sheet, Sort, Settle | 200 ms | none |
| Plotted | Arrive, Count, Plot, Route, Fill, Pin | 220 ms | 700 ms |
| Lively | Springs that go past the mark, Reveal on scroll, a reading route | 300 ms | 1.1 s |

| Move | Piece | What the reader sees |
| --- | --- | --- |
| Press | Button, Segmented | The control gives under the finger and springs back |
| Slide | Tabs, Segmented | The mark of the selection moves to its new place |
| Unfold | Rows | A row opens to its own height |
| Swap | Dispatch, Action log | The action line comes in. The undo bar drains at one speed |
| Wash | State, Sync | A changed word shows a tint that fades |
| Turn | Page | A theme change cross-fades |
| Arrive | Hero and the first screen | The blocks come in, in reading order |
| Count | Stats, Meter | Each digit rolls to its value |
| Plot | Chart | A line draws with a pen. Bars grow from the baseline. A unit plot draws from its oldest square to its newest |
| Route | Steps, Timeline | The route runs from waypoint to waypoint. Survey's grammar |
| Fill | Meter | The cells fill in order |
| Pin | Presence, Ballot | A new person or choice drops in |
| Scrub | Chart, Meter | A touch shows the value under the finger, on every chart form. Small multiples answer together. Every level has it |
| Nudge | Unit plot | After a tap, a click, the end of a slide or a key, the page scrolls by the smallest amount that shows the whole answer. It never moves in a peek or under a finger |
| Thread | Unit plot | A press holds a square. A line draws from it to each linked item in 240 ms, and the other squares fade in 120 ms. At Quiet the lines fade in. A release fades the squares back |
| Sort | Table | The rows slide to their new order in 200 ms |
| Step | Story | The scroll selects one step. The figure goes to the state of that step, forward or back |
| Sheet | Rows | A row grows into a sheet of its own, and the sheet closes back into the row. It takes 240 ms to open and 200 ms to close, at Quiet and at Plotted (D18) |
| Settle | Part | A part that waited gets its data. Its frame stands, and the data fades in over 200 ms. At Plotted a chart draws when its own data comes. A message comes as Swap does, and an empty list closes to its sentence |

Rules:

1. **A page author writes no motion.** Each move belongs to a piece. The root
   attribute `data-motion` selects the level.
2. **Every level ends in the same page.** When the moves end, the layout and
   the pixels equal the Still page. A screenshot, a print and the render gate
   use Still.
3. **Motion never delays reading.** At Plotted, all text of the first phone
   screen reads within 350 ms, and each number is final within 1 s.
4. **Reduced motion gives Still.** Motion carries no information by itself:
   the final state shows all of it.
5. **A control answers in the same frame.** A move never blocks input, and a
   new input ends the move or gives it a new target. A hover shows at once
   and leaves in 140 ms.
6. **A data draw runs once** for each element in a page view. Nothing loops,
   except a sync mark while a change is on its way and the undo countdown.
7. **Cheap properties first.** Transform, opacity, clip-path and stroke
   offset carry each move. A small mark can also change its colour: a meter
   cell, a changed word, the mark of a selection. Height moves only when a row
   unfolds or a list closes to its sentence. Blur exists only at Lively, on
   the title, and it ends sharp.
8. **Nothing lies under or over data**, except the scrub line or the ring of
   the current square while a reader uses it.
9. **A story is a document first.** Without script, in print, in an inline
   host and in a low window each figure is whole and stands above its steps.
   Scrub is off while a step holds parts of the figure back.

The prototype is [motion.css](showcase-src/motion.css) and
[motion.js](showcase-src/motion.js), with [story.css](showcase-src/story.css)
and [story.js](showcase-src/story.js) for the story piece, and
[sheet.css](showcase-src/sheet.css) and [sheet.js](showcase-src/sheet.js) for
the sheet. [HOOKS.md](showcase-src/HOOKS.md) lists the hooks.
[survey-round-2.html](survey-round-2.html) shows the four levels on the Survey
pages, [survey-round-3.html](survey-round-3.html) shows the story page,
[survey-round-4.html](survey-round-4.html) shows the sheet,
[survey-round-5.html](survey-round-5.html) shows the touch on each chart form
and [survey-round-6.html](survey-round-6.html) shows Plotted and Quiet on
three real pages. [survey-round-8.html](survey-round-8.html) shows Settle.
Joe chose the default on 2026-12-23 (D16): Plotted for a page that shares
information, Quiet for a console.

### 8.2 Data states

The audit found a live page that answered a failed read with the words "Story
not available.", with no cause and no button
([U4](01-inventory-and-ux-audit.md#71-findings)). Only `/factory` has a mark
for data that did not load. The kit gets one model for each page.

**The rule.** A part of a page that gets its data together has a name and a
state. The author writes the frame and one sentence, the host gives the
state, and the kit shows it.

| State | The part shows | The reader can |
| --- | --- | --- |
| Loading | Its frame. The word "Loading" comes after 400 ms | Use each other part |
| Empty | One sentence of the author: what is not there | Read on. Nothing is broken |
| Late | Its data, with a triangle and the age | Use the data |
| Failed | The cause of the host and one button, "Try again" | Try again. Each other part works |

Rules:

1. **A part keeps its place.** A chart, a meter and a row of numbers have one
   height in each state. A list is as high as its rows.
2. **Data stays.** Late data and data without a connection stay on the page
   and work.
3. **One cause, one place.** A lost connection is the Sync line, and the line
   stays in view. A late source is one mark at its part.
4. **The words say what to do.** A failure has a cause and one button. A
   state that needs no action has no button.
5. **A quick load shows nothing.** A state word waits 400 ms.
6. **A page with no host says its age.** The kit writes the age after the
   date, with a mark when the page is older than its author allows.

The prototype is in [pieces.js](showcase-src/pieces.js), and
[HOOKS.md](showcase-src/HOOKS.md#data-states) has the contract and the state
diagram. [survey-round-8.html](survey-round-8.html) shows a console in five
states and a report with no host
([the round](02-aesthetic-directions.md#round-eight-the-states-between)).
Joe chose these rules on 2026-12-24 (D21).

## 9. Gates

```mermaid
flowchart LR
  author[agent writes page] -->|submits| lint[lint: structure and rules]
  lint -->|passes to| render[render at 390 and 1360, light and dark]
  render -->|measures| measure[overflow, sizes, contrast, dead space]
  measure -->|returns screenshots and failures| author
  measure -->|passes| store[store and publish]
```

| Gate | Checks | Runs | Blocks |
| --- | --- | --- | --- |
| Token gates | 12 hard gates: text, line and focus contrast, status words, data fills, text on planes, separation under three colour-vision types, hue rule, constancy across themes, the overprint colour | CI, on each token change | Merge |
| Drift | Generated files equal a fresh run | CI | Merge |
| Lint | House file and version, no colour literal, no inline style, no emoji mark, claim title, source line, state words, manifest valid | Artifact service, before storage. CI for templates | Storage |
| Render | Overflow, target size, input size, computed text size, rendered contrast, dead space, label overlap and clipping, fonts loaded, console and CSP errors | Artifact service, before storage. Site CI, as today | Storage, merge |
| Motion | The end state equals the still page. Nothing runs under reduced motion. The reading budget holds. No style of the layer stays on an element | With the render gate | Storage, merge |
| Look | The author agent receives the four screenshots and must read them | With the render gate | Nothing by itself. It feeds the retry |
| Visual change | Catalog screenshots against goldens | CI, on a piece or token change | Merge, with an approved-change path |
| Conformance | Section 7.5 | On each Roam upgrade | The upgrade |

Three changes matter most.

- **The lint blocks before storage.** Today it warns after the page is public.
- **The author sees the page.** Today Bosun never sees what it made. The audit
  found text at 3 px to 10 px that passed every gate.
- **Tokens are measured in CI.** Today no script checks the guide's gates.

The render gate needs a headless browser beside the artifact service. The site
tests already use one. Section 13 lists where it runs as an open point.

## 10. Roadmap

Each phase ships by itself. A later phase does not block an earlier one.

| Phase | Outcome | Main work | Exit check |
| --- | --- | --- | --- |
| P0 Decide | Joe picks a direction and answers D1 to D6 and D16 to D21 | Read the showcase and the rounds on a phone. D1 to D6 and D16 to D21 are done | Decisions recorded in `docs/visuals.md` |
| P1 Foundation | One token source with gates and generators | Move `tools/` and `tokens/` to `projects/shared/design-system/` (D6). Add the drift check. Record in the guide the direction, the answers to D2 to D5, the new rows of section 11 and the full Drift table. Fix contradictions C1 to C19. Point `docs/agents/reference.md` at the guide | Token gates and drift check run in CI |
| P2 Artifacts | Bosun pages use the new kit and pass a blocking gate | `house-3` from the showcase pieces and their motion layer. Brief and templates for five archetypes. Blocking lint. Render gate. New Discord image theme and the 2x phone layout. Chat bridge | A page made by Bosun passes the render gate at 390 px. The author receives its screenshots |
| P3 Sites | React surfaces and server pages share the tokens and pieces | Generated Astryx palette. Shared components for Compare, Foot, State and the state pieces. Viewers, runbook pages and the join page load `house-3`. The landing page and the two Grimoire themes take Survey (D13) | One state mark on every surface. Site tests pass |
| P4 Live | Signed-in artifacts run in Roam | Stages R0 to R4 | Section 7.4 |
| P5 Retire | Old copies are gone | Remove the five technical-drawing copies. Split the archive out of `.impeccable.md`. Rewrite the pages that load `house-1` onto `house-3`, then remove it (D15) | A search finds one source for each value |

P1 and P2 need no Roam decision. P4 starts with R0, which can run beside P1.

Joe started phase 1 on 2026-12-25, with stage R0 beside it. Phases 2 and 3
follow without a new decision. Each phase ships as small pull requests through
CI, review and the merge queue.

Delivery found two facts on its first day. First, a Roam host was live: another
session built `projects/roam/` on 2026-12-24, with sign-in through Authentik, a
model broker and guidance for widgets. Stage R0 is therefore its open exit
checks: the Survey tokens in that guidance, a backup with a proven restore, and
tests for the member rules. Second, Bosun cannot publish a page today. The
removal of factory v1 on 2026-12-15 took the artifact service and the Job that
uploads `/_lib/`, and a Bosun turn has no tools. P2 restores the upload and the
service first, and Joe decides where Bosun gets its tools back
([the pull requests of P2](04-phase-2-pull-requests.md)). The audit read the
code of the service and did not check that it was deployed.

## 11. Exceptions

An exception has a scope, a reason and the gates it still passes. A new one
needs Joe's decision. The list stays in `docs/visuals.md`.

| Exception | Keeps | Still follows |
| --- | --- | --- |
| Discord inline images | Opaque `#FFFFFF` ground, light values | Token roles, 3:1 fills on white, the 2x phone layout |
| Blog figures | The Haynes workshop-manual register | The text floor of D5 (11 px today, C7), status colours never as data (C18) |
| Home page hardware unit | Its `--home-*` tokens and its always-dark glass | Contrast gates. The generated palette does not define the glass |
| Maps | The map style | Text and target sizes around the map |
| Host-themed surfaces: GitHub Mermaid, Grafana, Home Assistant, Discord embeds, the itsaplan patch | The host's colours | Structure rules: claim titles, 12 nodes, verbs on edges, state words |
| Chat frames | The host's ground and neutrals | House data hues, checked at 3:1 on the host ground |
| Roam's own page controls | Roam's kit | Nothing of ours sits in them |
| The lifecycle dial of the site (`/factory/models`) | Four hues of its own, one over the cap | 3:1 on its grounds, and a word beside each hue |

The first four rows are in the guide today. On 2026-12-25 Joe accepted the
next three: each is a host that we cannot restyle. P1 adds them to the guide.
Grimoire is no exception: Joe chose that it takes Survey (D13).

The row "Home page hardware unit" ends when S34 of P3 lands. On 2026-12-25
Joe chose a redraw of the home page in Survey that keeps its interactions
([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2699#comment-38350)).

The dial has four hues that no colourway lists (`palette.css:53-56`), and the
guide caps a chart at three. Joe allowed that for this dial (HOME-1811). Only
a comment in `palette.css` records it, so P1 also adds its row to the guide.
Round seven shows one way under the cap: four states as two hues and a grey,
each full or hollow.

## 12. Decisions for Joe

Joe decided all 21 between 2026-12-23 and 2026-12-25. Each entry gives the
choice, and then the other options.

### Before P1

**D1. Which direction becomes the house grammar?** Decided on 2026-12-23:
**05 Survey**. Its [brief](02-aesthetic-directions.md#05-survey-the-map-sheet)
has the rules. The choice brings these changes to `docs/visuals.md`, to record
in P1:
- New fonts: Source Sans 3 and Source Serif 4. With JetBrains Mono the payload
  is 207 KiB.
- New hues: route red, map blue and woodland green.
- Blue-tinted neutrals, radius 2, tint washes that carry meaning, and spaced
  capitals on section kickers.
- No pattern under data. Joe found that the grid ground of round one made a
  chart harder to read.

The advice before the choice was 04 Manual, then 02 Unigrid, then 01 Ink.

**D2. Migrate, or carry forward?** Decided on 2026-12-24: **a phased
migration, P1 to P3** (section 10): the tokens and the gates, then the Bosun
artifacts, then the sites. It replaces the choice of 2026-12-05, carry forward
with no migration. The Drift table of the guide names 5 surfaces, and the
audit found 15 more that the carry-forward rule does not name. The choice
brings one change to `docs/visuals.md`, to record in P1: the Drift paragraph
names the phase of each surface in place of "No migration is scheduled". The
rules for new work, changed work and new values stay.

The other options were carry forward only, and P1 followed by carry forward.

**D3. Does any interface part keep a hue?** Decided on 2026-12-24: **no.**
`action`, `select` and `focus` are ink, so colour appears only in data. The
guide gets a focus token, which it does not have today. Blue leaves the
interface of the Bosun artifacts and of the site: the pick, the current step
and the focus ring (C1, C2, C16).

The other options were blue for the focus ring only, and a hue that the
direction chooses, as Flight Deck and Blotter do for selection.

**D4. How is the hierarchy gate measured?** Decided on 2026-12-24: **by OKLab
distance from the ground.** The focal mark is also at least 1.5 times the
stroke weight of a context line. The light context line moves from `#86868c`
to `#88888e`. Its contrast is then 3.40:1 and its distance 0.359, so that all
four colourways pass, Eosine with 0.365 (section 4.4). The choice brings the
new wording of gate 4 to `docs/visuals.md`, to record in P1.

Those values are for the neutrals of today. The migration replaces them with
the neutrals of Survey, so no file takes `#88888e`. On Survey's light ground
the same rule needs one more value. The line grey of Survey (`#73808f`) is for
control edges, and its distance from the ground is 0.397. The focal of each
listed colourway is nearer there (0.367 to 0.373), so a context mark in the
line grey fails the gate. P1 adds a `context` role for context series, targets
and hollow marks: a grey of 3:1 or more that is nearer to the ground than each
focal. On the light ground that window is from `#7d8997` to `#8792a0`. On the
dark ground the line grey is inside it. The values are `#838f9d` on light, the
middle of the window (3.20:1, distance 0.347, against 0.368 for the nearest
focal), and the line grey `#7f8fa6` on dark. The ladder of the gate is then
`context`, `edge` and `hairline`, on the ground and on the surface.

The other options were to keep contrast as the measure with a context line of
`#909096`, which has a margin of 0.07 over the 3:1 floor, and to keep the
wording with a waiver.

**D5. Which text floor?** Decided on 2026-12-24: **14 px for text and 12 px
for the ticks of a chart.** The guide says 12 px everywhere today, and blog
figures use 11 px (C7). The design file of the site says 12 px in one place
and 14 px in another (C8). The render gate measures the size after scaling
(section 8).

The other options were 12 px everywhere and 14 px everywhere.

**D6. Where does the canonical source live?** Decided on 2026-12-24:
**`projects/shared/design-system/`.** It holds the tokens, the gates, the
pieces, the block contract and the generators, and no framework code. Each
surface loads a generated file from it.

The first proposal was a new `projects/house/`. Joe asked for a name that says
what the folder is, and for a place apart for the libraries that many projects
use: "should we rename it like projects/design-system? or a top level
shared/design-system". The repository has that place. `projects/shared/` holds
the Helm chart library and the shared Go packages, so no build rule and no CI
path rule changes. A top-level `shared/` would move those two libraries too:
55 files name `projects/shared` today, and 17 charts load the Helm library by
a relative path. The files that a page loads keep the name `house-N`, because
published pages pin a version by hash (rule 4 of section 4.3).

The other options were `projects/design-system/`, a top-level `shared/`,
`projects/house/`, the Bosun folder `projects/factory/discord/libs/house/` of
today, and a folder inside `projects/jomcgi-site/`.

**D16. Which motion level is the default?** Decided on 2026-12-23:
**Plotted for a page that shares information, Quiet for a console.** A
report, an explainer, a decision and a story draw their data once. A console,
which a person opens many times a day, only answers a touch.
[Round two](survey-round-2.html) shows the four levels of section 8.1. Joe
named two references before that round. Linear is the model for interactions:
"CRISP is ideal". The Pudding is the model for a page that shares
information. Quiet is the Linear register. Plotted is the first half of the
Pudding register, and the story page of [round three](survey-round-3.html) is
the second half. The choice brings the motion rule of section 8.1 to
`docs/visuals.md`, to record in P1.

The other options were Plotted on every page, Quiet on every page, and
Lively for a page that a person opens once.

**D17. Which ideas of Riso and Plate does Survey take?** Decided on
2026-12-23: **all three**, after [round three](survey-round-3.html) showed
them behind a switch. Joe liked the general look of both directions and found
the execution weak. Joe asked if Survey could and should take some of their
ideas. A map sheet already has each of the three
([before and after](evidence/survey-marks-before-after.webp),
[four colourways](evidence/survey-colourways.webp)). P1 makes them part of
the Survey grammar, without a switch.

The first overprint mixed two tints, and Joe found the result dull: "the dull
red <> blue on charts doesn't really pop". The bars are now at full strength
and the part that they share has a colour of its own
([first try and now](evidence/survey-overprint-before-after.webp)). Joe kept
the new overprint.

| Idea | From | On a map sheet | Cost |
| --- | --- | --- | --- |
| The marker | Riso's highlighter | A walker marks a route. Here the key numbers of the claim have a wash of the focal tint | None. The tint lies under a data value |
| Overprint | Riso's two inks | Layers of colour print over each other. Two series that share a column print at full strength. The part that they share has the overprint colour | One derived role, `overprint`: the hue between the two inks, darker than both. A token rule makes it and gate 12 measures it. It is never the colour of a series |
| A colourway for each project | Plate | Each map series has its own cover colour | None. `docs/visuals.md` already gives each project one listed colourway. The four listed ones keep their hues on Survey's grounds |

Survey leaves out the hard shadows and the stamps of Riso and the colour
planes without borders of Plate. They work against a clean page.

The other options were the marker and the colourways without overprint, and
none of the three.

**D18. Does a work row grow into its own sheet?** Decided on 2026-12-23:
**the sheet**, after [round four](survey-round-4.html) showed it on the
console page beside the fold
([how to judge it](02-aesthetic-directions.md#how-to-judge-round-four)). It
is the move of a photo that grows from its thumbnail on a phone. A row
becomes the sheet of that record, and the sheet goes back to the place of the
row in the list. The fold stays as the form without script, in print and in
an inline host.

The choice brings three things. The motion rule of section 8.1 gets one more
move, Sheet, with a time of its own. A sheet needs an address, so that a link
opens the item and the Back button closes it: the mock has none. In a block
that a host embeds, the sheet is a surface of the host, so the manifest of
section 6.1 needs a field that asks for it.

The other options were the fold alone, and both: a row that opens in place,
with a control in the open row that opens the sheet.

**D19. How dense is a chart?** Decided on 2026-12-23: **roomy for a page that
shares information, dense for a console.** It is the split of D16. The reader
of a report sees a chart once and needs each number. The reader of a console
knows the chart and looks for a change. Joe chose it after
[round five](survey-round-5.html) showed the eight chart forms on a phone at
both densities
([how to judge it](02-aesthetic-directions.md#how-to-judge-round-five)). The
choice brings these rules to `docs/visuals.md`, to record in P1:
- A chart on a phone is 230 px high on a page that shares information, and
  150 px high on a console.
- A roomy line or set of columns prints every value that fits. A dense one
  prints its key values: the first, the last, the highest, the lowest and the
  focal one. A touch gives the others.
- The root attribute `data-density="dense"` selects the dense form.

The other options were roomy on every page and dense on every page.

**D20. Does the story get a compact grid of its issues?** Decided on
2026-12-24: **the grid, with the colours of B, interactive and bounded.** Joe
chose it after [round seven](survey-round-7.html) showed the grid beside the
bars ([how to judge it](02-aesthetic-directions.md#how-to-judge-round-seven)).
Today's story page opens with one square for each of 1,367 issues, and on a
phone the grid is about 1,000 px high. [Round six](survey-round-6.html) gave
the same four counts in 240 px, with one bar and four ranked bars, and it
lost the single issue. The grid keeps both: the four counts as a key, and
the squares in 255 px. It is a ninth chart form for the kit, a unit plot: one
mark for each item. Its four states stay under the cap of three hues
(section 11), because a state is a hue and a form. Shipped work has the
leading colour. The choice brings these rules to `docs/visuals.md`, to record
in P1:
- A unit plot answers a touch with its item, and the answer is in sight.
- A unit plot has a greatest height, and its square has a smallest size. A
  list that does not fit scrolls. The plot does not grow with its list.
- An answer with a link holds on a press, and a second press lets it go. A
  pointer that only moves does not change a held answer.
- For the one item that a reader holds, a chart can draw lines of 1 px in ink
  to its linked items, and fade its other marks.

The first mock did not hold the second rule. It kept its height with smaller
squares, and after about 5,600 items it grew taller. The second pass of round
seven holds the first two rules. The grid is 260 px high at most on a phone, and
130 px in a wide window and in the dense form. A square is 6 px or more. A
list that does not fit scrolls sideways from its newest end, and a row under
the grid moves it and names the first and the last issue in view. After a
touch the page moves until the whole answer shows. State D of the round shows
the form that scrolls with the real list: 881 of the 1,367 issues are in view
in 125 px. On a phone the grid of the story fits 1,850 issues, so it scrolls
in about two weeks at the rate of today.

Joe judged the second pass on the same day: it looks great, and the touch is
slick. With a mouse the answer followed the pointer, so a reader could not
reach its link. Joe asked for a square that a reader selects and deselects,
and for a graph from one task to its related things. The third pass of round
seven builds the third and the fourth rule. A tap or a click holds a square,
and four things let it go: a press on it again, a cross in the answer,
Escape, and a press outside the chart. A held issue shows its thread: a ring
and a line for each linked issue, the other squares at 30%, and a row of
buttons that walks the thread. An issue is linked to each issue whose key
stands in its title or its description. Only the keys leave a description:
Joe agreed to that for the private page of the round. Joe judged the third
pass on 2026-12-24: it holds.

The other options were the grid with the colours of C, where only the open
work has colour, and the bars alone. Before the mock, one more option was the
bars at the top and the full grid of today further down the page.

**D21. How does a page show the states of its data?** Decided on 2026-12-24:
**the rules of section 8.2.** Each part has its own state and keeps its place,
data stays, and one line gives a lost connection. Joe chose them after
[round eight](survey-round-8.html) showed them on a console and two reports
([how to judge it](02-aesthetic-directions.md#how-to-judge-round-eight)).

The other options were the same rules with a chart that closes to its message
when it is empty or failed, and one state for the whole page, as on the live
site of today.

### Before P4

**D7. When is Roam the default?** Decided on 2026-12-25: **now.** Each
signed-in interactive artifact goes to Roam when the bridge works, and the
static copy of each version stays as the fallback (stage R2 of section 7.4).

The recommendation was a pilot with one Discord server, and the default after
four stable weeks. The other option was to wait for a beta.

**D8. How does Bosun publish live artifacts?** Decided on 2026-12-25: **our
bridge plugin behind the current `put` tool.** Bosun changes nothing, and each
version still lands in the bucket.

The other options were to wait for Roam's MCP server, and to move Bosun's
agent into Roam. The pull request for that server (13444) was open on
2026-12-25.

**D9. Who answers a tap on an artifact?** Decided on 2026-12-25: **shared
state first, then Bosun.** From stage R2 a tap changes only the state that
every reader sees. From stage R3 a tap reaches Bosun through the bridge, which
checks it against the manifest first.

The other options were an agent that runs in Roam, which puts a model
credential in the Roam host, and shared state only.

**D10. Can every member of a server change an artifact's state?** Decided on
2026-12-25: **yes.** That is what a widget gives. An artifact that only named
people can change is a reviewed plugin.

The other option was named people only, with a plugin for each such artifact.

**D11. Which factory page stays outside Roam?** Decided on 2026-12-25: **only
the public one.** `jomcgi.dev/factory` is a static page for anyone.
`factory.jomcgi.dev`, the control page behind Authentik, moves into Roam as a
reviewed plugin (stage R4) and then depends on the Roam host.

The recommendation was that both stay outside, because a control page then
depends on an alpha.

**D12. Is Safari 26.2 an acceptable minimum for friends' phones?** Decided on
2026-12-25: **yes.** The edge serves the static copy to an older browser.

The other option was no, and then Roam cannot be the default.

### For the later phases

**D13. What happens to the technical-drawing family?** It has five hand copies:
the landing page, runbooks, the join page and two Grimoire themes. Decided on
2026-12-25: **all five converge.** Each takes Survey in P3, and P5 removes the
copies. Grimoire gets no row in the list of exceptions.

The recommendation was that Grimoire keeps its register and takes the tokens
and the gates. The other option was a second family with its own token file.

**D14. Does review get a visual lens?** Decided on 2026-12-25: **no.** The
gates in section 9 carry the rules. Joe declined a lens on 2026-11-28 and
kept that.

The other option was a short lens in `REVIEW.md` for changes that the gates
cannot measure.

**D15. When does `house-1` go?** Decided on 2026-12-25: **after a rewrite.**
The old pages are rewritten onto `house-3`, then `house-1` is removed. Each
rewritten page is a new version that pins the new file (rule 4 of section
4.3).

The recommendation was to count the live pages that load it and to remove it
at zero.

## 13. Risks and open points

| Point | State |
| --- | --- |
| Roam was one day old at the time of the research | Stage R0 exists to find what breaks. There is no pilot (D7), so stage R2 counts lost state and failed sign-ins. P1 to P3 do not depend on Roam |
| A stricter CSP at the edge wins over Roam's frame policy | Inference. R0 tests it |
| A widget can load the house files from `/_lib/` | Inference. If it fails, the page inlines them inside the 2 MiB limit |
| An Authentik sign-in provider plugin is possible | Inference from the registry's shape. R0 builds it |
| Roam host memory use | No figure found. R0 measures it |
| A widget in a Roam frame reaches the outside by WebRTC (HOME-2626) | Accepted by Joe on 2026-12-25 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2626#comment-38130)). Members are Viewers and make no widgets. The exit check of stage R0 is closed (HOME-2604) |
| Where the render gate's browser runs | Open. It needs a design before P2 |
| Bosun's live visual prompt is outside the repository | Open (audit Q1). P2 needs its location |
| Font payload of Survey | 207 KiB for three families ([02](02-aesthetic-directions.md#what-each-direction-asks-joe-to-change)) |
| Pages behind sign-in were not audited | The landing page, live runbooks, viewers, Grafana and real artifacts |
| The showcase's live host is a simulation | It shows the states. It proves nothing about Roam |
| A sheet has one height | Round six: the sheet of a row with few facts is almost empty on a phone. Open. The sheet needs a height that follows its content, or the list must load the whole record |
| A line has no time scale | Round six: a line puts its rows at equal steps, so a day that the data does not have takes no space. Open. The line form needs a time scale before P2 |
| The grey of a unit plot | Round seven: the context grey of the Survey charts has 2.83:1 on the light ground, too weak for a ring of 1 px. The unit plot uses the line grey, with 4.03:1. That is more than the 3.17:1 of the Eosine pink, and the guide wants the focal data to have the most contrast. P1 adds one grey for context marks, the `context` role (D4). Open: a ring of 1 px in that grey needs a test on the unit plot |
| The list of a unit plot | Round seven: the bound holds for the grid. The page still has one line of HTML for each item, about 300 bytes. With 20,000 items the load has one task of 0.7 to 0.8 s on a CPU four times slower. The same build took 1.9 s with one `:has()` rule that searched the whole page, and 2.9 s with two: rule 10 of section 5.2 comes from that. Open. A page with a long list needs a rule before P2: the newest part in the page, and the rest from a file |
| The links of a unit plot | Round seven: a link is a key that the title or the description of an issue names. Such a link has no kind, and a mention can be wrong. 723 of the 1,367 issues have none. Open. A product page needs the links that the tracker keeps, and a word for the kind of each |
| The frame of a list before its data | Round eight: the frame of a list that waits has the rows of the sample page, and a claim keeps its lines only if the page has them before the data. Open. A host that sends the page before its data must send the number of rows and the lines of each claim. The block contract needs that field before P4 |
| The cause of a failure | Round eight: a failed part gives the words of the host, such as "The server gave an error (502)." They help the person who runs the server more than a reader. Open. The kit needs a short list of causes in the words of a reader before P2 |
| A late list on a phone | Round eight: the age of a late list stands at the list, under the first screen, and the counts on its tabs are as old as its rows. Open. Rule 3 of section 8.2 keeps the mark at the part |
| Tabs without script | The console page of rounds one to five shows only one of its four tabs without script. The author contract now forbids it ([HOOKS.md](showcase-src/HOOKS.md#real-pages)). P2 fixes it in `house-3` |

## 14. What this folder already proves

- **Tokens and gates.** [tools/](tools/README.md) measures and repairs a token
  file. [tokens/](tokens/gate-report.md) holds ten gated directions, and the
  four listed colourways on the grounds of Survey.
- **Adapters.** [tokens/out/](tokens/out/README.md) holds six generated files
  for each direction, in each surface's own names.
- **Pieces and directions.** [showcase.html](showcase.html) renders four
  archetypes under ten directions, in light and dark, at 390 px and at desktop
  width, from one content source.
- **The live block.** The decision and console pages run on the seam of
  section 6.3, with presence, a sync state, an Undo window and the action
  payload.
- **The render gate.** `showcase-src/verify.mjs` runs the checks of section 9
  over every direction, theme and width. The last run passed 178 states with
  0 failures: 160 page states and 18 explorer states.
- **The motion layer.** [survey-round-2.html](survey-round-2.html) runs the
  moves of section 8.1 at four levels, in 47 kB of script and stylesheet. The
  motion checks passed 52 states with 0 failures. Each level ends in the Still
  page to the pixel, and the first phone screen keeps its reading budget.
- **The story piece.** [survey-round-3.html](survey-round-3.html) tells one
  result in nine steps from plain HTML, in 18 kB. The story checks passed 21
  states with 0 failures. A fast scroll gives each mark one move, and the page
  is a plain document in print, in an inline host and without script.
- **The sheet piece.** [survey-round-4.html](survey-round-4.html) opens a
  work row as a sheet of its own from the same row markup, in 17 kB. The sheet
  checks passed 55 states with 0 failures. The first frame of an open is the
  row, and a close ends in the page before, to the pixel. Each of 35 planted
  faults was seen by its check.
- **The chart forms.** [survey-round-5.html](survey-round-5.html) draws eight
  chart forms from plain tables at 390 px, at two densities. The forms added
  15 kB to the pieces, and their touch added 6 kB to the motion layer. The
  chart checks passed 79 states with 0 failures. The length of each mark
  agrees with its number: the lie factor is 0.999 to 1.036. A touch, a key and
  a sort give the numbers of the table. Each of 43 planted faults was seen by
  its check.
- **Real pages.** [survey-round-6.html](survey-round-6.html) builds three
  live pages again from the same pieces and the facts of today: a story, a
  work list with one issue, and a runbook. Real text broke ten things in the
  kit. The fixes and four new parts added 1.8 kB to the pieces. The real
  checks of that round passed 107 states with 0 failures: each number, title
  and sentence agrees with the snapshot of the page of today. Each of its 25
  planted faults was seen by its check. On a phone the story is 4,009 px
  long, and the page of today is 6,114 px.
- **The unit plot.** [survey-round-7.html](survey-round-7.html) draws one
  square for each of 1,367 issues from a plain list, in 255 px on a phone.
  Its dense form is 125 px high and scrolls sideways, with 881 issues in
  view. A press holds a square, and a held issue shows a line to each issue
  that it is linked to. The form added 10.9 kB to the pieces and 3.4 kB to
  the motion layer. With a fourth real page the real checks passed 285 states
  with 0 failures: each square agrees with its item, and a touch, a pull, the
  keys, the two buttons and the key give the facts of the list. The rings,
  the lines and the row of a thread agree with the links of the list. On a
  phone a list of 20,000 items gives the height of a list of 2,000: 258 px,
  and 125 px in the dense form. Each of 107 planted faults was seen by its
  check. On a phone the story is 4,436 px long with the grid, and 3,730 px
  with the dense grid.
- **The data states.** [survey-round-8.html](survey-round-8.html) shows a
  console while its data loads, with no data, with late data, without a
  connection and with two failed parts, and a report with no host that tells
  its age. The states added 8.6 kB to the pieces, 2.1 kB to the motion layer
  and 1.5 kB to the grammar of Survey. The state checks passed 108 states
  with 0 failures, on a clock that the check turns. While a page loads, the
  layout shift of the first screen is 0, and a page that got its data equals
  the fresh page to the pixel. Each of 41 planted faults was seen by its
  check.
- **The choice.** Joe chose Survey from the showcase, on a phone (D1).
