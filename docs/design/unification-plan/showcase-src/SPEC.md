# Showcase spec: ten directions, one set of pieces

Art direction and build contract for `../showcase.html`. The creative lead
owns this file. Builders implement it and report gaps; they do not change it.

## 1. What the showcase proves

1. **Same pieces.** Four content pages are written once, in one HTML
   vocabulary. Ten directions restyle them. No direction may change the HTML.
2. **Apples to apples.** Joe compares the ten directions on the same content,
   in light and dark, at phone (390 px) and desktop (1360 px) width.
3. **UX first.** Every direction passes the UX contract in section 3. A
   direction that needs a waiver of that contract is not a direction.

Layers, in cascade order. Each later layer may use only what the earlier ones
define.

| Layer | File | Holds |
| --- | --- | --- |
| Tokens | `../tokens/tokens.json` (seed: `seed-tokens.json`) | Colour roles for light and dark, per direction. |
| Structure tokens | `directions/<id>.css`, block 1 | Fonts, sizes, radii, border widths, switches. |
| Pieces | `pieces.css`, `pieces.js` | Layout, behaviour and default look of every piece. Reads tokens only. No colour, font or radius literal. |
| Motion | `motion.css`, `motion.js` | How each piece arrives and changes, by level. Part of the pieces layer. Inert without `data-motion` on the root. |
| Story | `story.css`, `story.js` | The story piece: a figure that holds while its steps pass. Part of the pieces layer. The script loads only on a page that holds a story. |
| Grammar | `directions/<id>.css`, block 2 | The direction's look for each piece, scoped to `[data-direction="<id>"]`. Up to 300 lines. |
| Content | `content/<archetype>.html` | The four pages. No `style` attribute, no colour, no direction name. |

A direction builder writes only its own `directions/<id>.css`. A missing hook
is reported, not patched in place. `pieces.css` changes by addition only, so
that a finished direction keeps its look.

## 2. Stages and owners

| Stage | Owner | Output |
| --- | --- | --- |
| 1 | Framework builder | Fonts pipeline, `pieces.css`, `pieces.js`, the four content pages, the explorer shell, `build.mjs`, `verify.mjs`, and directions `ink` and `manual` at full polish. |
| 2 | Four direction builders, two directions each | `unigrid` + `broadsheet`, `ulm` + `plate`, `survey` + `riso`, `flightdeck` + `blotter`. |
| 2 | Explorer builder; framework builder | The phone-first explorer of section 8. Additive fixes to the pieces. |
| Parallel | Token gate builder | `../tokens/tokens.json` with verified values, gate report. |
| 3 | Creative lead | Review of contact sheets, notes, polish round. |
| 4 | Motion builder; creative lead | Round two on the chosen direction: `motion.css`, `motion.js`, the motion checks, and `round2.json` with the shell changes of section 8. |
| 5 | Story builder; creative lead | Round three: `story.css`, `story.js`, `content/story.html`, the story checks, the marks in block 4 of `directions/survey.css`, the listed colourways in the token seed, and `round3.json`. |

## 3. UX contract (every direction, both themes, both widths)

- **Phone first.** The page works at 360 px to 390 px. No horizontal page
  scroll. A wide table or code block scrolls inside its own focusable box.
- **Touch.** Every control a phone reaches is at least 44 × 44 CSS px, with at
  least 8 px between adjacent targets. Inputs and selects use 16 px text.
- **Type floor.** Reading text 16 px or more. Facts beside a row 14 px or
  more. Nothing under 14 px except chart tick labels, which are 12 px or
  more. Chart text is drawn at true pixel size at every width (no
  `viewBox`-scaled text).
- **Contrast.** Text 4.5:1 or more. Secondary text 5:1 or more: it is
  secondary through size and weight, never through washout. Control edges,
  focus rings, data fills 3:1 or more.
- **No dead space.** No blank area taller than a quarter of a phone screen
  (211 px at 844 px). Charts fill their box; a chart's scale follows its data.
- **Skimmer in 60 seconds.** The first phone screen shows the claim (title
  with its numbers) and the lead number or the pick. The depth reader gets
  density below it.
- **One left edge.** Headings, rows, sentences and boxes start on one edge.
- **State language.** A state is a shape plus a word. Colour only reinforces
  good, warning and bad. The same state uses the same shape and word on
  every page of a direction.
- **Data.** Claim title with key numbers. Direct labels, no legend. Bars start
  at zero. Source, metric, units and as-of date once, in the figure's source
  line. Colour is never the only carrier; the claim reads in greyscale.
- **Motion.** The interface is quick and quiet. The data draws. A page moves
  only when its root has `data-motion` (`still`, `quiet`, `plotted` or
  `lively`). Without the attribute the kit is still, as in round one. A
  control answers within 220 ms. A chart draws once, in 700 ms at most. The
  first screen of text is readable within 350 ms and each number is final
  within 1 s. Transform, opacity, clip path and stroke dash offset carry each
  move, and a small mark can also change its colour. The end state of every
  level equals `still`. `prefers-reduced-motion: reduce`
  gets `still`. Motion belongs to the piece: a page author writes none.
  Nothing moves under or over data except the scrub line. Section 8.1 of
  [the plan](../03-unified-architecture-plan.md) holds the full rule.
- **Parity.** Light and dark are both first-class. One entity keeps one role
  and one hue family in both.
- **Focus.** Visible 2 px focus ring on every control, in `--focus`.
- **Never.** Gradient fills, blur, glow, soft drop shadows, pill-shaped chip
  rows, decorative icons, emoji as icons, stock-illustration filler, a
  second accent that means nothing.

## 4. Tokens

Colour roles are in `seed-tokens.json` (`roles` explains each). Emit them as
`--ground`, `--surface`, `--band`, `--ink`, `--ink2`, `--line`, `--edge`,
`--hairline`, `--good`, `--bad`, `--warn`, `--focal`, `--comparison`,
`--third`, `--on-focal`, `--on-comparison`, `--on-third`, `--action`,
`--on-action`, `--select`, `--focus`, `--inverse`, `--on-inverse`,
`--on-inverse2`, `--highlight`, `--on-highlight`. Theme switch:
`:root[data-theme="light"|"dark"]`, default from `prefers-color-scheme`.
The pipeline adds derived roles: the three tints (`--tint-focal`,
`--tint-comparison`, `--tint-third`), and `--overprint` in a direction that
sets `overprint` in the seed (`tools/README.md` "Overprint").

Structure tokens, set per direction in block 1 of its CSS file:

| Token | Meaning |
| --- | --- |
| `--font-display`, `--font-text`, `--font-mono`, `--font-label`, `--font-num` | Families for titles, reading text, code, small labels, large numerals. |
| `--title-size`, `--title-weight`, `--title-track`, `--title-leading`, `--title-stretch` | Hero title. Size is a `clamp()` from phone to desktop. |
| `--h2-size`, `--h2-weight`, `--read-size`, `--read-leading`, `--fact-size` | Section heading, reading text, facts. |
| `--label-case`, `--label-track` | `none`, `uppercase` or `lowercase` for labels. Uppercase needs a stated reason in section 9. |
| `--r-control`, `--r-box` | Corner radius of controls and boxes. |
| `--bw`, `--rule`, `--rule-strong` | Box border width, hairline width, strong rule width. |
| `--shadow` | `none`, or one hard offset such as `4px 4px 0 var(--ink)`. Never blurred. |
| `--u` | Spacing unit (4 px grid). Density differs by direction. |
| `--measure` | Reading measure, about 68ch. |
| `--chart-bar-radius`, `--chart-line-width`, `--chart-point` (`circle`, `square`, `none`), `--chart-grid` (`lines`, `ticks`, `dots`, `none`), `--chart-endpoint` (`plain`, `boxed`, `disc`), `--chart-blend` (`normal`, `multiply`, `screen`), `--chart-ground` (`none`, `grid`) | Read by `pieces.js` when it draws a chart. |

## 5. Pieces (the HTML vocabulary)

Names continue `projects/factory/discord/artifacts/brief.md` so agents keep
what they know. Each piece has one job.

**Page and layout**

| Piece | Markup | Contract |
| --- | --- | --- |
| Page | `main.page` | One column, max 1120 px; reading blocks keep `--measure`. Gutter 16 px on a phone, 24 px above 640 px. |
| Hero | `header.hero` > `p.kicker` (optional), `h1`, `p.lede`, `dl.meta` | `h1` states the claim with its numbers. `dl.meta` holds 2 to 4 facts as `dt`/`dd` (period, state, owner, as-of). A direction may hide `dt` or `p.kicker`. |
| Section | `section.section` > `div.section-head` (`h2`, optional `p`) | One idea per section. |
| Grid | `div.grid`, `div.grid.two`, `div.split` | `split` is two thirds beside one third on desktop and stacks on a phone. |

**Content**

| Piece | Markup | Contract |
| --- | --- | --- |
| Stats | `dl.stats` > `div.stat[.lead]` > `dt`, `dd.value`, `dd.delta[data-dir="up|down"][data-tone="good|bad|flat"]`, optional `dd.gauge[data-value][data-target][data-max]`, optional `dd.spark[data-points]` | 2 to 4 numbers. `.lead` marks the headline number. `gauge` and `spark` are hidden unless a direction shows them. The delta is a sign, a number and a word, never colour alone. |
| Statement | `p.statement` with `em` | The one bold line. At most one per page. |
| Spec rows | `dl.spec` > `div` > `dt`, `dd` | Label and value rows. Replaces chip rows. |
| Callout | `aside.callout[data-tone="note|good|warn|bad"]` > `strong.callout-title`, `p` | The title is the word (Note, Warning). One or two sentences. |
| Steps | `ol.steps` > `li[data-state="done|now|next"]` > `h3`, `p` | 3 to 6 steps. The state is also said in visually hidden text. |
| Timeline | `ol.timeline` > `li` > `time`, `h3`, `p` | Dated events. |
| Compare | `div.compare` > `article.option[.pick]` > `h3`, `p.option-sub`, `ul.pros` / `ul.cons` > `li` | 2 to 4 options, the pick first. The pick carries the visible word "Recommended". Pros and cons carry a + or − mark as text. |
| Table | `div.table-wrap[tabindex=0]` > `table.table` | `thead` with `th scope=col`; `td.num` for numbers (tabular, right-aligned). At 390 px a table of more than 3 columns either scrolls in its box or, with `table.table.stack`, turns each row into a labelled record. |
| Table with bars | `table.table[data-bars][data-sort]` > `th[data-bar]`, `tr[data-focal]` | A visible table. A `data-bar` column shows each number with a bar from zero, in proportion to the largest number of the column. `data-sort` makes each head a button that sorts. Without script it is a plain table. |
| Figure | `figure.figure` > `figcaption.claim`, the chart or flow, `p.source` | `claim` is the finding with numbers. `source` holds source, metric, units, as-of. |
| Chart | `table.table[data-chart="line|bars|hbars|paired|multiples"][data-focal][data-focal-at][data-range][data-unit][data-target][data-target-label][data-note-at][data-note]` | **A chart is a table.** `pieces.js` reads the table, draws an SVG at true pixel size beside it and keeps the table for assistive technology. Without script the reader gets the table. Roles: `data-focal` names the focal row or series; a second series is Comparison; everything else is ink. |
| Flow | `ol.flow[data-dir="auto"]` > `li.node[data-role="focal|plain|future"]` (`span.node-name`, optional `span.node-note`), and `li.edge` (`span` verb) between nodes; a boundary is `li.group[aria-label]` > `ol` | CSS only. Top to bottom on a phone, left to right with wrap on desktop. Every edge has a verb. At most 12 nodes. |
| Key | `table.key` | `Key | Part` rows for numbered callouts in a flow or chart. |
| Code | `pre.code[tabindex=0]` > `code`, optional `data-title` | Scrolls inside its box. 14 px. |
| State | `span.state[data-state="queued|running|review|blocked|failed|merged|shipped"]` + the word | The mark is drawn by CSS from `data-state`. The word is always there. |
| Meter | `div.meter[data-value][data-max][data-unit]` + a text label | Discrete when `data-max` is 40 or less (one cell per unit), else a bar. |
| Foot | `footer.foot` > `dl.prov` (`Source`, `Metric`, `As of`, `Made by`) | Provenance, once. |

**Interactive**

| Piece | Markup | Contract |
| --- | --- | --- |
| Button | `button.btn[.primary]` | 44 px tall or more. One primary per view. |
| Segmented | `div.seg[role=group]` > `button[aria-pressed]` | 2 to 4 choices. |
| Tabs | `div.tabs[role=tablist]` > `button[role=tab][aria-selected]` with optional `span.count`; panels `div[role=tabpanel]` | Arrow keys move between tabs. Scrolls sideways in its own row on a phone, never wraps to three rows. |
| Toggle | `label.toggle` > `input[type=checkbox]` + text | The hit area is the whole label, 44 px. |
| Field | `label.field` > `span`, `input` or `select` | 16 px text, 44 px tall. |
| Filter bar | `div.filterbar` | Holds seg, field, toggle. Wraps to full-width rows on a phone. |
| Rows | `ul.rows` > `li.row` > `details` > `summary` (state, id, title, facts, chevron) + body (`dl.spec`, actions) | The summary is 44 px or more. One row open at a time is not required. |
| Readout | `p.readout[aria-live=polite]` | The result of the last interaction, in a sentence. |
| Action bar | `div.actionbar` | The decision buttons. Sticks to the bottom of the viewport on a phone with safe-area padding; sits inline on desktop. Recommended choice first. |
| Empty | `p.empty` | Says that the filter found nothing, with the button "Clear filter". |
| Part | `[data-part][data-fresh]`, with `p.why` for no data | One set of data that comes and ages together. It loads, is empty, late or failed. HOOKS.md "Data states". |

**Live (Roam-style) block.** Joe's decision of 2026-12-22: behind auth,
interactive content and artifacts run in a live shared host by default. The
showcase simulates that host so each direction shows the live states.

| Piece | Markup | Contract |
| --- | --- | --- |
| Live frame | `section.live[data-sync="live|syncing|offline"]` > `header.live-head` (`h2`, presence, sync) + content | Marks a region whose state is shared. |
| Presence | `ul.presence` > `li.who[data-kind="person|agent"][data-role="owner|friend|agent"][data-activity]` > `span.who-mark` (initial), `span.who-name`, `span.who-note` | People and agents differ by **shape**, not colour (person: round mark; agent: square mark). On a phone the list folds to marks plus a count; a tap opens names. |
| Sync | `p.sync` > state mark + words ("Live · rev 128", "Sending 1 change", "Offline · 2 changes wait") | Always a word. Never a lone dot. |
| Ballot | on `article.option`: `ul.votes` > `li.who` | Who chose what, by mark and name. |
| Dispatch | `div.dispatch[role=status]` > `p.dispatch-what`, `button.btn` Undo, progress | After a press, the action waits 4 s with Undo, then is sent. Says exactly what will be sent to whom. |
| Action log | `ol.actlog` > `li[data-status="pending|sent|acked|failed"]` > who mark, `code.act-type`, words, `time` | The last 3 to 5 actions with their state. |
| Payload | `details.payload` > `summary`, `pre.code` | The JSON action, for the depth reader. Closed by default. |

`pieces.js` holds one small host interface and two implementations, the seam
the architecture plan describes:

```js
// host.identity -> { id, name, kind: "person"|"agent", role }
// host.presence.subscribe(fn)            list of participants and activity
// host.state.get(path) / set(path, v) / subscribe(path, fn)   shared state
// host.dispatch({ type, payload })       -> { id, status } ; status events
// host.parts.get(name) / subscribe(fn) / reload(name)       the data of each part
// LocalHost: state in memory, no peers, dispatch resolves locally (static tier)
// SimLiveHost: scripted peers ("Friend", "Bosun"), acks after ~900 ms, offline queue
```

The explorer has a Connection control (Live / Offline) that the live blocks
follow, so Joe can see the offline and queued states in every direction.

## 6. Content suite

Realistic factory content, invented but plausible. Never write internal
markers: no cluster node hostnames, private IP addresses, cluster service
names, secret-store references, bucket addresses, internal hosts, secrets,
e-mail addresses or real friends' names. People are "You", "Friend"; the agent is "Bosun". Follow
`docs/writing.md`: short plain sentences, no filler, no label that repeats
its neighbour.

### 6.1 Report: "Factory weekly"

- Kicker "Weekly report". Title: **148 PRs merged; review rounds fell to 1.4
  per PR**. Lede: "Review rounds fell from 2.6 to 1.4 in five weeks. Conflicts
  on one shared lock file cost the most queue time." Meta: Period 15–21 Dec
  2026; State Healthy (`shipped` mark); As of 22 Dec, 08:00 UTC.
- Stats: PRs merged **148**, +23 on last week (lead; gauge value 148, target
  130, max 160; spark 96, 104, 117, 125, 148). Median review rounds **1.4**,
  −0.3, good (gauge 1.4, target 1.5, max 3; spark 2.6, 2.1, 1.9, 1.7, 1.4).
  Queue ejections **19**, +7, bad (spark 9, 11, 10, 12, 19). Build cache hit
  rate **92%**, was 46%, good (gauge 92, target 85, max 100).
- Figure A (line): claim "Review rounds per PR fell under the 1.5 target in
  week 51". Rows W47 2.6, W48 2.1, W49 1.9, W50 1.7, W51 1.4. Target 1.5,
  label "target 1.5". Note at W49: "severity rule narrowed". Source:
  "Source: factory delivery database · Median review rounds per merged PR ·
  Weeks 47–51, 2026".
- Figure B (paired bars): claim "Midweek carried the gain: 31 merged on
  Wednesday against 20 a week before". This week (focal) Mon 24, Tue 27,
  Wed 31, Thu 27, Fri 18, Sat 12, Sun 9. Last week (comparison) 19, 22, 20,
  21, 20, 13, 10. Direct labels "this week 148" and "last week 125".
- Figure C (horizontal bars): claim "Lock-file conflicts cost 6.2 of 11.4
  queue hours lost". Lock-file conflicts 6.2 (focal), Flaky test retries 2.1,
  Reviewer rate limit 1.7, Base drift rebases 0.9, Other 0.5. Unit: hours.
- Timeline "What moved the numbers": Mon 15 Dec, "Review blocks only on
  harm": the severity rule now blocks a PR only if someone would be harmed.
  Wed 17 Dec, "Lock file renders in the queue": conflicts stop at the source.
  Fri 19 Dec, "Cache key fixed": hit rate 46% to 92%.
- Callout (warn): "Queue ejections rose to 19. Twelve trace to one lock file.
  The fix merged on Wednesday; watch next week's count."
- Statement: "Fewer review rounds, **zero rollbacks**."
- Section "Next": three spec rows (Owner, Action, Due).
- Foot: Source "Factory delivery database"; Metric "Merged PRs, review rounds
  per PR, queue hours lost"; As of "22 Dec 2026, 08:00 UTC"; Made by "Bosun".

### 6.2 Explainer: "How a ticket becomes a deployed change"

- Title: **A ticket reaches the cluster in six handoffs, each with one
  gate**. Lede: "No step trusts the one before it. Each handoff checks one
  thing and records the proof."
- Flow (10 nodes, a verb on every edge). Tracker "dispatches" Connector.
  Connector "starts" Coder. Coder "pushes through" **Push guard** (focal,
  note "new: scans the diff"). Coder and Push guard sit inside the boundary
  "Sandbox". Push guard "opens" Pull request. Pull request "triggers" CI
  checks. CI checks "requests" Reviewer. Reviewer "enqueues" Merge queue.
  Merge queue "syncs" GitOps controller. GitOps controller "rolls out"
  Cluster. Numbered callouts 1 to 4 on Connector, Push guard,
  Reviewer, Merge queue, with a Key table.
- Steps: Claim (done), Build (done), Check (done), Review (now), Land (next),
  each with one sentence.
- Spec "Limits": Concurrent work slots 30; Review rounds before a human
  looks 6; Queue batch size 5; Sandbox start about 25 ms; Check time, median
  7 min.
- Code, titled "Commit message": a conventional commit with `Refs HOME-1516`
  and an `Activation: none` trailer, plus one long line that must scroll.
- Second code block, titled "Gate rule (YAML)", 8 to 10 lines.
- Callout (note): the gate idea in one sentence. Callout (bad, title
  "Warning"): "A push that skips the guard is rejected at the remote."
- Figure (hbars): claim "Review is the longest handoff: 14 of 31 median
  minutes". Claim 1, Build 8, Check 7, Review 14 (focal), Land 1.
- Foot.

### 6.3 Decision: "Pick the snapshot store"

- Kicker "Decision needed". Title: **Pick the snapshot store: Garage writes
  7× faster and costs 3× the disk**. Lede: "Sandbox snapshots fill disks
  fast. This choice sets write speed, disk use and recovery." Meta: Decide by
  Fri 26 Dec; Owner You; State Blocked on you (`blocked` mark).
- Live frame "Decision" with presence (You, owner; Friend, friend, "viewing";
  Bosun, agent, "recommends A") and sync.
- Compare, pick first: A "Garage, three copies" (Recommended): + 70 MB/s
  writes, + survives the loss of one machine, + no egress cost; − 3× disk,
  − needs a 1-hour expiry rule. B "One-machine object store": + 1× disk,
  + simplest to run; − 9 MB/s writes, − a machine loss loses the snapshots.
  C "Off-site bucket": + no local disk, + survives a site loss; − 12 MB/s on
  the uplink, − restore waits on the network. Ballot marks: Bosun on A,
  Friend on B.
- Figure (hbars): claim "Garage writes a 10 GiB snapshot in 2.4 minutes; the
  others take 14 to 18". A 2.4 (focal), C 14.2, B 18.5. Unit: minutes.
- Table (stack on phone): Write speed MB/s 70 / 9 / 12; Disk per GiB stored
  3.0 / 1.0 / 0; Survives one machine loss yes / no / yes; Restore 10 GiB
  2.4 min / 18.5 min / 14.2 min; Monthly cost £0 / £0 / £4.
- Callout (warn, "Risk"): "Three copies fill a 256 GB disk in 9 days without
  the expiry rule."
- Steps "After you choose": Bosun opens the change (next), checks run
  (next), the store goes live (next).
- Action bar: "Approve A" (primary), "Choose B", "Choose C", "Ask Bosun".
  A press shows Dispatch ("Send to Bosun: choose A, Garage three copies",
  Undo, 4 s), then the action log row goes from pending to sent to acknowledged,
  Bosun's reply line appears ("Opening the change now."), the first step
  turns `now`, the hero state turns "Decided: A". Offline: the action waits
  in the log as "waits for connection".
- Payload: `{"type":"decision.choose","payload":{"decision":"snapshot-store","option":"A"},"actor":"you"}`.
- Foot: "Measured 17 Dec 2026 on the build host, 10 GiB snapshot, three runs
  each."

### 6.4 Console: "Factory floor"

- Title: **Factory floor**. Readout sentence: "22 of 30 slots in use. 3 items
  wait for you. Median wait 4 min."
- Live frame with presence (You; Bosun, agent, "dispatching"; Friend,
  "viewing Review") and sync.
- Meter: 22 of 30 slots (discrete).
- Stats strip: Merged today 31; Median wait 4 min; Review rounds 1.4.
- Tabs with counts: Queue 14, Running 22, Review 9, Merged today 31.
- Filter bar: project seg All / HOME / INTSEC / GRIM; field "Filter by title
  or id"; toggle "Needs you only". Filters are view state (yours alone);
  say so once in the live head ("Filters are yours. Actions are shared.").
- Rows, 5 to 7 per tab, for example: HOME-1893 "Healer: retry a dead session
  once", running, coder, 12 min, rounds 0; HOME-1902 "Queue: render the lock
  file at merge", review, round 2 of 6, 41 min; INTSEC-481 "Scan: block
  secrets in a push", blocked "needs you", 3 h; GRIM-212 "Reader: keep
  scroll place on back", queued, 6 min; HOME-1877 "Cache: key by session",
  merged, 09:14; HOME-1911 "Storyboard: publish issue index", failed "checks
  red", 27 min. Open row: spec (PR, Checks, Last event, Model tier) and
  actions "Approve", "Hold", "Open PR". Approve and Hold go through
  Dispatch and the action log like the decision page.
- Empty state when a filter matches nothing.
- Foot.

### 6.5 Story: "Why review got faster"

Round three only. Title: **Review got faster: 2.6 rounds fell to 1.4 in five
weeks**. One section holds the story piece, with three scenes and nine steps.
A callout and the foot close the page.

| Scene | Chart | Steps |
| --- | --- | --- |
| 1 | Line: review rounds per merged PR, weeks 47 to 51, with the 1.5 target and one note | Four: the line draws to week 47, to week 48, to week 49, then the whole figure |
| 2 | Paired bars: merged PRs per day, this week and last week | Three: last week alone, both weeks, Wednesday in focus |
| 3 | Horizontal bars: median minutes per stage | Two: Review in focus, then the whole figure |

HOOKS.md "Story" has the author contract.

### 6.6 Charts: "Chart sheet"

Round five only. Title: **Review rounds fell to 1.4. Eight charts show the
week.** Lede: "Each chart answers one question. Touch a chart to read its
values." The numbers agree with the report and the story. Each figure has a
claim of 8 to 14 words, one chart and one source line.

| Section | Figure | Data |
| --- | --- | --- |
| Against time | Line with a target and one note | Review rounds per merged PR, weeks 47 to 51 |
| | Columns, one focal | Merged PRs per day, 15 to 21 Dec |
| | Line with a range and one gap | Median, low and high wait in minutes, 12 to 21 Dec. 16 Dec has no data |
| Against a peer | Pairs | Merged PRs per day, this week and last week |
| | Ranked bars | Queue hours lost, by cause |
| | Small multiples | Median minutes per stage, weeks 47 to 51. The last week adds up to 31, as in the explainer |
| Against a whole | Meter | 22 of 30 slots |
| Exact numbers | Table with bars | Six work types: merged PRs (148 in all), review rounds, median wait |

HOOKS.md "Charts on a phone" has the author contract.

### 6.7 Real pages: "Runbook", "Story", "Work"

Rounds six and seven only. These pages are not invented. Each number, title and
sentence is on a page of today, and `content/real-snapshot.json` and
`content/real-units.json` have them all with the address and the time of the capture. The runbook has its real steps
and limit, with test values.

| Page | Today | Register | It starts with |
| --- | --- | --- | --- |
| `real-runbook` | The runbook `FactoryCodexQuotaLow` | `quiet`, dense | The failed check and the value beside its limit, then the operator steps as a route, then the past hour and the grant windows |
| `real-story` | `https://jomcgi.dev/factory` | `plotted`, roomy | "993 of 1367 issues shipped." and the four states of all issues, then the five charts and the two lists |
| `real-grid` | The same, in round seven | `plotted`, roomy | The same title, then the four counts and one square for each of the 1,367 issues, with the list of the issues in a fold. The rest is `real-story` |
| `real-work` | The two lists of `/factory`, and the page of HOME-1244 | `quiet`, dense, `data-rows="sheet"` | Four tabs with their counts, a search and 33 rows. The sheet of HOME-1244 has its brief, its pull request and its review rounds |

HOOKS.md "Real pages" has the author contract.

## 7. The ten directions

Each direction: thesis, lineage, type, ground and ink, structure, colour
stance, the pieces that carry its character, signature moves, dark
translation, motion, and what it must never do. Seed colours are in
`seed-tokens.json`.

These ten briefs are what each builder received. A builder could depart from
a brief where the page read better, and reported each change. The record of
what was built is [02-aesthetic-directions.md](../02-aesthetic-directions.md)
and the stylesheet in `directions/`. The main changes:

| Direction | Brief | Built |
| --- | --- | --- |
| Unigrid | A lettered disc for every state | Blocked and failed use a lettered diamond, so the shape changes too. A disc moves; a diamond is stopped |
| Ulm | Each section is a panel. Display numerals 44 to 64 px | A panel only for the parts that measure or move. Display numerals 80 px over a scale with a needle and a target pointer |
| Survey | No meter form | The meter is a map grid: one square per slot |
| Flight Deck | B612 Mono for readouts | B612 for numbers. B612 Mono for labels, keys, states and code |
| Blotter | Iosevka | Iosevka Charon Mono and Iosevka Charon: the same design at 14 KiB a file, where the Iosevka files are about 1 MB each ([FONTS.md](FONTS.md)) |
| Riso | No fill named for the primary button | The primary button is pink, so that its black shadow shows |
| Plate | Thesis: "the pick on the cool plane" | The lead number is on the cool plane. The pick is on the hot plane, as the piece list said |

Ink, Manual and Broadsheet follow their briefs.

### 01 `ink`: Ink (the house, finished)

- **Thesis.** The current house language with the drift removed: ink
  interface, hairlines, one hot data hue. Quiet by default, one loud moment.
- **Lineage.** `docs/visuals.md` house layer; jomcgi.dev inner pages; Rams;
  Tufte; Stripe document pages.
- **Type.** Inter for everything; JetBrains Mono for code and tabular facts.
  Title 30 to 48 px, 650, −0.022em. h2 20 px 600. Read 16/1.6. Fact 14.
  Sentence case.
- **Ground and ink.** House neutrals exactly. Colourway Jasper.
- **Structure.** Hairlines between things, nothing boxed. Radius 6 on
  controls, 10 on boxes. No shadow.
- **Colour stance.** Interface is ink. Hue only in data. States use ink
  shapes; green, amber and red only on the state mark.
- **Pieces.** Hero: title, lede, meta as one ink sentence (no chips, kicker
  hidden). Stats: value above label, hairline dividers, no tiles; the lead
  stat is the dark readout glass (`--inverse`), mono digits: the one bold
  moment. Steps: `01 02 03` mono numerals in a left column, hairline rows;
  `now` is bold with a 2 px ink bar. Compare: columns split by hairlines; the
  pick has a 2 px ink top bar and the word. Callout: 2 px left bar in the
  tone, title word in ink. Tabs: text, 2 px ink underline on the current.
  Buttons: primary ink fill; secondary 1 px `--line` edge. State marks:
  10 px squares (queued outline, running half, review solid with notch
  corner, merged solid, shipped solid with tick, blocked triangle in warn,
  failed cross in bad). Chart: 2 px focal line, round points, hairline
  horizontal grid, 2 px bar radius at the value end. Flow: 1 px `--line`
  boxes radius 6; focal node 2 px focal border and `--highlight` ground.
  Presence: ink marks, round for people, square for agents. Foot: one line.
- **Signature.** Restraint; the readout glass; parts-list numerals.
- **Dark.** House dark values. The glass keeps an edge.
- **Never.** A blue accent; chips; a second loud moment.

### 02 `unigrid`: Unigrid (Swiss signage)

- **Thesis.** The band is the brand. A black band carries the title on every
  page; under it a strict grid, bold grotesk, thick rules. Read at a glance,
  like a sign.
- **Lineage.** Massimo Vignelli's Unigrid for the US National Park Service
  (1977) and his New York subway signage; Josef Müller-Brockmann's grid.
- **Type.** Archivo (variable width and weight). Title 34 to 68 px, 800, width
  about 92%, leading 1.0, −0.02em. h2 22 px 800. Read 16/1.5. Facts 14 px
  600. JetBrains Mono for code. Sentence case; weight does the work.
- **Ground and ink.** Pure white, near-black. Dark inverts exactly.
- **Structure.** Radius 0. No shadow. Rule hierarchy 4 px / 2 px / 1 px ink.
  Each section opens with a 4 px ink bar. Desktop: a two-column left rail
  holds the hanging section heads; content takes the other ten. Phone: heads
  sit above their section under the bar.
- **Colour stance.** Ink plus Swiss red as focal. Blue and green only as
  named series or route discs.
- **Pieces.** Hero: full-bleed `--inverse` band; a top row with kicker left
  and period right at 14 px 600, then the title, flush left. Lede sits under
  the band on the ground at 19 px. Meta as a ruled row under the band. Stats:
  giant numerals (40 px phone, 64 px desktop, 800), label under, 1 px column
  rules; the lead numeral in focal red. Steps and timeline are a **strip
  map**: one 4 px ink line with station dots (white fill, 3 px ink ring);
  `done` stations solid ink, `now` a larger focal disc, `next` open. Vertical
  on a phone, horizontal on desktop. State marks and presence marks are
  **route discs**: 24 px discs with a 13 px bold letter (Q, R, V, B, F, M,
  S) so the letter carries the state; agents get a square "disc". Compare:
  heavy top rules; the pick's header is an inverse block with "Recommended".
  Table: 2 px rule under the head. Tabs: the current tab is an inverse
  block. Buttons: square; primary inverse; secondary 2 px ink outline.
  Chart: ink bars with the focal bar red, 3 px lines, 2 px ink baseline, no
  grid, bold 14 px labels, disc endpoints. Flow: transit style, nodes are
  stations on a 4 px line, the focal leg is red. Code: inverse block. Foot:
  an inverse band that mirrors the hero.
- **Signature.** Bands top and bottom; strip-map steps; lettered route
  discs; hanging heads.
- **Dark.** Ground near-black; bands turn paper white with black type.
- **Never.** A grey band, a centred title, a rounded corner.

### 03 `ulm`: Ulm (the instrument)

- **Thesis.** A page is a product: a housing, a display window, printed
  legends and keys. It extends the home-page hardware unit into a system.
- **Lineage.** Dieter Rams and the Braun design department (ET 66, T 3,
  T 1000); the Ulm School; Teenage Engineering as the playful heir.
- **Type.** Hanken Grotesk for text and titles (title 28 to 44 px, 600,
  −0.015em). DM Mono for legends, lowercase, 14 px. Doto (dot-matrix) only
  for numerals in the display window, 44 to 64 px, 700 or heavier.
- **Ground and ink.** Warm light-grey housing; lighter panels; black text.
  Dark is the black-housing model. The display glass is dark in both.
- **Structure.** Each section is a moulded **panel**: `--surface`, radius 8,
  1 px `--edge`, plus a 2 px solid bottom edge in `--line` (hard, no blur).
  8 px housing gaps between panels. On a phone panels run full width.
- **Colour stance.** One orange. It is the focal data hue and the one key
  that matters. Everything else is black, white and grey. Green means on.
- **Pieces.** Hero: a nameplate row (kicker as a lowercase mono legend left;
  the state as an indicator light with its word right), then title and lede.
  Lead stat: the **display window**, dark glass with Doto numerals in
  `--on-inverse`, legend in `--on-inverse2`, its gauge shown as a thin scale
  with a target tick. Other stats: value 30 px 600 over a lowercase legend.
  Controls are **keys**: 44 px, radius 8, 1 px edge and 2 px bottom edge;
  pressed moves down 1 px and loses 1 px of bottom edge. The primary key is
  black; the single most important key on a page (Approve A) is orange with
  `--on-focal` text. Tabs: a key row; the current key is latched (pressed
  in, `--band` fill, a small filled light above its label). Seg and toggle:
  slide switches. State marks and presence: indicator lights (8 px circle,
  filled or hollow) with the word; agents get a square light. Meter: a row
  of 30 dots, lit and unlit: the grille as data. Chart: thin axis, solid
  bars radius 2, lowercase mono tick legends. Flow: panels joined by 1.5 px
  lines; the focal panel has an orange 2 px edge. Code: on the dark glass.
  Foot: lowercase mono legends in a row.
- **Signature.** Display window with dot-matrix digits; keys; the slot
  meter; lowercase legends.
- **Motion.** The key press (1 px, 80 ms).
- **Never.** A blurred shadow, a gradient "gloss", a skeuomorphic screw, a
  decorative grille.

### 04 `manual`: Manual (the workshop sheet)

- **Thesis.** Every artifact is a sheet from a workshop manual: numbered
  paragraphs, bands not boxes, spec rows, keyed figures, a title block. The
  blog's Haynes register stops being an exception and becomes the rule.
- **Lineage.** Haynes workshop manuals; engineering drawing title blocks;
  the retired hub "sheet" language (`.impeccable.md`, technical drawing).
- **Type.** Schibsted Grotesk for titles (26 to 34 px, 700, −0.02em: document
  scale, never display scale) and text (16/1.6). JetBrains Mono for all
  chrome: band labels, spec labels, captions, sentence case, 14 px.
- **Ground and ink.** True white sheet; neutral dark sheet at night.
- **Structure.** Radius 0. No shadow. **Strokes run between things, never
  around them**: no vertical edges, no box outline. Each section opens with
  a **band**: a `--band` tinted strip, mono, with the section number left
  ("2") and a fact right. 1 px `--edge` partitions inside a section; 1 px
  `--hairline` between rows. Rules end where the text ends.
- **Colour stance.** Black, white and one spot colour (focal) used very
  sparingly: the changed part, the callout numbers, the focal series.
- **Pieces.** Hero: the first band reads "Sheet 1 · Weekly report · rev 22
  Dec"; then title and lede; meta as spec rows. Stats: spec rows (mono label
  column 14ch, value flowing left, one hairline per row); the lead value is
  28 px 700. Sections and steps are **numbered paragraphs**: the number
  hangs in the left margin ("3.1"), the lead-in is bold; no circles.
  Callouts follow manual convention: "Warning:", "Caution:", "Note:" as a
  bold lead word between a top and a bottom stroke. Figures are captioned
  "Fig. 2" in mono, then the claim; numbered callouts in the flow match the Key table
  docked under it. Compare: one band per option ("Option A"); the pick's
  band is inverse with "Recommended". Tabs: a divided strip inside a band;
  current has a 2 px ink underline. Selection in a vertical list is a 2 px
  left bar. Buttons: square, 1 px ink outline, mono lowercase label; primary
  inverse. State marks: squares (outline, half, solid) plus mono word.
  Chart: ink lines and bars with the spot colour on the focal; mono 12 px
  ticks; square points; hairline grid. Flow: outline boxes with a title
  strip, 1 px ink strokes, solid arrows, dashed for `future`. Code: a band
  with the title, then a ruled listing with line numbers. Presence: a
  sign-off row ("Drawn", "Checked", "Viewing") with initials in ruled
  cells. Foot: a **title block**, a ruled grid of the provenance fields; two
  columns on a phone.
- **Signature.** Bands not boxes; spec rows; hanging numbers; keyed
  figures; the title block.
- **Dark.** The night sheet. Strokes stay visible (`--edge` at 3:1 is not
  required for partitions, but row text never drops below contrast).
- **Never.** A box outline, a chip row, a registration cross, a display
  size headline.

### 05 `survey`: Survey (the map sheet)

- **Thesis.** A page is a map sheet: a neat frame, layered tints, a route
  drawn in red, a legend. Type changes voice by meaning:
  upright sans for facts, italic serif for commentary.
- **Lineage.** Ordnance Survey Landranger and Explorer sheets; Swiss
  national maps; hill-walking route cards.
- **Type.** Source Sans 3 for text and labels (16.5/1.55; facts 14 px 600).
  Source Serif 4 for the title (30 to 50 px, 600) and, in italic, for ledes,
  chart annotations and notes. JetBrains Mono for grid references and code.
  Section kickers may be small spaced capitals (14 px, 0.08em), a map
  convention.
- **Ground and ink.** Map-paper white, blue-black ink, blue-grey rules.
  Dark is a night map on deep blue.
- **Structure.** Radius 2. No shadow. The hero and each figure sit inside a
  **neatline** (1 px line, 3 px gap, 2 px line on the outer edge). A figure
  has no ground pattern. The value lines of a chart are its only grid, and
  nothing else lies under data. Round one drew a 24 px grid ground there;
  Joe found that it made a chart harder to read (2026-12-23).
  Sections carry a grid reference in mono at the right of the head ("B2")
  that the Key and callouts can cite.
- **Colour stance.** Layered tints with fixed meanings: water tint
  (`--band`) for notes and information, a green wash for good, the route red
  for the focal path. Map blue and woodland green as named series.
- **Pieces.** Hero: neatline frame, serif title, italic lede, meta as a small
  legend box. Stats: "spot heights": a small triangle or dot mark, the value
  in tabular 600, the label beside it; the lead one larger. Steps and
  timeline are a **route**: a dashed red line joins numbered waypoints;
  `done` waypoints are solid, `now` has a red ring, `next` is open; leg notes
  in italic. State marks are map symbols: open circle queued, half circle
  running, diamond review, solid circle merged, flag shipped, triangle
  blocked, cross failed. Callouts are tinted panels by tone with an italic
  body. Compare: legend-box columns; the pick has the red route rule on top.
  Chart: value lines only, 2.5 px red focal line, blue comparison, italic serif
  annotations with a leader line. Flow: places joined by route lines (solid
  for a call, dashed for async); a boundary is a tinted area with a dashed
  green edge and a spaced-capitals label. Buttons: 1 px ink outline, radius
  2; primary ink. Tabs: sheet tabs with a 2 px ink top rule on the current.
  Presence: map pins (round head for people, square for agents). Foot: the
  sheet's marginal information in one ruled row.
- **Signature.** Neatline frames; route-line steps; italic annotations;
  grid references.
- **Marks (round three, each behind a switch on the root).**
  `data-marks="marker"` gives the key numbers of the claim a wash of the
  focal tint, as a walker marks a route. `data-marks="overprint"` draws two
  series that share a column at full strength. The bars overlap by 42%, and
  the part that they share has the `overprint` colour of the tokens: the hue
  between the two inks, darker than both. No blend mode is in use.
  `data-colours="project"` lets a page take its listed colourway from
  `data-colourway`. Joe took all three on 2026-12-23 (D17 of the plan).
- **Never.** A pattern under data, a texture under body text, a compass
  rose, a fake fold.

### 06 `broadsheet`: Broadsheet (the data desk)

- **Thesis.** Two centuries of newspaper practice already solved the
  skimmer: headline, standfirst, by the numbers, a chart with a claim. Warm
  newsprint, serif headlines, condensed labels.
- **Lineage.** Financial Times and Economist chart desks; newspaper front
  pages; Bloomberg Businessweek under Richard Turley (Tracy Ma's training
  ground).
- **Type.** Newsreader for headlines (34 to 64 px, 600, leading 1.05,
  −0.015em) and reading text (17.5/1.55). Archivo at about 75% width, 600 to
  700, for kickers, chart titles, table text and labels (14 px or more).
  Kicker in capitals at 0.04em is a newspaper convention. JetBrains Mono
  for code.
- **Ground and ink.** Salmon newsprint, near-black warm ink. Dark is the
  late edition: warm charcoal, warm white ink.
- **Structure.** Radius 0 to 2. No shadow. 1 px ink rules; a **double rule**
  (2 px over 1 px) under the hero and above the foot. Desktop: a story
  column of eight beside a sidebar of four, split by a 1 px column rule.
- **Colour stance.** Ink on salmon, press red as focal, deep teal blue as
  comparison. Colour never sits on reading text.
- **Pieces.** Hero: kicker with a small red square before it, big serif
  headline, standfirst, a dateline row in condensed sans. Stats are a "By
  the numbers" sidebar: serif numerals 44 to 56 px over condensed labels,
  thin rules between; on a phone a two-by-two grid directly under the hero.
  Statement: a large serif italic pull quote with a 3 px ink rule on the
  left. Charts follow the desk idiom: a short red tag block (28 × 6 px) at
  the top left, a bold condensed claim, horizontal gridlines only, condensed
  labels, an italic source line. Tables are markets tables: condensed 14 px,
  thin rules, ▲ and ▼ with sign and tone. Steps carry large serif numerals
  hanging left. Callouts are sidebar boxes with a 3 px ink top rule and a
  condensed bold title. Compare: "the case for" columns; the pick has an
  inverse slug "Our pick · Recommended". Tabs: section navigation, text
  split by thin vertical rules, ink underline on the current. Buttons:
  condensed bold, ink fill. State marks: glyph plus condensed word.
  Presence: a byline ("With Friend and Bosun") plus marks. Foot: "Sources:"
  in italic above a double rule.
- **Signature.** Salmon ground; serif headlines; red-tag charts; double
  rules; by the numbers.
- **Dark.** Late edition. The red tag stays.
- **Never.** Grey text on salmon; oxblood; a drop cap; multi-column body
  text on a phone.

### 07 `flightdeck`: Flight Deck (the checklist and the glass)

- **Thesis.** Designed like aviation documents and displays: read under
  stress in three seconds. A briefing strip, readouts with a target bug,
  checklists with dot leaders, and a strict colour philosophy where each
  hue has one meaning.
- **Lineage.** Airbus cockpit displays and the B612 typeface made for them;
  approach-plate briefing strips; quick-reference checklists; the FAA colour
  philosophy for flight-deck displays (magenta for the commanded target,
  cyan for the selected, green for normal, amber for caution, red for
  warning).
- **Type.** B612 for text and titles (title 26 to 40 px, 700). B612 Mono for
  readouts, tables and labels. Labels and annunciators in capitals at
  0.04em, 14 px: the aviation convention, kept because it is the convention
  for a word that is a state. Reading text stays sentence case, 16/1.5.
- **Ground and ink.** Dark first: blue-black glass, cool white ink. Light is
  the paper checklist: cool white, black frames.
- **Structure.** Radius 2 to 4. No shadow, **no glow**. Panels with 1 px
  frames. Dense but never cramped: 44 px rows.
- **Colour stance.** Magenta is the target or the commanded choice (focal).
  Cyan is what is selected (`--select`, `--focus`). Green, amber and red are
  states only. White is the present value. This is the one direction where
  the interface carries two meaning-bearing hues.
- **Pieces.** Hero: a **briefing strip**, one row of boxed fields with a
  caps label over a value (Report, Period, State, As of); two by two on a
  phone; then the title and lede. Stats are **readouts**: caps label, boxed
  mono value 36 to 52 px, and the gauge shown as a linear scale with the
  present value in ink and a magenta target bug: every number answers
  "compared to what?". State marks and callouts are **annunciators**:
  rectangular, radius 2, caps word, 1 px frame in the tone (queued in ink
  outline, running green, review cyan, blocked amber, failed red, merged and
  shipped green solid). Callouts are boxed WARNING / CAUTION / NOTE with a
  caps title. Steps are a **checklist**: step name, a dot leader, the
  response (DONE, NOW, NEXT), a check box at the left; the current step has
  a cyan frame. Compare: "alternates"; the pick has a magenta frame and
  "Recommended". Tabs: page keys in a row, the current one inverse.
  Buttons: soft keys, 44 px, 1 px frame, caps label; primary inverse. Chart:
  1.5 px lines, tick marks on the axes instead of gridlines
  (`--chart-grid: ticks`), boxed endpoint labels (`--chart-endpoint:
  boxed`), magenta focal, cyan comparison. Flow: a systems synoptic, outline
  boxes joined by flow lines with arrowheads; the focal path magenta.
  Presence: crew annunciators (YOU, FRIEND, and the agent as AUTO with a
  square frame). Sync: LINK NORMAL / LINK LOST. Foot: a status line.
- **Signature.** Briefing strip; target-bug readouts; dot-leader checklist;
  annunciator states; boxed endpoints.
- **Light.** The paper checklist: same structure, black frames on cool
  white, deeper hues.
- **Never.** Glow, scan lines, fake radar, hex grids, a "futuristic" font.

### 08 `blotter`: Blotter (the terminal and the ledger)

- **Thesis.** Maximum honest density for the depth reader: a trading blotter
  at night, green-bar ledger paper by day. Monospace, zebra bars, codes,
  sparklines in every row. Hierarchy from inverse bars and weight, never
  from size.
- **Lineage.** Bloomberg Terminal; accountants' green-bar paper; `htop`;
  engineering logbooks.
- **Type.** Iosevka for everything dense (14 px; narrow, so a phone holds
  about 50 columns). Iosevka Aile for reading text if available, else
  Iosevka at 15 to 16 px. Title 22 to 30 px, 700: document scale. Labels in
  capitals: a terminal convention for a code.
- **Ground and ink.** Dark: warm black, warm white ink. Light: pale ledger
  paper with green bars (`--band`).
- **Structure.** Radius 0. No shadow. 1 px rules, dotted for subdivisions.
  **Zebra bars** in `--band` on every list and table. Padding on a 4 px
  grid, about two thirds of the house spacing; rows stay 44 px on a phone.
- **Colour stance.** Ink plus terminal orange for the focal series and the
  active row marker. Red and green only on signed deltas and states.
- **Pieces.** Hero: an inverse **header bar** in caps mono (kicker · period
  · state), then the title as one bold line and the lede. Stats are a
  **ticker**: cells with a caps label, a bold value, a signed delta with an
  arrow, and the sparkline shown; two by two on a phone, four across on
  desktop. Tables: caps column heads, zebra bars, right-aligned numbers;
  the stacked phone form is a two-line record. Tabs: a **function-key bar**
  ("1 QUEUE 14", "2 RUNNING 22"); the current key is inverse; number keys
  1 to 4 switch tabs. Buttons: square, 1 px ink edge, caps mono; primary
  inverse. State marks: a glyph and a three-letter code plus the word
  (○ QUE, ◐ RUN, ◆ REV, ▲ BLK, ✕ FAIL, ● MRG, ✓ SHP). Callouts: a caps
  prefix ("WARN") in an inverse tag, text after, rules above and below.
  Steps: log lines with a time or index column. Compare: a criteria-by-
  option matrix first; the pick column has an orange top bar. Chart: solid
  block bars, values at the bar ends, stepped 1.5 px lines, dotted grid
  (`--chart-grid: dots`), square points. Flow: boxes with 1 px rules and
  mono labels; edge verbs sit on the line. Code: native, with line numbers.
  Presence: codes ("YOU·OWN", "FRD·VIEW", "BSN·AGT"). Foot: an inverse
  status line.
- **Signature.** Density; ledger bars; the ticker with sparklines;
  function-key tabs; state codes.
- **Never.** Green text on black as body text, fake ASCII art borders, a
  blinking cursor.

### 09 `riso`: Riso (the two-ink zine)

- **Thesis.** Print-shop energy with rules: two inks and black, chunky
  condensed heads, a highlighter, stamps, hard offset shadows. Where two
  series overlap, the inks overprint, and the overlap is information.
- **Lineage.** Risograph zines; Tracy Ma's Businessweek pages ("garbage
  design" done on purpose, the in-joke); the retired neobrutalist public
  site (hard offsets, never blur).
- **Type.** Bricolage Grotesque. Title 38 to 84 px, 800, condensed (width
  75%), leading 0.95, −0.03em. h2 26 px 800. Read 16.5/1.5 at 400 to 500.
  Space Mono for labels, captions and stamps (14 px).
- **Ground and ink.** Paper white (barely warm), riso black. Dark is a night
  print: black paper, paper-white ink, brighter inks.
- **Structure.** 2 px ink borders. Radius 0 (stamps are round). One hard
  offset shadow (`4px 4px 0 var(--ink)`) on at most three things per screen:
  the lead stat, the pick, the primary button. A stamp or sticker may sit
  1.5° off level. **Controls never rotate.**
- **Colour stance.** Fluorescent pink (focal) and blue (comparison);
  overprint violet is the third. Yellow is a highlighter only: a ground
  behind ink text, never a data fill.
- **Pieces.** Hero: huge condensed headline with the key numbers on the
  yellow highlighter (`em` in the title); the state as a round rotated stamp
  with its word; meta in mono. Stats: 2 px bordered cells; the lead stat is
  a pink plane with `--on-focal` text and the offset shadow. Statement:
  giant, with highlighter. Steps: big numerals in pink squares with 2 px
  borders; `now` gets the shadow. Compare: bordered cards; the pick has the
  shadow, a rotated "PICK" stamp and a highlighted title. Callouts:
  stickers, 2 px border, title on highlighter. Tabs: folder tabs with 2 px
  borders; the current tab is yellow. Buttons: 2 px border; the primary has
  the offset shadow and on press moves 3 px into it. Table: 2 px outer
  border, inverse head row in mono. State marks: small stamps (2 px border,
  mono caps word, shape). Chart: flat bars with no outline; paired series
  overlap by a third of a bar and overprint (`--chart-blend: multiply` in
  light, `screen` in dark); labels in mono on small highlighter tags. Flow:
  chunky 2 px nodes, 2 px arrows, verbs on yellow tags; the focal node is a
  pink plane. Code: an inverse block. Presence: initial stickers, round for
  people and square for agents, overlapping. Foot: a mono colophon
  ("Two inks: pink and blue").
- **Signature.** Overprint charts; highlighter; stamps; hard offsets;
  condensed heads.
- **Motion.** The press (3 px into the shadow, 80 ms).
- **Never.** A coloured or blurred shadow, a rotated control, more than two
  inks on a page, halftone under text.

### 10 `plate`: Plate (the colour plate)

- **Thesis.** Colour is structure. A page takes one Wada colourway and
  builds with flat planes of it: the claim on the hot plane, the pick on the
  cool plane. No rules at all; planes and space separate things. Each
  project keeps one colourway.
- **Lineage.** Sanzo Wada, *A Dictionary of Color Combinations*; botanical
  plates; Penguin's colour-coded covers.
- **Type.** Fraunces for titles and large numerals (title 36 to 72 px, 500,
  largest optical size, slight softness; italics for names). Karla for text
  and labels (16.5/1.55). JetBrains Mono for code.
- **Ground and ink.** House neutrals. Planes carry `--on-focal`,
  `--on-comparison`, `--on-third` text at 4.5:1 or more.
- **Structure.** No hairlines, no borders. Radius 14 on planes inside the
  page; the hero plane is full-bleed with radius 0. No shadow. Sections
  alternate the ground and an 8% tint of the third hue.
- **Colour stance.** The colourway is the page's identity and its key.
  Report uses Jasper, Explainer Peach, Decision Russet, Console Eosine
  (`data-colourway` on the page root), to show one colourway per project.
- **Pieces.** Hero: the focal plane, full-bleed, with the title in Fraunces
  and the lede in `--on-focal`; under it a **chip key**: three chips with
  the colour's name and its meaning on this page ("Jasper red · this week",
  "Indigo · last week", "Sea green · target"). The key is defined once and
  every chart follows it. Stats: big Fraunces numerals on the ground; the
  lead stat sits on the comparison plane. Compare: three planes; the pick is
  the focal plane, the others a neutral tint; stacked on a phone, pick
  first. Callouts: tint planes by tone with a shape mark. Steps: numerals in
  small planes; `now` on the focal plane. Table: no rules, zebra tint.
  Tabs: text with a 3 px underline in ink on the current. Buttons: ink
  fill, radius 10. State marks: a shape in ink plus the word; tone colour on
  the shape for good, warn, bad. Chart: flat fills, radius 0, generous bar
  width, direct labels that use the colour's name once. Flow: nodes are
  chips; the focal node is the focal plane; edges 1.5 px ink. Code: an ink
  plane. Presence: a chip per participant with a shape mark. Foot: a
  colophon with the colourway's name and number.
- **Signature.** Colour planes; the chip key; Fraunces italics; no rules.
- **Never.** A gradient between planes, text under 4.5:1 on a plane, a
  fourth hue, a pill-shaped button.

## 8. Explorer shell (`showcase.html`)

Neutral chrome that does not favour a direction: system font stack, ink on a
neutral ground, hairlines. Phone first. This section describes the shell as
built.

- **One file, self-contained.** No network request at run time. Fonts are
  embedded as WOFF2 and only the fonts of the directions on screen are
  activated. The limit is 2.5 MB.
- **Specimens are documents.** Each specimen is an `iframe` with `srcdoc`
  built from tokens + pieces + one direction + one content page, so media
  queries see the frame's width. There are two kinds. A viewport specimen is
  a real screen: a fixed size, its own scroll and a fixed action bar. A tall
  specimen (`data-embedded`) is as tall as its content.
- **Phone, One view.** The chrome is two rows: direction (previous, name,
  next), theme, View; then the four page tabs. The specimen under it is a
  viewport specimen at the full width, sized in script.
- **Direction list.** The name opens a dialog with the ten directions. Each
  row has the number, the name, the first clause of the thesis, and Keep and
  Drop. The foot has the count, About and "Copy my picks".
- **About.** For the current direction: thesis, best for, weakest at, rule
  changes, type and lineage. Data from `directions.json` (the creative lead
  supplies the text).
- **View panel.** View (One, Four pages, Ten directions), Theme, Frame
  (Phone 390 px, Desktop 1360 px scaled to fit, with the scale stated) and
  Connection (Live, Offline).
- **Grids.** Four pages and Ten directions show first screens: two columns on
  a phone, four across from 560 px. A tap opens One and browser Back returns
  to the grid. Two specimens load at a time, near the screen. A first screen
  is never larger than life: a wide window with few specimens shows each at
  its own size, in the middle.
- **Desktop.** From 1180 px the default theme is Both: a light and a dark
  390 by 844 device beside the facts sheet, with linked scroll.
- **Reading place.** A change of direction keeps the reader at the same
  section.
- **Shortlist.** Keep and Drop per direction, kept in `localStorage`. "Copy
  my picks" puts one line on the clipboard: "Keep: 02 Unigrid, 04 Manual.
  Drop: 09 Riso. Undecided: 7." Where the clipboard is blocked, the line
  shows in a selected box.
- **State in the URL hash** (`#d=manual&a=report&t=dark&f=phone&v=one&c=live`),
  so a state can be linked and screenshotted. Keys: left and right arrows
  for the direction, 1 to 4 for the page, T theme, F frame, V view, K keep,
  X drop.
- **Host frames.** The shell uses no viewport-height unit, and its height
  does not grow inside a host frame. A host that frames the page at a fixed
  size sets `data-host="screen"` on the root, and the shell then fills that
  screen. `build.mjs` writes that form to `dist/showcase-artifact.html`.
- **Standalone specimens.** `build.mjs` also writes one standalone HTML per
  direction and page into `dist/` (not committed) for checks and for direct
  viewing.
- **Round two.** `round2.json` names one direction and a list of variants.
  `build.mjs` writes `../survey-round-2.html` and
  `dist/survey-round-2-artifact.html` from the same shell. A variant is the
  base direction with more root attributes, here one `data-motion` level.
  The shell's nouns, its start state and its shortlist key come from the
  `round` object. A motion round adds Replay and Speed (Full, Half,
  Quarter) to the View panel, key R for Replay and key S for Speed. On a
  phone, Replay takes the place of the theme key in the top row. The
  specimens of a grid start together, so that the levels can be compared.
  The hash gains `r` for the speed.
- **Round three.** `round3.json` uses the same shell. A round can name its
  pages, and `pageAttrs` gives one page its own root attributes: the console
  runs at `quiet` in every state. The attributes of a page win over those of
  a variant. `story.js` loads only in a specimen of the story page.
  `build.mjs` writes `../survey-round-3.html` and
  `dist/survey-round-3-artifact.html`.
- **Round four.** `round4.json` shows one page, the console, in two states:
  the fold and the sheet. State B has `data-rows="sheet"` on the root.
  `sheet.js` loads only in a specimen of a page with rows. The round starts
  in the One view on every screen, because the first screens of the two
  states are the same picture. `round.screens` makes each specimen of the
  One view a viewport specimen that fits the window: the phone form is 390 px
  wide and 560 to 844 px high, and the desktop form is 1360 px wide and
  900 px high at most, shown at a scale. A sheet needs a window of its own,
  and a tall specimen has none. `build.mjs` writes `../survey-round-4.html`
  and `dist/survey-round-4-artifact.html`.
- **Round five.** `round5.json` shows one page, the chart sheet, at two
  densities. A Report runs at `plotted` and prints every value that fits.
  B Console has `data-density="dense"` on the root, runs at `quiet` and prints
  key values on a line and on columns. On a phone the round starts in the One
  view at A, and on a wide window with the first screens of both at 390 px,
  so that the two heights of a chart compare at their own size. `build.mjs`
  writes `../survey-round-5.html` and `dist/survey-round-5-artifact.html`.
- **Round six.** `round6.json` shows the three real pages at two states. A Today
  is a picture of the live page at 390 px. It scrolls, it does not answer a
  touch, and one line over it gives the address and the time. B Survey is the
  page of section 6.7. On a phone the round starts in the One view at B on
  the story, and on a wide window with the first screens of both side by side.
  A change of state starts at the top of the page. `build.mjs` writes
  `../survey-round-6.html` and `dist/survey-round-6-artifact.html`.
- **Round seven.** `round7.json` shows one page, the story, at four states. A
  round with one page has no row of page tabs. A Bars is `real-story`. B Grid
  and C Grid, ink show `real-grid` in its place, and C has `data-units="open"`
  on the root. D Grid, dense shows it with `data-density="dense"` and the colours
  of B: 881 of the 1,367 issues are in view at 390 px, and the grid scrolls. A tap
  or a click holds a square in each of the three grids: its answer stays, straight
  lines go to its linked issues, and the other squares fade to 30%. On a
  phone the round starts in the One view at B. A wide window starts with the first
  screens of the four states, each 300 px wide or more from 1280 px on. A change of state starts at the top of the page. `build.mjs` writes
  `../survey-round-7.html` and `dist/survey-round-7-artifact.html`.
- **Round eight.** `round8.json` shows the states between, at six states. A Loads
  has the console at `quiet` and the report at `plotted`. B Empty, C Late,
  D Offline and E Failed show the console in one case each, and F No host shows a
  report 12 days after its date. A state with one page has no row of page tabs. D
  starts with the connection off, and Live in the View panel brings it back. On a
  phone the round starts in the One view at A on the console. A wide window
  starts with the first screens of the six states in the desktop form, three by
  two, and the window cuts none: they are 453 px wide at 1440 by 900 and 348 px at
  1280 by 720. `build.mjs` writes `../survey-round-8.html` and
  `dist/survey-round-8-artifact.html`.
- The explorer itself passes section 3 at 360 px.

## 9. Rule changes a direction needs (state them in the explorer)

`docs/visuals.md` "New values" says a new palette, hue, font or radius needs
Joe's decision. The direction sheet lists, per direction: new fonts; new
hues; radius and shadow changes; any capitals; any hue on the interface.
Capitals appear only in `survey` (section kickers), `broadsheet` (kicker),
`flightdeck` (labels, annunciators) and `blotter` (codes), each for the
convention named in section 7.

## 10. Fonts

Fetch Latin-subset WOFF2 at build time from the Fontsource CDN
(`https://cdn.jsdelivr.net/fontsource/fonts/<id>@latest/latin-<weight>-<style>.woff2`,
variable: `<id>:vf@latest/latin-<axes>-<style>.woff2`), verify the WOFF2
magic bytes, cache under `showcase-src/.fonts/` (git-ignored), and embed.
Record family, files, version, licence and source in `FONTS.md`; every family
must be under the SIL Open Font License or an equally permissive licence
(check `https://api.fontsource.org/v1/fonts/<id>`). Families: Inter,
JetBrains Mono, Archivo (with width axis), Hanken Grotesk, DM Mono, Doto,
Schibsted Grotesk, Source Sans 3, Source Serif 4, Newsreader, B612, B612
Mono, Iosevka (and Iosevka Aile if published), Bricolage Grotesque (with
width axis), Space Mono, Fraunces (with optical size), Karla. Use the fewest
weights that the direction needs. If a family is missing, report it and use
the closest listed substitute.

## 11. Verification (`verify.mjs`)

For every direction × page × theme × width (10 × 4 × 2 × 2 = 160 states),
in headless Chromium with a 390 × 844 or 1360 × 900 viewport:

1. No horizontal overflow (`scrollWidth <= clientWidth` on the root).
2. Every `a, button, input, select, summary, [role=tab], label.toggle` box
   is 44 × 44 or more at 390 px (inline links in sentences are exempt).
3. Inputs and selects compute to 16 px or more.
4. No computed font size under 14 px outside chart ticks; none under 12 px.
5. Text contrast: for each element with its own text, contrast against the
   nearest opaque ancestor ground is 4.5:1 or more (3:1 for text of 24 px or
   more, or 18.66 px bold).
6. Dead space: in the full-page screenshot at 390 px, no run of uniform rows
   taller than 211 px.
7. Fonts loaded: `document.fonts.check` passes for each family the
   direction names (no silent fallback).
8. Interaction smoke test on Decision and Console: press the primary
   action, see Dispatch, wait, see the log row reach "acknowledged"; switch a
   tab; type in the filter; toggle Offline and see the queued state.
9. `prefers-reduced-motion: reduce`: no running animation or transition
   longer than 0.01 s.
10. Identical content: the content HTML of each page is byte-identical
    across directions (hash it).

`verify.mjs <direction> --motion` checks the motion layer at each level. The
end state equals `still` to the pixel, the reading budget of the first phone
screen holds, and reduced motion gives `still`. `verify.mjs <direction>
--story` checks the story page: one current step at each scroll place, the
state of the figure at each step, the share of the window that the pinned
figure takes, one move for each property on a fast scroll, and the plain
document in print, in a tall frame, in a low window and without script.
`verify.mjs <direction> --charts` checks the chart sheet at both densities:
the fit of each text, the length of each mark against its number, the order of
the contrasts, the values rule, touch, sort, keys, motion, print, the page
without script and the round file. `--prove-charts` plants one fault at a time
and asks that the right check sees it.
`verify.mjs <direction> --real` checks the four real pages: the audit of this
section, each fact against the snapshot, the chart checks on each chart, long
titles, the sheet of a real row, the page without script and in print, no
request, and the round files. On `real-grid` it also checks the unit plot: each
square against its item, whole pixels and the height limits, the form, the hue
and the contrast of the four marks, a tap on 48 squares, a drag, the keys, the
key, one draw that ends in the `still` page, no task over 50 ms on a CPU four times slower,
print, and the page without script. There the fold has one line for each issue
with the name of its state, the list scrolls in a box, and a line is a target of
44 px that its link fills. For the bound it draws 1,367, 2,000, 5,000 and 20,000
items at three widths: the height limit, squares of 6 px or more on whole
pixels, the largest pitch that fits, and one height of the figure from 5,000 on. For
a grid that scrolls it checks the end where it opens, the two keys at each
place, the two buttons, a pull, a tap at both ends, the keys and print. It
checks that a tap brings its answer into a window of 643 px, and that the page
stays if the answer is in view or a finger is down.
For the hold it checks a mouse that peeks, holds and goes to the link, a finger
that taps and slides, each way to release, and the keys. It reads the links from
the list of the page in both directions and compares the rings, the ends of the
lines and the buttons of the row with them, on 14 items or more. It checks that
the other squares show at the faded share in a hold only, that the ink has 3:1 on
them, that a release gives back the figure at rest to the pixel, that the place
of the answer has one height, and that 40 links give 12 lines. At each motion
level it reads the page in the task of the press, and compares each end with the
`still` page. `--prove-real` plants the faults for them.
`verify.mjs <direction> --states` checks the states of the data on the three
pages of round eight, with a clock that the check turns. While a page loads, each
box of fixed height and all above it keeps its place, and the layout shift is 0.
A page that got its data equals the page with no case to the pixel. A load under
400 ms never says "Loading", a longer one says it by 450 ms, and a load ends
after 10 s. An empty state place moves nothing on the page. The data of a late page and of an offline page has the pixels of the
fresh page. It checks the age against the clock, one `warn` mark on the page, the
line at the top edge and its 2 s after the connection is back, the cross with its
cause and its button, the press in the next frame, the focus, a sentence for each
empty part, the empty chart in its place, the draw of each chart,
the report with no host, no script, print, the cut at `still`, the contrast, no
task over 50 ms on a CPU four times slower, and the round file. `--prove-states`
plants the faults for them.

Write `verify-report.json` and a contact sheet per direction
(`../evidence/showcase-<id>.webp`: the four pages at 390 px, light and dark)
plus one desktop sheet. The creative lead reviews the sheets.
