# Phase 2 as pull requests: Bosun artifacts on `house-3`

A research agent wrote this breakdown on 2026-12-25 for the delivery of [the plan](03-unified-architecture-plan.md). Production facts come from `origin/main` at `4585162807`. Plan facts come from this folder at `ee6e7a40ea`. No test or build ran, so sizes are estimates from the prototype line counts.

The design lead checked section 0 against the code and the live cluster on the same day: the turn command has no tools, the cluster has no `bosun-artifacts` workload, `house-2.css` answers 200 and `house-3.css` answers 404. Section 5a has the design answers. Section 5b has Joe's answer.

The tracker has phase 2 as HOME-2607. Pull requests 01, 02 and 03 are HOME-2608, HOME-2609 and HOME-2610, and the decision of section 5b is HOME-2611. Phase 1 was in review on that day, as pull requests #10907 (the token source) and #10906 (the guide).

## 0. Read this first: the pipeline is off

The plan assumes that Bosun publishes pages today. It does not.

- Commit `03a9ee777b` (2026-12-15, HOME-1728) deleted `projects/factory/chart/templates/discord-artifacts.yaml`. That file held the artifact service and the Job that uploads `/_lib/`.
- `projects/bosun/chart/templates/` has no replacement. The cluster had no `bosun-artifacts` Deployment or Service at 01:23Z on 2026-12-25.
- Bosun has no tools. Its command has `--max-turns 1`, `--strict-mcp-config` and `--tools ""` (`projects/factory/discord/direct_ate_turn.go:54-60`).
- Old pages and `/_lib/` still have a route. `house-2.css` answers 200, and `house-3.css` answers 404.

So phase 2 must first restore the upload and the service. Its exit check also needs a tool path for Bosun, which Joe decided (section 5b). The kit, the gate and the Discord images can start without that answer.

## 1. Today: from the model to the reader

```mermaid
flowchart LR
  bosun[Bosun turn] -.->|MCP put, removed| svc[bosun-artifacts, not deployed]
  svc -->|stores, then lints| pages[(bosun-artifacts bucket)]
  image[connector image] -.->|upload Job, removed| libs[(bosun-libs bucket)]
  pages -->|pages| edge[edge route with CSP]
  libs -->|house files| edge
  edge -->|sandboxed page| reader[reader]
  bosun -->|fenced chart block| bridge[discord-bridge]
  bridge -->|source| render[factory-discord-render]
  render -->|PNG| discord[Discord message]
```

1. The live prompt is in the repository: `projects/bosun/chart/values.yaml:150-223`. This answers audit Q1 and an open point of plan section 13.
2. Line 165 of that file tells the model "You have no tools". Lines 172 to 183 tell it how to write chart blocks.
3. The artifact service code is still on main: `projects/factory/discord/artifacts/`, with its command in `projects/factory/discord/cmd/bosun-artifacts/main.go`.
4. Its `template` tool returns the brief, the base page and three examples (`artifacts/mcp.go:269-310`).
5. Its `put` tool stores the file at `artifacts/artifacts.go:150` and lints it at `:155`. The lint "never blocks a put" (`artifacts/lint.go:12-15`).
6. A put replaces the file at the same path. The service keeps no earlier version (`artifacts/mcp.go:316`).
7. `projects/factory/discord/libs/libs.bzl:9-25` lists the kit files. `libs/sri_test.py:28-33` freezes their hashes.
8. `projects/factory/connector/image/BUILD:14-71` puts the kit files, both commands and the bridge in one image.
9. The edge serves pages with a sandbox CSP (`projects/home-cluster/platform/edge/chart/values.yaml:106-141`, CSP at `:131`). A page has no network, storage or form.
10. Chart blocks are live. `projects/factory/discord/render.go` sends at most four to `projects/factory/discord/render/` (Rust), which returns PNG files.

## 2. The pull requests, in order

There are 26. Every one follows `docs/agents/reference.md` "Delivery mechanics". "Gated" names a path from `REVIEW.md` "Joe decides".

**Rule for the kit.** Work happens in `projects/shared/design-system/kit/`, which no reader loads. Pull request 19 freezes a copy as `house-3`. Until then a kit change cannot break a page.

### Track A: restore delivery

#### 01. Restore the upload Job for the artifact libraries
- **Problem:** Nothing uploads a new file to `/_lib/`. The Job went away with the v1 chart.
- **Goal:** A file in `LIBS` reaches `https://artifact.jomcgi.dev/_lib/` after a sync.
- **Changes:** New `projects/bosun/chart/templates/libs.yaml` with its values and chart test. Copy lines 216-301 of `03a9ee777b^:projects/factory/chart/templates/discord-artifacts.yaml`. In `cmd/bosun-libs/main.go:94-100`, compare content, because the code compares size only.
- **Done when:** the chart test finds one PostSync Job and a policy with egress to Garage only; a Go test refuses a changed file of equal size; the live Job ends Complete; `house-2.css` still answers 200 with its old hash.
- **Depends on:** nothing. **Parallel with:** 02, 03. **Size:** small.
- **Live change:** none for a reader. The same files upload again. **Gated:** none.

#### 02. Pin the three Survey font families in the artifact libraries
- **Problem:** The prototype embeds fonts from Fontsource `@latest`. A production page needs pinned files under `/_lib/`.
- **Goal:** Source Sans 3, Source Serif 4 and JetBrains Mono are pinned woff2 files in `LIBS`.
- **Changes:** `MODULE.bazel` (copy the npm pins at `:143-178`), `projects/factory/discord/libs/libs.bzl`, the libs `BUILD` and the licence files.
- **Done when:** each archive has a sha256; `sri_test` passes; the four files total about 207 KiB; each file has its licence; after 01, each URL answers 200.
- **Depends on:** nothing to merge, 01 to be live. **Parallel with:** 01, 03. **Size:** small.
- **Live change:** none. These are new names that no page loads. The new image restarts the bridge once. **Gated:** none.

#### 03. Add shared browser checks for a rendered page
- **Problem:** The render checks live in `showcase-src/verify.mjs`, a 405 kB script that needs Puppeteer. CI does not run it, and the repository uses Playwright.
- **Goal:** One library measures a page at 390 and 1360 px, in light and dark, in CI and later in the gate.
- **Changes:** New `projects/shared/design-system/check/` with a package entry in `pnpm-workspace.yaml`. Copy `launchBrowser` and `checkPage` from `projects/jomcgi-site/check/browser.mjs:17-200`, and the test rule from `projects/jomcgi-site/web/BUILD:191-207`. Port only these checks: overflow, text size, target and input size, contrast, dead space, clipped labels, fonts loaded, console and CSP errors.
- **Done when:** a clean fixture passes four states; one planted fault for each check fails with the element named; the browser test runs in PR CI; the page runs under the edge CSP string.
- **Depends on:** nothing. **Parallel with:** 01, 02, 04. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 04. Restore the artifact service behind a flag that is off
- **Problem:** The `put` service has code and no Deployment. Its design notes and the edge comments still describe v1.
- **Goal:** One value turns the service on in the bosun chart.
- **Changes:** New `projects/bosun/chart/templates/pages.yaml`. Copy lines 23-194 of the deleted template, without the notes parts. Name the value `pages`, because `artifacts` already means the turn event service (`bridge.yaml:31`). Correct `projects/factory/discord/server-agents.md:975-1200` and `edge/chart/values.yaml:132-134`.
- **Done when:** the default render has no new object; with the flag on, the test finds the Service, Deployment and network policy; an empty atespace list fails the render; the docs name the new template.
- **Depends on:** 01 (same values file). **Parallel with:** 02, 03, 05. **Size:** medium.
- **Live change:** none while the flag is off. **Gated:** none. Update `docs/THREAT-MODEL.md` if the boundary text is old.

### Track B: the kit

Each pull request here adds one real page to `kit/pages/` and runs the checks of 03 on it. Those pages become the templates.

#### 05. Build the kit and render a report without a chart
- **Problem:** Nothing assembles the tokens, the pieces and the Survey grammar into one CSS file and one script. The prototype also carries ten directions.
- **Goal:** A Bazel target builds `kit.css` and `kit.js`, and a text report renders with them.
- **Changes:** New `projects/shared/design-system/kit/`. Take Hero, Stats, Spec rows, Callout, State, Table, Foot and Button from `pieces.css`, and blocks 1 and 2 from `directions/survey.css`. Read the generated tokens of HOME-2599. Remove the hooks of other directions.
- **Done when:** the report passes the checks in four states; no colour literal exists outside the token file; all seven state words of plan 5.5 render with shape and word; the page reads in full without script; it prints.
- **Depends on:** HOME-2599, 02, 03. **Parallel with:** 04, 16, 21. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 06. Draw line, column and paired charts from a table
- **Problem:** `house-2` needs Vega-Lite JSON for a chart. The prototype draws from a table, but a line puts its rows at equal steps, so a missing day takes no space.
- **Goal:** A report page shows a line with a true time scale, a column chart and a paired chart.
- **Changes:** Port `readTable`, `Plot`, `drawLine` and `drawBars` (`pieces.js:190-545`) and their CSS. Add the time scale, the gap and the range. Use the `context` role of HOME-2602.
- **Done when:** a planted missing day leaves a gap of one day; each mark has a lie factor of 0.95 to 1.05; labels do not overlap at 390 px; the table stays for a screen reader and without script.
- **Depends on:** 05, HOME-2602. **Parallel with:** 08, 09. **Size:** medium, close to the limit. Move the paired chart to 07 if it passes 600 lines.
- **Live change:** none. **Gated:** none.

#### 07. Draw ranked bars, small multiples, table bars and meters
- **Problem:** The other chart forms share the plot code of 06. A report of a comparison needs them.
- **Goal:** A comparison report renders with all four forms and a table that sorts.
- **Changes:** Port `drawHBars`, `drawPanels`, `initBars` and the gauge, spark and meter code (`pieces.js:545-612`, `:747-893`).
- **Done when:** all bars start at zero; panels share one scale; a sort works by key and by touch and says its order to a screen reader; the page passes in four states.
- **Depends on:** 06. **Parallel with:** 08, 09, 10. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 08. Add Flow, Steps, Timeline and Code for an explainer
- **Problem:** An explainer uses Mermaid today, and a wide diagram shrinks its text on a phone. The kit has its own Flow in HTML.
- **Goal:** An explainer page renders its flow top to bottom at 390 px.
- **Changes:** Port the Flow, Steps, Timeline, Key and Code parts of `pieces.css` and `pieces.js:894-911`.
- **Done when:** a flow of 12 nodes has no text under 14 px at 390 px; edges keep their verbs; long code scrolls in its own box, which takes keyboard focus; the page reads without script.
- **Depends on:** 05. **Parallel with:** 06, 09. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 09. Add Compare, form controls and the action bar for a decision
- **Problem:** A decision page has no shared card or buttons. The artifact host cannot send an answer, because its CSP blocks network and forms.
- **Goal:** A reader picks an option and copies one answer line.
- **Changes:** Port Compare, Segmented, Toggle, Field and the action bar with a local host only (`pieces.js:49-157`, `:1186-1209`). Leave out Presence, Sync, Ballot and Dispatch, which are phase 4, and the simulated live host.
- **Done when:** the pick is first and named; each target is 44 px and each input has 16 px text; the page works by keyboard; no text on the page says that an answer was sent; copy works, or the line can be selected.
- **Depends on:** 05. **Parallel with:** 06, 08. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 10. Add tabs, a filter bar and rows for a console
- **Problem:** In the prototype a reader without script sees one of four tabs. A console is mostly rows.
- **Goal:** A console page shows every row with and without script.
- **Changes:** Port Tabs, Filter bar and Rows (`pieces.js:911-993`, `:1209-1221` and `pieces.css`). Without script, print every tab as a section with its heading.
- **Done when:** the page without script holds every row; tabs follow the ARIA keyboard pattern; a filter says its count to a screen reader; an open row causes no page overflow.
- **Depends on:** 09 for the controls. **Parallel with:** 07, 08. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 11. Add empty, loading, stale and failed states and the page age
- **Problem:** Parts have no common way to say that data is missing or late. The prototype shows a host error such as "502".
- **Goal:** Each part shows its own state, in the words of a reader (D21).
- **Changes:** Port the data states and the page age (`pieces.js:1246-1332` and `pieces.css`). Add a short fixed list of failure causes.
- **Done when:** each state renders for a chart and for a list; the first screen has a layout shift of 0; the clock is an input of the test; no raw status code is a cause; an old report shows its age.
- **Depends on:** 06, 10. **Parallel with:** 12. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 12. Add the Quiet motion level
- **Problem:** Controls and rows change with a cut. Joe chose Quiet as the default for a console (D16).
- **Goal:** `data-motion="quiet"` gives Press, Slide, Unfold, Swap, Wash, Turn and Sort.
- **Changes:** Port the base and the Quiet moves of `motion.js` (956 lines) and `motion.css`. Remove the Lively level.
- **Done when:** the end state equals the Still page to the pixel; reduced motion runs nothing; a control answers in the same frame; no style of the layer stays on an element.
- **Depends on:** 07, 09, 10. **Parallel with:** 11. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 13. Add the Plotted motion level and chart touch
- **Problem:** A page that shares information uses Plotted by default (D16). Charts need Scrub at every level.
- **Goal:** Charts draw once, numbers count once, and a touch reads a value.
- **Changes:** Port Arrive, Count, Plot, Route, Fill, Settle and Scrub from `motion.js`.
- **Done when:** first-screen text reads within 350 ms and numbers are final within 1 s; the end state equals Still; touch, mouse and keys give the table's numbers; print and the checks use Still.
- **Depends on:** 08, 11, 12. **Parallel with:** 14 to 18. **Size:** three pull requests. Scrub is the first one (HOME-2642). The draws of the charts follow it (HOME-2656), and then the draws of the rest of the page (HOME-2657). HOME-2657 lands after HOME-2677: the old rule for the kit's own look drops the `@keyframes` of Arrive, so its test fails on the kit of `main`.
- **Live change:** none. **Gated:** none.

#### 13b. Draw the marker under the key numbers of a claim
- **Problem:** Joe chose the Marker as one of the three marks of Survey (D17). In the approved pages a stroke of the focal hue stands under the key numbers of the title. The kit has no rule for it, and `docs/visuals.md` describes a wash on `highlight`, which is half as strong.
- **Goal:** An `em` in the title of the hero and in the claim of a figure has the stroke of the approved pages.
- **Changes:** One rule in the hero and one in the figure, with a colour from the focal role and the surface. The sentence of `docs/visuals.md`, the kit README and one sentence in the brief for the model. At Plotted the stroke draws once after the title arrives: that part follows HOME-2657. One marker has one place against the letters: the stroke starts 0.235em under the baseline and ends 0.185em over it, in the title and in a claim, so it covers about 40% of the letter x in both fonts. In forced colours the stroke goes away.
- **Done when:** ink on the stroke has 4.5 to 1 or more in both schemes; a marked phrase that wraps keeps the stroke on each line; no new colour value and no new token name; each block that holds the hero or the figure equals a fresh build.
- **Depends on:** 05. It lands after HOME-2677 and before 19: without `base`, a marked phrase needs the upright weight from its piece, and that rule goes into this pull request. **Size:** small. The tracker has it as HOME-2704.
- **Live change:** none. **Gated:** none.
- **Built:** the marker is the last part of #10965, after the own look of HOME-2677 and the draws of HOME-2657: one pull request for the three saves two rounds of the merge queue. Track G of [phase 3](05-phase-3-pull-requests.md) has the order of the kit line.

#### 14. Write the artifact brief for the five archetypes
- **Problem:** The brief names old parts and "Blue is the one accent" (`artifacts/brief.md:21`). It has three examples and no choice of archetype.
- **Goal:** The model picks an archetype from the reader's question, then copies its page.
- **Changes:** New `artifacts/brief-house-3.md` beside the old file, not embedded yet. Finish the pages of 05 to 10 as templates. Map the seven missing content types of plan 5.4 to an archetype.
- **Done when:** every class in the brief exists in the kit, by test; every template passes the checks; the brief has no colour value; it is shorter than 120 lines; it agrees with `docs/visuals.md`.
- **Depends on:** 05 to 10, HOME-2600. **Parallel with:** 11 to 13, 15 to 18. **Size:** medium.
- **Live change:** none, because nothing embeds the file. **Gated:** none.

### Track C: the blocking gate

#### 15. Check a page before storage and add the kit rules
- **Problem:** The lint runs after the file is public. It does not know inline styles, claim titles, source lines or state words.
- **Goal:** With `LINT_MODE=block`, a page with a fault is never stored.
- **Changes:** `artifacts/lint.go`, `artifacts.go:149-156` and `mcp.go:316-317`. Keep `warn` as the default mode. Apply the new rules only to a page that links `house-3`. Give each fault a rule name and a fix.
- **Done when:** in block mode, the storage stub gets no call for a bad page; in warn mode, today's tests pass unchanged; each rule has one bad and one good page; every template of 14 passes.
- **Depends on:** 05 for the class names. **Parallel with:** 06 to 13, 16. **Size:** medium.
- **Live change:** none, because the service is off. **Gated:** none.

#### 16. Build the render gate service
- **Problem:** No service can open a page and measure it. The plan leaves the place of the browser open.
- **Goal:** `POST /check` takes HTML and returns the faults and four PNG files.
- **Changes:** New `projects/factory/discord/gate/` (Node, its own image) around the library of 03. Serve `/_lib/` from the image and block every other request. Use one page at a time, a time limit and a new browser context for each call. Copy the image rules of `projects/jomcgi-site/check/BUILD`.
- **Done when:** a clean page returns no fault and four PNG files; a page with an endless loop ends at the limit; a request to another host is refused and reported; the CSP string equals the edge value, by test.
- **Depends on:** 03. **Parallel with:** 04 to 15. **Size:** medium.
- **Live change:** none. **Gated:** none.

#### 16b. Run each check of the render gate in its own process
- **Problem:** The gate of 16 measures a page in the process of the service. A page that blocks that process, fills its memory or breaks an answer of the browser library stops the service for each caller. The README of the gate lists these pages under "Known gaps".
- **Goal:** A page can end only its own check.
- **Changes:** A parent process has the HTTP server, the queue, the limits and the log, and loads no browser library. It starts one child process for each check and reads one bounded answer from it. A check that passes a time or memory limit, or that ends its child, returns a named fault with status 200.
- **Done when:** each hostile page of the review of 16 returns a named fault and the next call passes, by test with a real browser; `/healthz` answers while a check runs; the pull request gives the start cost of a child.
- **Depends on:** 16. **Parallel with:** 17. **Size:** medium.
- **Live change:** none. **Gated:** none. The tracker has it as HOME-2646.

#### 17. Refuse a failing page in put and return its screenshots
- **Problem:** The author never sees the page. The tool result holds text only (`artifacts/mcp.go:219-224`).
- **Goal:** `put` stores a page only after the gate passes, and returns the screenshots as MCP image content.
- **Changes:** A gate client in `artifacts/`, `Store.Put` and the call result in `mcp.go`. Copy the timeouts and size limits of `projects/factory/discord/render.go`. Add `GATE_MODE=off|block`, with `off` as the default. Correct the texts at `mcp.go:65-73` and `:316-317`, which disagree about inline files (audit C11).
- **Done when:** a failing page is not stored, and the old page at that path stays; the result of a pass has four images, and the result of a refused page has the images that the gate gave; a gate that is down gives "try again" and stores nothing; files that are not HTML skip the gate.
- **Depends on:** 15, 16. **Parallel with:** 06 to 14. **Size:** medium.
- **Live change:** none while the mode is `off`. **Gated:** none. The tracker has it as HOME-2655.

#### 18. Deploy the render gate and turn on the service and both gates
- **Problem:** The gate runs page code that a model wrote. It needs a pod with no way out.
- **Goal:** The service runs with both gates on `block` before anything can call it.
- **Changes:** Two pull requests, because the Argo CD application reads the values from `HEAD` and pins the chart version. The first adds the chart parts with the default off: new `projects/bosun/chart/templates/gate.yaml`, the gate settings and more memory for the service, and the network rule between the two. The chart refuses the gate mode `block` when the Cilium policies are off, so the gate never runs without its egress deny. Copy the egress deny of `templates/render.yaml:20-21`, and the gVisor class and `/dev/shm` volume of `03a9ee777b^:projects/factory/chart/templates/discord-browser.yaml`. Start from the site check's memory values (`projects/jomcgi-site/chart/values.yaml:76-104`). The second sets the flag of 04, the pool `agent` as the only caller and both modes.
- **Done when:** the pod has no egress, no token and a read-only root, and only the artifact service can reach it, by chart test; both Deployments are Ready; the gate pod runs under gVisor with no restart. The probe from another pod and the memory of ten pages move to entry 20: a session can only read the cluster, and no page reaches the gate before entry 19.
- **Depends on:** 04, 16b, 17. **Parallel with:** 06 to 14. **Size:** small.
- **Live change:** two new pods, and no caller. Set the flag to false to go back. A gate that never gets Ready delays each later sync of Bosun until the values go back. **Gated:** none. Update `docs/THREAT-MODEL.md`. The tracker has it as HOME-2682.
- **Live:** since 2026-12-26. The first start, on 2026-12-25, failed under gVisor, and the values went back (#10996). #10998 repaired the start check, and #11018 turned the values on again. The gate pod was Ready 15 seconds after its creation, under gVisor and with no restart, and the two runs of its start check took 6.6 and 2.3 seconds. No turn has a page tool yet.

### Track D: switch over

#### 19. Freeze house-3 and give it to the template tool
- **Problem:** `lint_test.go:90-105` fails if `LIBS` has a newer house version than the template. So the file and the template must change together.
- **Goal:** `/_lib/house-3.css` and `house-3.js` are live and frozen, and `template` returns the brief and the five pages that use them.
- **Changes:** Copies of the built kit in `libs/house/`, `libs.bzl` and the hashes in `sri_test.py`. Allow one file list for each house version (`sri_test.py:15-23` has one list). A new folder `artifacts/house-3/` holds the frozen words file, the brief, the list of names and the five pages of 14: report, explainer, decision, console and charts. Each page is a checked-in copy in which only the two head tags changed. A page links the two files by their full address on the artifact host, each with its `integrity` hash and `crossorigin`. The lint asks for both, and it refuses a relative link to `house-3`. The lint reads the frozen words. `template` with no name returns the house line, the brief and the five names as plain text; with a name it returns that page. The gate image takes the two files from `LIBS`. `house-1`, `house-2` and their lint rules do not change, and a `house-2` page gets the note `old-house`. Remove the old examples.
- **Done when:** the frozen style, script and words equal the build of that commit, by one test that the first later change of the kit removes; `house-1` and `house-2` hashes do not change; each of the five frozen pages passes the gate, by the test of the gate; the frozen brief and pages agree with the frozen words, by test; all new URLs answer 200 with the pinned hash; an old page still opens.
- **Depends on:** 01, 11, 13, 14, 15, and each change of the built kit that is open: HOME-2656, HOME-2657, HOME-2679 and HOME-2677. The upload of a library file is final, so a wrong copy means `house-4`. **Parallel with:** 21 to 23. **Size:** large in lines, because of two copied files. The hand-written part is small.
- **Live change:** new names beside the old ones, so no published page changes. **Gated:** none. The tracker has it as HOME-2688.
- **Built:** the branch `t3/artifacts-freeze-house-3`, two commits on the head of #11028 (phase 3), because that pull request changes three pieces of the kit and lands first. Each `house-3` page pins the sha384 of its style sheet and its script, with `crossorigin="anonymous"`. The lint rule `house-link` refuses a tag of a house file that is not exact: no host, another hash, no `crossorigin`, or one of the two attributes more than one time. Its text gives both exact tags. Hosted tests of the Discord folder and of the design system: 37 of 37 pass. The gate test posts the report page with one wrong character in a hash: the browser refuses the file, and the page has the fault `console`, and for the style sheet also `fonts` and `contrast`. The delivery owner read the whole branch and built the kit of that head again: `house-3.css` (130,255 bytes), `house-3.js` (123,825 bytes) and the words file equal that build byte for byte. The two sha384 values are the same in `sri_test.py`, in the constants of the lint and in the two tags of each of the five pages, and a Go test holds the constants against the files. A third pin holds the frozen words file.
- **Order:** this entry lands before S49 and S50 of phase 3, which change pieces of the kit, so that the test of the copy holds at its own commit. The pull request of S49 and S50 then removes that test, by its rule, and their new forms reach Bosun pages with a later house version. If a review changes a kit file before this lands, the copies are made again, and the test of the copy is the proof.
- **Pull request:** #11037, a draft of two commits on `main` after #11028 landed. No source of the kit differs between the two bases, so the copies are those of `main`. Its first check failed in one case of `own_look_browser_test`, which this change does not touch: the kit script shows "Loading" after 400 ms, and the test takes its two pictures with no look at that timer (HOME-2746). The delivery owner started the check again one time, and the second run passed. An independent security review then read the head: verdict land, with no finding that the change causes. Its notes: the five pages, the brief and `templates.json` have no byte pin; two comments and one sentence of `server-agents.md` are not exact; the upload Job runs after the rollout. Two more findings are about lint code that `main` already has (HOME-2747, private). Their repair is #11046. #11037 merged at 11:21 UTC on 2026-12-26.
- **Live:** CI published the Bosun chart 0.204.0 at 11:24 UTC, and the Bosun app was Synced and Healthy on it at 11:29 UTC. The upload Job ran at 11:29 UTC: it uploaded `house-3.css` and `house-3.js`, and it left `house-1` and `house-2` unchanged. At 11:30 UTC both new addresses answered 200, and the sha384 of each answer equals its pin in the lint. The four files of `house-1` and `house-2` are byte-equal to the files of the repository. Not checked: a stored page of an older house version in a browser, which needs a sign-in.
- **The lint repair (HOME-2747):** #11046, a draft of four commits on `main`, since 11:39 UTC on 2026-12-26. Under `block`, only a kit page is stored, and each goes through the kit rules and the gate. The lint refuses some elements that a browser and the lint can read in different ways. `put` stores no SVG file: a drawing is a part of a kit page, or a PNG. Hosted tests: 25 of 25 pass. Its first check failed in one target that the change does not touch, `home_browser_test` of the site (HOME-2752 of phase 3), and the second attempt passed at 12:21 UTC. An independent security review read the head: its verdict is to land, and it found nothing that the change causes. The pull request merged at 12:54 UTC. CI published the Bosun chart 0.208.7 at 12:57 UTC. The Bosun app was Synced and Healthy on it at 12:58 UTC, and the artifact service runs its new image since 12:58 UTC. No page was stored as a live check, because no turn has the page tools.
- **The findings of that review (HOME-2753):** one lint rule to repair soon and six notes, each in code that `main` already has. The repair is built on the branch `t3/artifacts-lint-review-findings` (three commits, hosted tests 25 of 25). A kit page has one kind of `link`, the house style sheet in its exact form, and the lint refuses more elements and attributes that no kit page uses. Pull request: #11050, a draft of three commits on `main` after #11046, since 12:57 UTC on 2026-12-26. The replay onto `main` kept each patch equal. Its first check passed at 13:00 UTC. An independent security review read the head: its verdict is to land, with nothing at the levels block and fix-soon. The pull request merged at 14:05 UTC, as three commits. Its chart is live: the Bosun application is Synced and Healthy at 0.213.6 since 14:14 UTC, and the artifact service has 1 of 1 pods ready. The page tools stay off until Joe's decision (HOME-2719) and the change of HOME-2754.
- **The notes of that review (HOME-2754):** the two house tags of a page get their exact form. The address has no query, no fragment and no white space, the house script has only the attributes of the template, and a house tag is not in a `template`. One sentence of the document gets its exact list. It is built on the branch `t3/artifacts-lint-house-tags` (two commits, hosted tests 25 of 25). The two tags share one check, and the text of a tag must match the pattern that the gate uses for its font check. Pull request: #11054, a draft on `main` after #11050, since 14:06 UTC on 2026-12-26. The replay onto `main` kept each patch equal. Its first check passed at 14:22 UTC. One short independent security review read the two commits: its verdict is to land, with nothing at the levels block and fix-soon, and four notes. A third commit repairs the four: the text of a house tag has no `&`, a house script that is still open at the end of the page is a fault, and one fault text, one sentence of the document and one comment say what is true. The delivery owner read that commit, and no other review reads it. Its check passed. It merged at 18:46 UTC on 2026-12-26 and is live with Bosun chart 0.222.11 since 18:53 UTC. Each change of code that the page tools need is now in the pinned chart, and the tools wait for the decision HOME-2719.
- **A ruling reversed:** the brief of the delivery owner said that a `house-3` page links its files with no `integrity` hash, because page and library come from one host and a model must copy the hash. That was wrong. The statement of `HOME-2608-1` and `projects/bosun/ARCHITECTURE.md` say that published pages pin the hash. The pages and the library files are in two buckets with two keys, so the pin is a second control. The lint refuses a page with a wrong tag in the deployment (`lintMode: block`), and its fault gives the exact tag. The page check and the edge answer a library request with the CORS header that the hash check needs. The builder named the conflict and repaired it in a second task, which also wrote the steps of a freeze into the kit README.

#### 20. Give Bosun the artifact tools in each server
- **Problem:** Bosun cannot call `put`, and one turn gives it no chance to fix a page.
- **Goal:** In each server, Bosun makes a page, reads its screenshots, repairs it and posts the link.
- **Changes:** HOME-2675 binds a write to the place of its turn first, in pull requests that change no live turn. Then two pull requests. The first (HOME-2683) changes the `claude` command, and only for a default turn that has a place: the bridge writes the MCP configuration into the command from its fixed map, with a placeholder header, the four tools by name, eight model steps and ten minutes (`direct_ate_turn.go:50-60`). A turn that ends at the step limit gets the general failure line: the turn agent sends only the result text, the usage and the exit code, so the bridge cannot see the limit. The bridge writes the whole command and the turn agent runs it as it is, so this needs no new seed. Each other turn keeps the command of today, also a turn with no place and a pool that names `personal-mcp`. The activation (HOME-2684) is two pull requests, because the Bosun application pins the chart and reads the deploy values from `HEAD`: one pull request would give a turn the tools before the pinned chart has the new prompt. The first changes only the chart: a prompt that is true with and without the tools, that says that share links are off and that allows at most three `put`s for a page; a bridge drain of 600 seconds; and a render that fails when a pool names `bosun-artifacts` while the artifact service is off for it. The second follows the chart pin: it names `bosun-artifacts` in the `mcpServers` of the default pool in the deploy values, and corrects the records. Only the default runner gets the tools: the runners `unsafe`, `offer` and `explorer` get none.
- **Done when:** the built-in tools stay off, by test; the command of a turn with no tools is unchanged, by test; one real page passes at 390 px, and the model names something that only its picture shows; a bad page is repaired in the same turn; a probe from another pod to the gate fails; the memory of the gate stays under its limit for ten pages; the spend stays under the 2 USD cap.
- **Depends on:** HOME-2675 (the check that the answer of 5b needs), HOME-2678 (a storage limit for each server), HOME-2681 (the memory recall of a closed channel), 18, 19, and the lint repair of HOME-2747, which the security review of 19 asked for. **Parallel with:** 21 to 26. **Size:** medium.
- **Tickets that exist:** HOME-2501 names the turn agent as the place for the MCP configuration. For a Bosun turn that is not so, and a note is on that ticket. Only the server that an atespace is named for gets the MCP servers of its pool (HOME-1936, `projects/factory/discord/mcp_servers.go:23-31`). HOME-2502 has the same route for Joe's server, and its choice about `personal-mcp` is Joe's. This entry changes neither.
- **Not verified before the activation:** that CLI 2.1.329 accepts the flags, that a picture in a tool result reaches the model in a `--print` turn, that the live gateway replaces the placeholder header for this service, and that the CLI accepts a server with no session ID. Also not measured: the time of a page turn. The `claude` process gets 510 of the 600 seconds, and a page with two repairs can pass that. The first real turn that makes a page is the test, and the way back is one values change: remove the `mcpServers` line.
- **Live change:** none for the pull request of HOME-2683; the prompt and the drain for the first pull request of the activation; the tools, in each server, for its second. The brief names the way back. **Gated:** yes, if a pull request edits the text or a live test of `HOME-2535-1` (`projects/bosun/INVARIANTS.yaml:46-51`). Neither needs to.

### Track E: images in chat

#### 21. Draw Discord images in the Survey theme
- **Problem:** The renderer has its own palette and Inter. Its colours are copied in two JSON files, in Rust and in the prompt.
- **Goal:** A Discord chart uses the generated tokens and the Survey fonts.
- **Changes:** `projects/factory/discord/render/theme/*.json` from the generated files, the literals at `src/table.rs:11-18` and `:192-236`, the theme test at `src/main.rs:559-576`, the fonts in `render/BUILD:49-68` and the goldens. Remove the fixed colours from the prompt at `projects/bosun/chart/values.yaml:179-180`. The generated files still name Inter, so the generator changes too.
- **Done when:** a drift test compares both themes with the generated files; the source has no other hex colour; `fidelity.py` passes on new goldens, with its output in the pull request; old and new images stand side by side in the pull request.
- **Depends on:** HOME-2599. **Parallel with:** everything except 22. **Size:** medium, without the PNG files.
- **Live change:** yes, for each new image. Lower the image pin to go back. **Gated:** none.

#### 22. Lay out Discord images at 380 px for a phone
- **Problem:** A phone shows a 600 px layout near 340 px, so 14 px text reads as 8 px.
- **Goal:** Text in a chart keeps about its true size on a phone.
- **Changes:** The width rules in `render/src/main.rs:31-33` and `src/table.rs`, and the widths in the prompt (`values.yaml:180-183`). Keep the pixel target of 2,048, which gives a scale of about 5.4. The plan's 2x gives 760 px, and the README asks for 1,200 to 2,000 px.
- **Done when:** every golden has a layout of 380 px or less, or a named reason; the smallest text is 12 px at a display width of 340 px; tables wrap or drop to rows; one image has a phone and a desktop screenshot in the pull request.
- **Depends on:** 21. **Parallel with:** tracks B to D. **Size:** medium.
- **Live change:** yes. Ship it apart from 21, so that a revert is simple. **Gated:** none.

#### 23. Add the chat bridge for inline HTML figures
- **Problem:** An HTML figure inside a chat reply must take the host's ground and text colours. Production has no file for this. The prototype is `tokens/out/survey/t3-bridge.css`.
- **Goal:** An agent copies one small file, and its figure follows the host theme.
- **Changes:** The generated bridge file, one inline-graphic page in the kit, and one section in `docs/visuals.md`. This bridge is separate from `discord-bridge`.
- **Done when:** the page passes at 360 and 728 px on a light and a dark host fixture; the data hues have 3:1 on both grounds; the page sets no background; the guide names the file.
- **Depends on:** HOME-2599, HOME-2600, 06. **Parallel with:** 07 to 22. **Size:** small.
- **Live change:** guide text for agents only. **Gated:** none.

### Track F: three add-on files

These pieces are large, and most pages do not need them. Each gets its own file, such as `house-3-story.js`. That name does not match the version pattern at `artifacts/lint.go:21`, so it can ship after the freeze.

#### 24. Add the unit plot as a kit add-on
- **Problem:** The compact grid (D20) works from a list, and the page grows with that list. A page on this host cannot load the rest from a file.
- **Goal:** A page shows one square for each item, with the hold and the thread.
- **Changes:** Port `drawUnits` and `initUnits` (`pieces.js:612-747`), Nudge and Thread from `motion.js`, block 9 of `survey.css`, `LIBS` and the brief.
- **Done when:** the grid keeps its height with 2,000 and 20,000 items; hold works by touch, mouse and keys; a list over the agreed limit gets a clear lint fault; no style rule searches the whole page.
- **Depends on:** 19. **Parallel with:** 25, 26. **Size:** medium.
- **Live change:** a new file name and one new part in the brief. **Gated:** none.

#### 25. Add the sheet as a kit add-on
- **Problem:** A long record does not fit in an open row. The prototype sheet has one height and no address.
- **Goal:** A row grows into a sheet and closes back into the row (D18).
- **Changes:** Port `sheet.js` (278 lines) and `sheet.css` (71), block 6 of `survey.css`, `LIBS` and the brief.
- **Done when:** focus stays in the sheet and returns to the row; Escape closes it; its height follows its content; the end state equals the page before; without script the row opens in place.
- **Depends on:** 19. **Parallel with:** 24, 26. **Size:** medium.
- **Live change:** as 24. **Gated:** none.

#### 26. Add the story as a kit add-on
- **Problem:** No template tells a result step by step.
- **Goal:** A figure stays in place while short paragraphs change it.
- **Changes:** Port `story.js` (271 lines) and `story.css` (75), block 5 of `survey.css`, `LIBS` and the brief.
- **Done when:** the page is a plain document in print, without script and in a low window; a fast scroll gives each mark one move; each number in the text agrees with the table.
- **Depends on:** 19. **Parallel with:** 24, 25. **Size:** medium.
- **Live change:** as 24. **Gated:** none.

## 3. Dependencies

An arrow means "must land before". Kit first:

```mermaid
flowchart LR
  p1[P1 tokens, 02, 03] --> k05[05 text report]
  k05 --> k06[06 line and columns]
  k05 --> k08[08 explainer]
  k05 --> k09[09 decision]
  k06 --> k07[07 bars and tables]
  k09 --> k10[10 console]
  k06 --> k11[11 data states]
  k10 --> k11
  k07 --> k12[12 Quiet]
  k10 --> k12
  k08 --> k13[13 Plotted]
  k11 --> k13
  k12 --> k13
  k08 --> k14[14 brief]
  k07 --> k14
  k10 --> k14
```

Then delivery, the gate and the switch:

```mermaid
flowchart LR
  d01[01 upload Job] --> d04[04 service, off]
  c03[03 page checks] --> g16[16 gate service]
  k05[05 text report] --> g15[15 lint]
  g15 --> g17[17 put uses gate]
  g16 --> g17
  g16 --> g16b[16b process for each check]
  d04 --> g18[18 deploy and block]
  g16b --> g18
  g17 --> g18
  kit[13 and 14] --> f19[19 freeze house-3]
  d01 --> f19
  g15 --> f19
  f19 --> t20[20 Bosun tools]
  g18 --> t20
  f19 --> add[24, 25, 26]
```

20 also needs HOME-2675, HOME-2678 and HOME-2681. 21, 22 and 23 stand outside both graphs: 21 needs only the tokens, 22 needs 21, and 23 needs the tokens, the guide and 06.

After the tokens, the longest path has eight steps: 03, 05, 06, 07, 12, 13, 19 and 20.

## 4. What exists and what the prototype lacks

### Reuse

| Need | Path |
| --- | --- |
| A browser in CI, with fonts and CSP on | `projects/jomcgi-site/check/browser.mjs:17-53` |
| A page check with axe, console and CSP errors | `projects/jomcgi-site/check/browser.mjs:83-200` |
| A browser test rule | `projects/jomcgi-site/web/BUILD:191-207` |
| A browser check in the cluster | `projects/jomcgi-site/chart/values.yaml:76-104` |
| A pod for untrusted pages (gVisor) | `03a9ee777b^:projects/factory/chart/templates/discord-browser.yaml` |
| A pod with no egress | `projects/bosun/chart/templates/render.yaml:20-21` |
| Service and upload Job | `03a9ee777b^:projects/factory/chart/templates/discord-artifacts.yaml` |
| Access to an MCP server from a turn | `projects/factory/discord/mcp_servers.go:33-54` |
| Frozen versions and hashes | `projects/factory/discord/libs/sri_test.py:28-67` |
| Bucket keys and quotas | `projects/factory/buckets/resources/discord.yaml:9,20,31`, `projects/home-cluster/platform/garage/resources/garage_init.py:86-123` |
| Signed links for people outside a server | `projects/factory/discord/artifacts/share.go` |

### Gaps in `showcase-src/`

- **Tests:** The checks are one Puppeteer script outside CI. No piece has a test of its own.
- **Accessibility:** The checks cover contrast, targets and keys. `HOOKS.md` reports no test with a screen reader. A square of the unit plot is 6 or 7 px on a phone.
- **Size:** All nine source files are 242 kB, or about 74 kB with gzip. Nothing is minified. For comparison, the five libraries of `house-2` are 6.9 MB before compression.
- **Fonts:** They come from `@latest` as `data:` URLs. Three families need 207 KiB.
- **Browsers:** Every check ran in headless Chromium. Safari, Firefox and a real phone have no test. The CSS uses nesting, `:has()`, `light-dark()` and `linear()`.
- **CSP:** I found no `eval`, `fetch` or storage in the scripts. The artifact CSP allows inline style. The site CSP does not, so check `pieces.js:653`, which sets a `style` value, before phase 3.
- **Leftovers:** ten directions, a simulated live host, the Lively level and the greys from before HOME-2602.

## 5. Open questions

### a. Design answers

The design lead answered these on 2026-12-25. Each is a routine design choice inside Joe's decisions.

1. **`house-3` loads no outside library.** Flow and Chart replace Mermaid and Vega, and the kit carries the few glyphs that it needs. A page loses 6.9 MB. A form that the kit lacks needs a new piece, not a library.
2. **The unit plot, the sheet and the story are add-on files** (24 to 26). They do not delay the first real page.
3. **When the gate is down, `put` stores nothing** and says "try again". A page that was not checked reaches no reader.
4. **A `house-2` page cannot be put again after the switch.** The refusal names the new template. Published pages stay until phase 5.
5. **A list in a page has 2,000 items at most**, with one sentence that gives the total. The page can fetch nothing, so "the rest from a file" cannot work.
6. **A page shows one of four failure causes:** no connection, the source is down, no access, too slow.
7. **A Discord image has a layout of 380 px and a width of 2,048 pixels.** The scale is about 5.4. The "2x" of the plan gave too few pixels for a desktop.
8. **Screenshot goldens come in phase 3.** In phase 2 each kit pull request shows its screenshots at 390 px, light and dark, and the design lead reads them.
9. **A page keeps its versions from phase 4**, with Roam (D8). In phase 2 a put replaces the file, as today.

### b. Decided by Joe: the tools of Bosun

**Bosun gets its artifact tools back in all servers at once.** Joe decided this on 2026-12-25 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2611#comment-38113)). The other choices were Joe's own server first, a page as a fenced block with no tools, and no Bosun pages in phase 2.

The servers share one atespace today, and the model names the server in the call (`artifacts/artifacts.go:69-77`). The service cannot check it, so text in one server could write a page into another. A new check comes first (HOME-2675): the service takes the Discord server of a write from the turn, from a value that the model cannot choose.

**The place of a turn is in its signed token.** Joe decided this on 2026-12-25 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2675#comment-38128)). For `bosun-artifacts`, the bridge adds a second audience to the actor JWT of a turn, and it names the server and the channel. The service takes both from the verified token, and the tools lose both arguments. The other choice was an atespace for each server.

The rule of HOME-1936 gives the MCP servers of a pool only to the server that an atespace is named for. Its text in `projects/bosun/ARCHITECTURE.md` changes for `bosun-artifacts` only, and one new invariant records the binding. `personal-mcp` keeps its rule, and the statement of `HOME-1936-1` does not change.

Rulings of the design lead:

- A token names one place: a folder and a channel. With HOME-2678 a private place also names its server.
- The bridge signs the folder of a server only for a channel that each member of that server can read at the start of the turn. It signs `private` only for a channel that it knows to be closed to some member. For a channel that it does not know, and with no gateway session, a turn gets no token for the tools.
- The model keeps one choice. With `private: true`, a call works in `private/` of the channel of the token. From a channel that each member can read, it can only add a file there: `list`, `delete` and a `put` at a path in use are refused.
- A share block with a bare path means the folder of its turn.
- Each server gets a storage limit before a turn gets the tools (HOME-2678): one for its open folder and one for its private folder. So the key of a private file names its server, `private/<server>/<channel>/<path>`. The service counts with a listing at each `put` and keeps no count between calls.

The service change and the bridge change landed through #10979 on 2026-12-25, with the invariant `HOME-2675-1`.

An independent security review read both on 2026-12-25. Its verdict was "land" for both, with nine findings ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2675#comment-38161)). Eight got a repair on #10979. The ninth is a gate for entry 20 (HOME-2681): a turn recalled memories of each channel of its server, so text of a channel that some members cannot read could reach a page for all members.

Joe decided on 2026-12-25: "Filter the recall" ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2681#comment-38344)). A turn in a channel that every member can read recalls only memories of such channels. A turn in a private place keeps the whole bank of its server. A turn with no place recalls only its own channel. This replaces the decision of 2026-11-26 for those turns, and it also closes the same path in a chat answer. The change is #11003 with the invariant `HOME-2681-1`. It is live since 2026-12-26. Its independent security review gave "land", with one finding that Joe decides before entry 20 (HOME-2719): the bridge does not know which member has a role, so a channel that a role opens to each member counts as private, and a turn there recalls the whole bank of its server. The choices are: a turn in a private place recalls its own channel and the open channels (the first choice of the delivery owner); the rule stays, and the documents name its limit; or the bridge learns the roles of the members.

A second review read the repairs. Its verdict was "land", with one finding that must be closed before entry 20 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2675#comment-38167)). The bridge signed `private` also for a channel that it did not know. So a turn in an open channel that started with no gateway session could list, replace and delete the private files of that channel. The repair is a third pull request, #10983, with the invariant `HOME-2675-2`. HOME-2675 stays open until it lands.

The storage limits (#10987, HOME-2678) and the tools in the command (#10988, HOME-2683) follow #10983 in that order, because the first changes the fields of a place. Each gets its own independent security review.

`HOME-2535-1` can stay true, because it forbids Claude Code's built-in tools. If the builder must change its text or a live test, Joe approves that head.

### c. Not verified

- If an MCP image result passes the egress gateway and reaches the model in a `claude --print` turn. The first real turn at the activation is the test (20).
- If the keys `bosun-artifacts-s3` and `bosun-libs-s3` still hold working values.
- The memory and time of one gate call under gVisor. The site check peaks at 1.0 to 1.5 GiB. The gate ends itself when its first check takes more than 60 seconds.
- The limit of the model client for one tool result. The console page of the template has 35 kB.
- The answer of the real store at its quota, and its listing with a limit of 1.
- If copy to the clipboard works in the sandboxed page, which has an opaque origin.
- If the back button and a `#` address work for a sheet in that sandbox.
- The host variables of the chat bridge. T3 Code's tool text names most of them. No file in the repository does.
- How many published pages load `house-1` or `house-2`.

## 6. Risks that the plan does not list

| Risk | Control |
| --- | --- |
| The plan counts on a service that is off | 01 and 04 come first, and 20 waits for Joe |
| Text in one Discord server makes Bosun write a page for another, or fills the bucket of all servers | The place of a call comes from the signed token of its turn (HOME-2675). Each server has its own storage limits (HOME-2678) |
| Each kit release restarts `discord-bridge`, because they share an image | Freeze once (19) and group the add-ons |
| The upload Job skips a changed file of equal size | 01 compares content |
| `house-3` in `LIBS` breaks the newest-house test before the template changes | Both change in 19. The kit stays outside `LIBS` before that |
| The frozen copy and the kit source drift apart | The copy never changes. A kit change ships as `house-4` or an add-on |
| A model page attacks the browser of the gate | gVisor, no egress, no token, a new context and a time limit (16, 18) |
| The gate and the edge use different CSP text | A test compares both (16) |
| A repair loop uses the whole budget of a turn | A maximum of three puts for each page, and the 2 USD cap in `direct_ate_turn.go:33` |
| A strict lint refuses a good page | Each fault names its rule. Count refusals by rule in the first week |
| A put with a fault removes a good live page | 17 checks first, so the old page stays |
| Two agents edit the bosun values file at the same time | 01, 04, 18, 20, 21 and 22 touch it. Land them one at a time |
| 20 turns on the route of HOME-2502 before Joe decides it | The command gets an MCP server only for a place-bound server, by test (HOME-2683) |
