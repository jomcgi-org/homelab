# Phase 3: the sites, as small pull requests

Read on 2026-12-25 from `origin/main` at `06ead15ac3`. Line numbers are from
that commit. The pull requests of this phase are S01 to S44, and five that
the work added: S04b, S20b, S20c, S27b and S27c. A number with P2 in front, such as
P2-19, is a pull request of [phase 2](04-phase-2-pull-requests.md).

A research pass cut this list from the code and from the open pull requests.
It ran no build, no test and no live site. The design lead then added S32,
S33 and the rulings of section 6. Phase 3 is the P3 row of
[the plan](03-unified-architecture-plan.md).

## 1. Today

Short paths: `web/` is `projects/jomcgi-site/web/`. `friends/` and `corpus/` are
in `projects/grimoire/web/`. "Literals" counts the lines that match
`git grep -cEi '#[0-9a-f]{3,8}\b'`.

| Surface | Path | Framework | Colours come from | Tests | In flight |
| --- | --- | --- | --- | --- | --- |
| `jomcgi.dev` | `web/` | React, Vite prerender, Astryx 0.7.17 canary | Hand file `src/palette.css`, 69 literals | `contrast.test.tsx`, `a11y.test.tsx`, budget, CSP browser tests | #10824, #10769, #10480 |
| `factory.jomcgi.dev` | `projects/factory-landing/web/` | React, Astryx 0.7.11 | Hand file `src/palette.css`, 13 | `App.test.tsx`, `csp.test.tsx`; no contrast test | #10480 |
| Grimoire friends | `friends/` | React, Astryx 0.7.11 | `src/theme/sheetTheme.ts`, 22, compiled by hand to `sheet.css` and `sheet.js`, 112 each | `rules.test.ts`, unit tests, a fixture preview | #10480 |
| Grimoire corpus | `corpus/` | Svelte | `technical-drawing.css`, 47, and three older files, 43 | Unit tests only | #10480 |
| Grimoire join page | `projects/grimoire/api/grimoire/join_landing.py:140-155` | Python string | Hand copy, 2 long lines | `join_landing_test.py` | None |
| Runbook pages | `projects/home-cluster/platform/grafana/resources/runbooks/server.py:179-207` | Python string in a ConfigMap | Hand copy, 2 long lines | Checks and actions; none for the look | None |
| Hindsight viewer | `projects/factory/discord/hindsightview/` | Go templates and a script | `static/app.css:2-33`, 18 | Go tests; none for the look | None |
| Notes viewer | `projects/factory/discord/notesview/` | Go templates | `static/notes.css`, 16 | Go tests | Not deployed |
| Broker login page | `projects/factory/broker/grant/manager.go:571-612` | Go string | None, no style | Go tests | None |
| Revert review page | `projects/factory/connector/cmd/connector/runbook.go:52` | Go template | None, no style | Go tests | No link to it |
| Alert graphs | `projects/factory/alert-relay/graph.go:138-177` | Go bitmap | RGBA values in code | Go tests | A P2 row with no P2 pull request |

1. **Astryx is an external npm library.** The repository has no shared React
   package. Three apps use Astryx, in two versions.
2. **No site page loads `house-1` or `house-2`.** Only the Bosun artifact pages
   do. Each server page has its own style text.
3. **The generated palette has no reader.** `tokens/survey/astryx-palette.css`
   exists, but no `BUILD` target gives it out
   (`projects/shared/design-system/BUILD`).
4. **The generated palette breaks two exceptions.** It defines `--home-glass`
   and `--dial-bug`. Loaded today, the glass of the home page turns light in the
   dark theme.
5. **One name fails the site's contrast test.** I ran the 310 checks of
   `contrast.test.tsx:255` (`PAIRS`) on the generated values. Only `--factory-stopped`
   fails, in the light theme: 2.95 on the muted fill and 2.99 on the home
   housing. The floor is 3. Today's palette has no failure.
6. **Blue separates two states on `/factory`.** "In review" is solid blue and
   "Shipped" is solid ink (`src/factory/page.css:378-396`). The new palette has
   no colour for a state, so both marks would become equal. The marks must
   change first (S08a and S08).
7. **A merge does not change `jomcgi.dev`.** It changes `next.jomcgi.dev`. A
   second pull request raises the pin in
   `projects/jomcgi-site/deploy/application-prod.yaml:26`. That pin is at
   0.170.1 and the stage is at 0.275.13.
8. **The Grimoire corpus is off.** Its route flag is false
   (`projects/home-cluster/platform/edge/chart/values.yaml:203`), and its
   workload is disabled (`projects/grimoire/ARCHITECTURE.md:74`).
9. **The notes viewer has no deployment.** Commit `03a9ee777b` removed its chart
   template on 2026-12-15. The image still builds the program.
10. **The landing page reads a status source that is gone.** The same commit
    removed the chart file that its `README.md:25` names.

## 2. How the tokens and the kit reach each kind of surface

| Kind | Needs | Exists | New |
| --- | --- | --- | --- |
| React | `astryx-palette.css` for Astryx, and the CSS of the shared pieces | The palette, with the faults above | A corrected palette (S01), a list of Astryx theme pairs (S27), a React package (S05) |
| Server page | Roles and a few pieces, in the page or from its own host | `roles.css`, `kit.css` | A marked style block from the kit (S04) |
| Static site | The same as React, because `web/` is a React app that is rendered at build time | See React | Survey font files in `web/src/assets/fonts/` (S10) |

**React: use shared components that wrap the kit markup. Do not write kit class
names in an app.** The reasons:

- The rule of the owner is in `web/DESIGN.md:53-63`: use Astryx, and build a
  shared component when nothing fits.
- `kit.js` sees only the parts that are there at the start
  (`projects/shared/design-system/kit/README.md`). React adds and removes parts,
  so the component must own the behaviour. React pages do not load `kit.js`.
- `kit.css` styles `*`, `html`, `body`, `h1` and lists
  (`kit/src/pieces/base.css`). That conflicts with Astryx. A React page takes
  the roles and the named pieces only.
- The app has a class `.key` in `home.css:302` and `.state` in
  `factory/page.css:371`. A component loads its CSS only on pages that use it,
  and the pull request that adopts it deletes the old rule.

Order of choice on a React page: the Astryx component with the generated palette,
then the shared component, and nothing built by hand in a page.

**Server page: two ways.**

- **Small page (runbooks, join, login): a marked block in the source file.**
  Copy the pattern of `projects/roam/tokens.mjs`: a script writes the block and a
  test fails when it differs. The runbook page must open when storage is down.
  The join page has a strict CSP with a nonce (`join_landing.py:363-368`). So
  neither loads a file from another host. This differs from the P3 row of the
  plan, which says `house-3` (question a1).
- **Hindsight viewer: a block, like the other server pages.** Its style file
  takes the tokens and the pieces of the kit by a marked block (ruling of
  2026-12-26, section 8e). Its CSP allows only its own host and no `data:` image
  (`hindsightview/server.go:24`), so its marks are files of its own host. It
  loads no `house-3` file, and its CSP does not change.

**How the delivery owner sees a new look before the merge.** S02 adds a browser
test that writes PNG files at 390 and 1360 px, light and dark. It runs on
BuildBuddy, and the PNG files are outputs of the test.
`projects/jomcgi-site/preview/preview.sh` gives the same view, but it installs
packages, so do not run it on a machine with a worn drive.

## 3. The pull requests

"Picture check" means: PNG files at 390 and 1360 px, light and dark, read by the
delivery owner, with no fault from `projects/shared/design-system/check/`.
"Revert" means: revert the commit. No pull request here touches a path under
"Joe decides" of `REVIEW.md`, so **Gated** is "none" unless an entry says more.
An entry that changes a page follows the fit of that page (section 8).

### Track A: foundations, no change of look

#### S01. Make the generated site palette safe to load
- **Problem:** The palette defines names of two exceptions. It also binds two states and three chart series to names that this phase removes.
- **Goal:** A site can load the file and keep each exception.
- **Changes:** In `tools/emit.mjs:108-160`, remove `--home-*`, `--dial-*`, `--factory-*` and `--lb-provider-*`. Add `--data-focal`, `--data-comparison`, `--data-third`; keep `--color-context`. Add a `site_palette` target, as `roam_tokens` does (`BUILD:30-34`).
- **Done when:** `drift_test` passes; a self-test fails if a `--home-` or `--dial-` name returns; no role value changes in `tokens.json`.
- **Depends on:** nothing. **Parallel with:** all of track A. **Size:** small. **Live change:** none, the file has no reader. **Gated:** none.

#### S02. Check built site pages with the shared page check
- **Problem:** The site tests do not measure text size, touch size or dead space. No test keeps pictures of the pages.
- **Goal:** CI measures each main page and shows its pictures.
- **Changes:** Add `web/house-browser.mjs` and a target beside `home_browser_test` (`web/BUILD:192-207`). Use `checkUrl`, a new entry of the check library for a page that its caller serves, with the fixtures of `projects/factory-storyboard/fixtures`. Store today's faults in a list that can only shrink (`web/house-faults.json`). Add 1360 px to `preview-shots.mjs:23-26`.
- **Done when:** the test fails on a planted 11 px label; a fault that is fixed but still listed fails; four PNG files exist for each page; the present page tests still pass.
- **Depends on:** nothing (P2-03 is on `main`). **Parallel with:** S01, S03. **Size:** medium. **Live change:** none. **Gated:** none. **Collides with:** #10944 changes `check/`, so rebase if its interface moves.

#### S03. Check that the Grimoire theme output equals its source
- **Problem:** `friends/src/theme/sheet.css` and `sheet.js` are compiled by hand. No CI check compares them with `sheetTheme.ts`.
- **Goal:** A theme edit without a new compile fails in CI.
- **Changes:** A test target in `friends/BUILD` that runs the pinned Astryx CLI into a temporary folder and compares the files (`package.json`, script `theme`).
- **Done when:** the test passes with no change to the three files, or the pull request shows the drift that it repairs; one changed hex in the source fails it.
- **Depends on:** nothing. **Parallel with:** all. **Size:** small. **Live change:** none. **Gated:** none.

#### S04. Write small style blocks for server pages from the kit
- **Problem:** Four server pages need a few pieces, not the whole kit. Hand copies are how the five old copies began.
- **Goal:** One script writes a named set of pieces into a marked block, and a test finds drift.
- **Changes:** `kit/build.mjs` gives a function for a set of pieces. A block can ask for `base.css`, and never for `fonts.css`. Add `kit/blocks.mjs`. It has no list of readers (ruling 7 of section 6a): the begin marker of a block names its pieces, and a Bazel test in the package of each reader compares the block with a fresh build. The kit holds one fixture.
- **Done when:** the fixture block equals a fresh build; a changed byte fails; a block has no element rule and no URL to another host; `kit.css` does not change.
- **Depends on:** P2-15 (#10943) and P2-16 (#10944), which edit the same `BUILD` and `build.mjs`. **Parallel with:** S01 to S03. **Size:** medium. **Live change:** none. **Gated:** none.

#### S04b. Keep the mark images out of a block that reads none
- **Problem:** Each block with a name holds the eight `data:` images of the marks of the kit, 1,729 bytes. The join page of S22 has a security test that allows no `url(` in the page.
- **Goal:** A block holds the marks only when one of its pieces reads a mark.
- **Changes:** `kit/blocks.mjs` leaves the eight declarations out when no rule of the block reads a mark. It keeps all eight or none. The size of a mark stays, and a mark that a piece declares comes with the piece.
- **Done when:** a block that reads a mark equals the block of S04 byte for byte; a block of `base button callout` has no `url(` and no `http:`; the README says so.
- **Depends on:** S04. **Size:** small. **Live change:** none. **Gated:** none. The tracker has it as HOME-2668.

#### S05. Add the shared React package with State and Foot
- **Problem:** React pages have no shared place for a piece that Astryx lacks. Each page then builds its own state mark.
- **Goal:** One package gives State and Foot with the markup of the kit.
- **Changes:** New `projects/shared/design-system/react/` with components, the piece CSS from S04, tests and a workspace entry in `pnpm-workspace.yaml`. No app uses it yet.
- **Done when:** the React output equals the plain markup of the kit README; a browser test shows both bindings with equal pictures; no inline `style`; each state word of the kit has its own mark.
- **Depends on:** S04. **Parallel with:** S01 to S03. **Size:** medium. **Live change:** none. **Gated:** none. **Collides with:** #10480 and #10410 in `pnpm-lock.yaml`. The tracker has it as HOME-2676.

#### S06. Add Callout and the data states in React
- **Problem:** Empty, loading, stale and failed parts look different on each page. `kit.js` cannot serve them in React.
- **Goal:** One component shows each data state with its reason and a retry.
- **Changes:** `Callout` and `Part` in the package, with the attributes `data-part`, `data-load`, `data-at` and `data-cause` of the kit README.
- **Done when:** a test covers each load state; a retry button is 44 px high; the age changes with a fixed test clock; both bindings have equal pictures.
- **Depends on:** S05, HOME-2677. **Parallel with:** S07, S08. **Size:** medium. **Live change:** none. **Gated:** none.
- **Tracker:** HOME-2736. A builder started on 2026-12-26. It changes no source of the kit.
- **Built, not landed:** one commit on the branch `t3/react-callout-part`. `Callout` takes a tone, a title and one paragraph. `Part` gives a chapter or a figure the states of the kit: it takes the name of the part, the load state, a cause, a reason, a time and a retry. A test compares the kit and React in 12 states: the markup is the same except for the hidden table of a kit chart and the name of the button, and the pictures are equal in each pixel at 390 and 1360 px, light and dark. Hosted tests of the design system: 16 of 16 pass. The style of the package grows from 59,608 to 69,228 bytes.
- **Decision of the delivery owner:** the `part` piece brings the kit names `key` and `timeline`, and four Factory files of the site use these names for their own elements. The builder proposed to narrow `kit-classes.test.tsx`. The test stays as it is, and the two site classes get names of their own (ruling 14). The reason: the kit rules for these names apply inside a part, and a Factory page will use `Part`. The builder renames them on top of #11028 and gives the chart of a `Part` the answers of a `Figure`. S06 lands after #11028.
- **Ready to land after #11028:** two commits on the head of #11028. Commit 1 is the rename: `key` is `issue-key` and `timeline` is `issue-timeline`, with 12 rules before and after for the history and 1 for the key, and tests that changed only in the name that they select. Commit 2 has the two parts, and a test gives one chart in a `Part` and in a `Figure` the same 14 steps of a mouse, a finger and the keys. The style of the package grows from 62,914 to 72,809 bytes. Hosted tests of the site and of the design system: 64 of 64 pass.
- **Landed:** #11036 merged at 11:03 UTC on 2026-12-26, as two commits on `main`. At 11:12 UTC the application of next.jomcgi.dev had chart 0.434.0, Synced and Healthy. The change shows on no page: no page uses `Callout` or `Part` of the package yet.

#### S07. Add Compare in React and finish the catalog
- **Problem:** The plan names Compare as a shared component. No page shows all pieces in both bindings.
- **Goal:** One catalog page holds each React piece beside its plain form.
- **Changes:** `Compare` in the package, and a catalog page that the browser test reads.
- **Done when:** the catalog lists each export; an export without an entry fails; Compare reads well at 390 px; the picture comparison passes.
- **Depends on:** S06. **Parallel with:** S08 to S31. **Size:** medium. **Live change:** none. **Gated:** none. No site page needs Compare today, so this can come last in the track. **Deferred (2026-12-26, a decision of the delivery owner):** the package takes a part only when a React page needs it, and none needs Compare. The test that an export without an entry fails joins S77.

#### S33. Give Astryx one house theme in the shared folder
- **Problem:** The house theme for Astryx is `sheetTheme.ts` of the Grimoire friends app. `jomcgi.dev` and the landing page have their own palette files, with the gap of HOME-2663.
- **Goal:** Each Astryx app compiles one theme source.
- **Changes:** New `projects/shared/design-system/astryx/` with the theme source that S27, S27b and S27c built, and its tests. The friends app imports it and compiles it with its own Astryx version.
- **Done when:** the three compiled theme files of the friends app have no diff; the check of S03 and the test of S27b pass from the new place; a test fails when the token source, the kit, the check or the tools import from `react/` or `astryx/`.
- **Depends on:** S27c. **Parallel with:** S05 to S07. **Size:** medium. **Live change:** none. **Gated:** none. **Collides with:** unpushed Grimoire work. HOME-2663 then has one place to repair: the site and the landing page compile the same source in a later pull request.

### Track B: jomcgi.dev

Live change for each entry of this track: `next.jomcgi.dev` at the merge, and
`jomcgi.dev` only at the next promotion. To go back, revert, or lower the pin.

#### S08a. Give the kit the states Merging and Stopped
- **Problem:** The story has five states of work: Working, In review, In merge queue, Shipped and Stopped. The kit has no word for the merge queue and none for stopped work.
- **Goal:** The kit holds nine states of work, each with its word and its mark.
- **Changes:** `merging` (the word "Merging", a junction of two ways) and `stopped` (the word "Stopped", a bar in the second ink) in the State piece. Each list of the states names nine: the kit with its README and pages, the brief for the model, the lint of the artifact service, `docs/visuals.md` and the React package. Each style block is written again.
- **Done when:** a test holds nine different marks, and that only Blocked and Failed take a colour; the lint accepts both new values and refuses an unknown one; each block equals a fresh build.
- **Depends on:** S05. **Parallel with:** S06, S20 to S30. **Size:** small. **Live change:** none. **Gated:** none. The tracker has it as HOME-2679.

#### S08. Use the shared state marks on /factory
- **Problem:** Blue is the only difference between review and shipped. An unread and a stopped issue have one mark in the grid.
- **Goal:** Each label of a state has its own shape and word, with no hue.
- **Changes:** `Status` in `web/src/factory/parts.tsx:72` returns the shared State with the word of the kit: Working reads "Running" and In merge queue reads "Merging". The addresses of the work list keep their names. In the grid, an issue that did not load takes the form of a gap. The grid keeps its squares and its two colours (`--factory-review` and `--factory-stopped`, `palette.css:47-48`) until S32 replaces it. Remove the `.factory .state` rules of `factory/page.css`: a rule with no cascade layer wins over the package. The label of a state keeps the size of the kit, 14 px and bold, also in the head of an issue, a session or a project. At desktop width the marks of a list share one left edge.
- **Done when:** the seven call sites of `Status` use one component; a grey picture separates the labels of the five states; in the grid an issue that did not load differs from a stopped one; the contrast test passes; picture check of `/factory`, one project, one issue and one session.
- **Depends on:** S02, S05, S08a. **Parallel with:** S15, S20 to S30. **Size:** medium. **Gated:** none. **Collides with:** unpushed work on the public storyboard, in other parts of the same two files. The tracker has it as HOME-2680.

#### S09. Load the Survey colours on jomcgi.dev
- **Problem:** `web/src/palette.css:15-57` is a hand copy. Its focus ring is blue.
- **Goal:** The site takes its interface colours from the token source.
- **Changes:** Add a checked copy `src/palette.generated.css` with a drift test, and import it in `mount.tsx:4`. Remove those names from `palette.css`. Teach `contrast.test.tsx:124`, `356` and `471` to read both files. Correct "Colour" in `DESIGN.md:23-36`. The two colours of the grid stay in `palette.css` until S32: if one fails a contrast pair on a Survey ground, it takes the context grey. `--color-context` has the role of a data colour in the contrast test, because the token source puts context marks on `ground` or `surface` only. A control has one focus ring, in ink: the search field of Factory draws it around its box.
- **Done when:** each colour name is declared once; all contrast pairs pass; `--home-*`, `--portrait-*`, `--dial-*` and `--hikes-effort-*` have no diff; picture check of all main pages.
- **Depends on:** S01, S02, S08. **Parallel with:** S20 to S30. **Size:** medium. **Gated:** none. The tracker has it as HOME-2685.
- **Live:** on `next.jomcgi.dev` since 2026-12-26 (#10994, site chart 0.400.0). The built style holds the focus colour of the tokens. No person has walked the pages with the Tab key yet.

#### S10. Load the Survey type and corners on jomcgi.dev
- **Problem:** The site uses Inter and corners of 3, 6 and 10 px. Its guide states two text floors (`DESIGN.md:21` and `85`).
- **Goal:** Survey type, 2 px corners and one floor of 14 px.
- **Changes:** Put the four font files in `src/assets/fonts/` and test their hashes against `projects/factory/discord/libs/sri_test.py`. Change `palette.css:1-9`, `58-62` and `96-99`, and `DESIGN.md`. Keep `--font-family-diagram` and `--font-family-home`. The title and the section head are Source Serif 4, and each other text is Source Sans 3. The bytes of a font file come only from the address that its repository rule pins. The hardware unit of the home page is a drawing: it keeps its shapes, with radius names of its own if it reads a `--radius-*` name today.
- **Done when:** no page loads Inter; each page stays under its budget; no title breaks inside a word at 390 px; the `text floor` list of S02 is shorter; picture check of all main pages.
- **Depends on:** S09. **Parallel with:** S20 to S30. **Size:** medium. **Gated:** none. The tracker has it as HOME-2694.
- **Built:** commit 1 of #10999.

#### S11. Show the data states of /factory with the shared part
- **Problem:** `NotAvailable` and `LoadNotice` (`parts.tsx:49-71`) are local forms. Neither gives the age of the data.
- **Goal:** Each part of `/factory` says what is missing, why and what to do.
- **Changes:** Replace both in `Issue.tsx`, `Overview.tsx`, `Pages.tsx` and `Work.tsx`. Delete the local forms. The notice of S35 takes the late form of the shared part.
- **Done when:** a test removes each data file and reads the reason; "Try again" keeps the reader's place; picture check of an empty, a late and a failed page.
- **Depends on:** S06, S10. **Parallel with:** S13 to S19. **Size:** medium. **Gated:** none.

#### S12. Bring the /factory charts to the chart rules
- **Replaced by S40 and S43.** The charts had a claim, direct labels and a table before this phase. What they lack is the fit: the focal colour on the mark that the claim is about, the marker, a source line, the draw and an answer to a touch.

#### S13. Give /homelab one mark for each status
- **Problem:** `homelab.css:222-247` has its own marks for five words. "Experiment" uses a dashed square with the shape of "Moving".
- **Goal:** The status marks come from the shared set.
- **Changes:** `homelab.css`, the page component and `homelab-data.ts:197-205`.
- **Done when:** five words have five shapes in a grey picture; the word stays beside each mark; picture check of `/homelab`.
- **Depends on:** S05, S10, answer a2. **Parallel with:** S11, S12, S14 to S19. **Size:** small. **Gated:** none.

#### S14. Show the leaderboard with three hues or fewer
- **Problem:** Eight provider hues (`palette.css:32-39`) are over the cap of three. A reader cannot tell them apart by colour alone.
- **Goal:** The chart shows one claim, with names on the marks.
- **Changes:** `leaderboard-charts.tsx`, `leaderboard-content.tsx`, `leaderboard-selector.tsx`, `leaderboard.css:293-314`. Delete all eight `--lb-provider-*` names.
- **Done when:** no `--lb-provider-` name is left; each point has a direct label or a table row; the sort and the filters still pass `leaderboard_browser_test`; picture check.
- **Depends on:** S10, answer a3. **Parallel with:** S11 to S13, S15 to S19. **Size:** medium. If the diff passes 600 lines, ship the charts first and the selector second. **Gated:** none.

#### S15. Show clear hours on /stars with one ramp
- **Problem:** Low, middle and high use teal, amber and red (`palette.css:40-42`). The guide says that order comes from lightness.
- **Goal:** One hue from light to dark shows the order.
- **Changes:** `tools/emit.mjs` writes a three-step ramp of the focal hue into a second small generated file, and only the site takes a copy. `stars.css` reads it for the three marks. The map fills its cells from those marks, so the cells follow the ramp. The base map, its layers and the map code do not change.
- **Done when:** the three steps differ in lightness in both themes; each step has its word or number; `stars_browser_test` passes; picture check of `/stars`.
- **Depends on:** S01, S02 and the merge or close of #10824. **Parallel with:** all of track B. **Size:** small. **Gated:** none. The tracker has it as HOME-2774. **Built:** #11071, a draft since 21:08 UTC on 2026-12-26, two commits. The steps are `#f54c5a`, `#c30a32` and `#80001d` by day and `#c53e55`, `#f86d7e` and `#ffb8bc` by night. On a grey screen (L*) they have 57, 41 and 26, and 47, 64 and 81. Before, the three levels had 37, 38 and 34, and 86, 89 and 76. The lowest contrast of a step on a ground is 3.10:1. The second commit names the file in the rule for sequential quantities of `docs/visuals.md`. Not verified: the cells over the real base map, which needs a look on next.jomcgi.dev after the rollout.

#### S16. Redraw the engineering diagrams to the diagram rules
- **Problem:** Boxes have ink outlines (`diagrams/diagrams.css:45` and `108`). Labels use 12 px capitals (lines 58 and 149).
- **Goal:** Ink marks the path that matters, and labels are plain words at 14 px.
- **Changes:** `diagrams.css` and `parts.tsx` in `web/src/diagrams/`. Change one of the 11 diagrams only if a label no longer fits.
- **Done when:** no `uppercase` in the folder; each label fits its box at 390 px; the diagram font stack is the same or each layout is measured again; picture check of `/engineering`.
- **Depends on:** S10. **Parallel with:** S11 to S15, S17 to S19. **Size:** medium. **Gated:** none.

#### S17. Raise the text of the blog figures to the floor
- **Problem:** Figure labels are 11 px. Memory tiers use the good and warning colours as data (`blog-content.mjs:46-48`).
- **Goal:** Figures keep the Haynes register, with text at the floor and no status colour as data.
- **Changes:** `docs/posts/figures/figlib.py:108` and `230`, `build_figures.py:75-77`, the SVG file, `docs/posts/README.md` and the map in `blog-content.mjs:36-52`.
- **Done when:** no `font-size="11"` in `docs/posts`; the generated SVG equals a fresh run; tiers use at most three data hues or ink with patterns; picture check of the three posts.
- **Depends on:** S10, answer a4. **Parallel with:** S11 to S16, S18, S19. **Size:** medium. **Gated:** none.

#### S18. Raise the small text of the homelab walkthrough post
- **Problem:** `homelab-walkthrough.css` has more than 25 rules with small text, down to 9.5 px (line 506). Three rules use capitals (246, 386, 999).
- **Goal:** A phone reader can read each label of the post.
- **Changes:** That CSS file, and `blog-homelab-walkthrough-page.tsx` where a label no longer fits.
- **Done when:** no text under 14 px, and no chart tick under 12 px; no capitals; the step control works by touch and mouse; picture check of the post at three steps.
- **Depends on:** S10. **Parallel with:** S11 to S17, S19. **Size:** medium. **Gated:** none.
- **Built:** commit 4 of #10999. The service map keeps its full size and scrolls in its frame, and a new browser test opens each state of the post at three widths.

#### S19. Raise the small text of the home page
- **Problem:** `home.css` has seven rules under 14 px. The exception for the hardware unit covers its colours, not its text size.
- **Goal:** The home page meets the text floor and keeps its unit.
- **Changes:** `home.css` only.
- **Done when:** no text under 14 px; the `--home-*` lines have no diff; `home_browser_test` passes; picture check of `/`.
- **Depends on:** S10. **Parallel with:** S11 to S18. **Size:** small. **Gated:** none. **Collides with:** unpushed work on "the landing page", if that means this page. The tracker has it as HOME-2695.
- **Built:** commit 2 of #10999. S34 draws the page again and keeps the floor.

#### S34. Redraw the home page as a Survey sheet
- **Problem:** The hardware unit of the home page has its own colours, fonts and shapes, and it no longer fits the other pages. Joe chose a redraw that keeps the interactions (decision 4 of section 6b).
- **Goal:** The home page is the title sheet of the site in the Survey look. It keeps the readout, the press, the clock, the portrait and the scheme switch.
- **Changes:** `home-page.tsx`, `home.css`, `home-data.ts` and their tests. `palette.css` loses the `--home-*` names and gets the times and curves of the kit, with a test that compares them. `docs/visuals.md` loses the exception, and the shared token tools lose its line.
- **Done when:** no `--home-*` name is left; no text under 14 px, and each control takes a tap in 44 px on a phone; the title block answers a row in the frame of the input, with a mouse and with keys; a finger that scrolls shows no ink; picture check of `/` at 320, 390 and 1360 px in both schemes; Joe has judged the page on `next.jomcgi.dev`.
- **Depends on:** S19. **Parallel with:** S11 to S18. **Size:** medium. **Gated:** `jomcgi.dev` gets it only after Joe's look on `next.jomcgi.dev`. It can land before the second promotion, because that promotion also waits for Joe (decision 8 of section 6b). The tracker has it as HOME-2699.
- **Built:** commit 3 of #10999, with names of the site for its six motion tokens (ruling 17 of section 6a).

#### S32. Make the issue grid of /factory the unit plot
- **Problem:** The story opens with one square for each of 1,367 issues. On a phone the grid is about 1,000 px high, and it grows with its list. Joe chose a bounded grid that answers a touch (D20).
- **Goal:** The grid has a greatest height. A square answers a press with its issue, and a held issue shows its linked issues.
- **Changes:** A React form of the unit plot in the shared package, after the contract "Unit plot" of the prototype (`showcase-src/HOOKS.md`), and its use in `web/src/factory/`. P2-24 ports the plain form later, to the same contract. The four counts become the key of the plot. Delete the square code of the grid in `factory/page.css` and the names `--factory-review` and `--factory-stopped`.
- **Done when:** the grid is 260 px high at most at 390 px, and 130 px at 1360 px; a square is 6 px or more; a list that does not fit scrolls from its newest end; a press holds an answer, and four things release it; the keyboard reaches each square; picture check of `/factory` with 1,367 and with 20,000 issues.
- **Depends on:** S08, S10. The thread also needs answer b3. **Parallel with:** S11 to S19. **Size:** large. Ship the bound and the hold first, and the thread second. **Gated:** none. **Collides with:** unpushed work on the public storyboard.
- **Built:** the branch `t3/design-system-react-units`, with the kit piece `units` and the React part `UnitPlot`. The delivery owner accepted it from its pictures at 390 and 1360 px. It lands with the sheet, as group D of the kit line (track G). S42 puts it into the Overview and deletes the square code of the grid. The thread from a held issue to the issues that its text names is built too: commits 5 to 7 of #11028. The page reads the keys from the public record of the held issue, with one strict pattern, a limit of length and a limit of count, so no public field is new. The plot draws the 12 nearest links and then says how many exist. Limits: the page shows the issues that a held issue names, and not the issues that name it; the thread is on the Overview only; with a mouse, a long row of link buttons scrolls sideways.
- **Live:** `next.jomcgi.dev` since 10:32 UTC on 2026-12-26, with #11028. One rollout check, at 390 px with a finger and at 1360 px with a mouse: a tap and a click hold a square, the answer has the state, the key, the title and the link, the held issue has a line and a button for its one linked issue, and the cross lets it go.

### Track C: the factory landing page

#### S20. Load the Survey tokens on the factory landing page
- **Problem:** `factory-landing/web/src/palette.css:5-24` is a hand copy with navy and amber. The page moves into Roam in phase 4 (D11).
- **Goal:** The page has house colours and keeps its layout.
- **Changes:** A copy of the generated palette with a drift test. Set the corners to 2 px and use the font names of the kit with system fonts behind them, so no font file ships. In `page.css:40-45`, remove the capitals. Give each link an underline, because ink is also the colour of a link. Change no component.
- **Done when:** no colour value is left in `src/` outside the copy; `csp.test.tsx` passes; a contrast test covers the 13 names; `App.tsx` has no diff; picture check with the test data of `App.test.tsx`.
- **Depends on:** S01. **Parallel with:** all. **Size:** small. **Gated:** none. **Live change:** colours, corners and fonts of `factory.jomcgi.dev` at the merge. Revert. **Collides with:** unpushed work on this page. `server.mjs` holds an invariant, so do not touch it.

#### S20b. Give the controls of the landing page the form of controls
- **Problem:** The Astryx reset removes the frame and the fill of a plain `button`. The four kinds of button on the page read as text, and their focus ring is the 1 px ring of the browser.
- **Goal:** Each button looks like something to press, and each link and button has the focus ring of the house.
- **Changes:** `App.tsx` uses the Astryx `Button`. A task with choices is a record that opens, with a caret. The first choice is filled in ink, and the others have a frame. The pager has framed buttons. `page.css` gets one focus rule.
- **Done when:** each button is 44 px high or more at 390 px; a test names each control; picture check; the Drift row loses the focus ring.
- **Depends on:** S20. **Size:** small. **Gated:** none. **Live change:** the controls of `factory.jomcgi.dev`. Revert. The tracker has it as HOME-2649.

#### S20c. Give each stand-alone link of the landing page a 44 px touch target
- **Problem:** At 390 px a link to an issue is 24 px high, a pull request link is 21 px and a tool link is 28 px. The page check counts a link outside running text as a control.
- **Goal:** A thumb hits each link.
- **Changes:** `page.css` gives each such link real height, at the phone width and for a coarse pointer. The text keeps its size.
- **Done when:** each link and button is 44 px high or more at 390 px with a touch screen; the wide layout does not change; picture check.
- **Depends on:** S20b. **Size:** small. **Gated:** none. **Live change:** the phone layout of `factory.jomcgi.dev`. Revert. The tracker has it as HOME-2660.

### Track D: server pages

#### S21. Move the runbook pages to Survey and fix them for a phone
- **Problem:** `server.py:179-207` is a hand copy with capitals. A long value cannot wrap, so the page scrolls sideways (`.row b`, line 194).
- **Goal:** An operator on a phone reads the check, the graph and the steps.
- **Changes:** A marked block from S04 in `runbooks/style.css`, listed in `resources/kustomization.yaml:45`. `server.py` reads it. The result of the check is Passed, Failed or Unknown: Failed has the state mark, and Unknown is a data state with its cause. The limit is a sentence, and a dashed line in the graph where the graph shows the expression of the check (76 of 108 books). The steps keep each character and each line break of their text, and a code box of this page wraps. A second commit repairs `fill`: a brace group that is no placeholder name, such as the regex count `{8}` in three `NodeDisk` books, stays as the book has it (HOME-2673).
- **Done when:** the page needs no other host; a test covers the four results (passed, failed, no sample, failed read); each of the 108 books keeps its steps text whole; a 60-character value wraps at 390 px; the ConfigMap stays under 1 MiB (129 KB of files today); picture check of eight views with no fault.
- **Depends on:** S04, answer a2. **Parallel with:** S20, S22 to S30. **Size:** medium. **Gated:** none. **Live change:** all runbook pages at the next sync. Revert. The tracker has it as HOME-2665.

#### S22. Move the Grimoire join page to Survey
- **Problem:** `join_landing.py:140-155` is a hand copy with capitals in `.brand`.
- **Goal:** The invitation page uses the house tokens and keeps its security headers.
- **Changes:** One style file `join_landing.css` beside the module: the marked block `base page hero button spec` from S04, then the rules of the page. The module reads it at import, and it refuses a style that holds `</style`, `<!--`, `url(`, `@import` or `http`. The head is the Hero with the status line as its lede, the facts are a Spec list, and the sign-in link and the two buttons are Buttons. Keep the nonce, the policy, the script, each id and all text.
- **Done when:** `join_landing_test.py` passes with no change to a security test, and its one test of ids and wording changes only by class attributes and wrappers; the CSP has no diff; the block has no mark; the buttons and the two foot links are 44 px high; after the block the file has no colour, no font name, no capitals and no size under 0.875rem; picture check of five views at four states.
- **Depends on:** S04 and S04b. **Parallel with:** S21, S23 to S30. **Size:** small. **Gated:** none. **Live change:** the invitation page. Revert. No unpushed branch changes the join page (read 2026-12-25). The tracker has it as HOME-2669.

#### S23. Style the broker login page
- **Problem:** The page is plain HTML (`manager.go:571-612`). It joins status, detail and account in one line with dots.
- **Goal:** An operator sees the login state, the link and the code clearly on a phone.
- **Changes:** The markup and a marked block in `loginPage`. Keep each request, header and element id.
- **Done when:** the Go tests pass; the script has no diff in its requests; the code has 1.5rem text and can be selected; picture check of the idle, pending and failed states.
- **Depends on:** S04. **Parallel with:** all of track D. **Size:** small. **Gated:** none. **Live change:** one operator page. Revert. The folder holds credential code, so keep the diff inside `loginPage`.

#### S24. Load the Survey tokens in the Hindsight viewer
- **Replaced:** the fit of the memory viewer (section 8e) has this work as S66.

#### S25. Use house-3 pieces in the Hindsight viewer
- **Replaced:** the fit of the memory viewer (section 8e) has this work as S67 to S76. The viewer loads no `house-3` file.

#### S26. Draw the alert graphs with house values
- **Problem:** `graph.go:138-177` has its own colours, four series hues, no title and no unit. The guide lists it under P2, but no pull request of phase 2 covers it.
- **Goal:** An alert image in Discord says what it shows and uses house hues.
- **Changes:** A copy of `tokens.flat.json` in the folder of the service, with a drift test, and `graph.go`. The generator gets no new output. A rule gives the title and the unit in two new annotations, `graph_title` and `graph_unit`. Both are optional, and this pull request changes no rule file. Keep the white ground, which is an exception.
- **Done when:** no colour value is typed in `graph.go`; the series of the alert has the focal hue and its last value; with more than three series, each other series is in the context grey and one key row gives their count; the image has a title, and a unit when the rule gives one; text is readable at 380 px; four golden images are in the pull request.
- **Depends on:** none. **Parallel with:** all. **Size:** medium. **Gated:** none. **Live change:** new alert images only. Revert.

### Track E: Grimoire

#### S27. Move the Grimoire friends theme to Survey
- **Problem:** `sheetTheme.ts:34-55` types 22 colour pairs by hand. Its heading serif and square corners are not Survey.
- **Goal:** The app takes Survey from the token source.
- **Changes:** A new output of `tools/emit.mjs` with `[light, dark]` pairs for `defineTheme`. `sheetTheme.ts` imports it and sets the fonts and 2 px corners. Compile the three theme files again.
- **Done when:** no hex in `sheetTheme.ts`; S03 passes; `rules.test.ts` passes; System, Light and Dark still work; picture check with the fixture preview of the lobby, a session, a character sheet and the search.
- **Depends on:** S01, S03. **Parallel with:** S20 to S26, S29. **Size:** medium. **Gated:** none. **Live change:** all of `grimoire.jomcgi.dev`. Revert. **Collides with:** unpushed Grimoire work.

#### S27b. Leave no Astryx default colour in the friends theme
- **Problem:** After S27 the compiled theme has 22 colours of the house and 87 defaults of Astryx: blue for information, blue rings, and greys with no blue in them. Its small text is 13 px.
- **Goal:** A colour that the app can show comes from a house role, and no text is under 14 px.
- **Changes:** More pairs in the theme output of `tools/emit.mjs`, expressions for layers and rings in `sheetTheme.ts`, and a test on the compiled theme with a recorded list of the names that stay with Astryx (ruling 8 of section 6a).
- **Done when:** the test fails for a colour that is no house value and is not on the list; no font size token is under 0.875rem; picture check of the views of S27 and of each changed group; the Drift row loses the blue and the 13 px text.
- **Depends on:** S27. **Size:** medium. **Gated:** none. **Live change:** all of `grimoire.jomcgi.dev`. Revert. The tracker has it as HOME-2662.

#### S27c. Give each button of the friends app the form of a control
- **Problem:** After S27b a secondary button is a faint fill with no edge, and a ghost button with words looks like text. A loading skeleton pulses 2.7 times each second at a quarter of its strength.
- **Goal:** A reader sees what can be pressed, and a loading place stands still.
- **Changes:** Component rules in `sheetTheme.ts`: a frame of 1 px inside a secondary and a destructive button (2 px on hover), a line under the words of a ghost button, and a skeleton at full strength with no animation. A check on the compiled theme for these forms.
- **Done when:** no box of the app changes its size or place; each button kind differs between rest, hover, press and focus; the check fails when a form is lost; the Drift row loses the words about plain buttons.
- **Depends on:** S27b. **Size:** small. **Gated:** none. **Live change:** all of `grimoire.jomcgi.dev`. Revert. The tracker has it as HOME-2664.
- **Built:** #10964, with the work of S27b and of this entry as two joined commits, one for each entry, on `main` of 2026-12-26. The tree of its head equals the tree of the five commits of the builders, whose checks passed. It merged at 07:10 UTC on 2026-12-26. CI published chart 0.200.0 of the campaign app at 07:18 UTC, and Argo CD shows it synced and healthy since 07:22 UTC. #10960 had the commits of S27b and is closed for it. Two files needed a merge by hand: one row of the Drift table, and the BUILD file of the kit, where `main` got a target at the same place. The token emitter writes the committed token files again on the new head.

#### S28. Use the shared state marks in a Grimoire session
- **Problem:** `Session.tsx:256-260` uses an Astryx `StatusDot`. The dot has one shape, and only its colour and the word beside it change.
- **Goal:** Each connection state has its own shape beside its word.
- **Changes:** `friends/src/screens/session/Session.tsx` with State or Part from the package.
- **Done when:** the state is clear in a grey picture; screen reader text does not change; the session tests pass; picture check of a session on a phone.
- **Depends on:** S06, S27. **Parallel with:** all others. **Size:** small. **Gated:** none. **Live change:** one mark in a session. Revert.

#### S29. Load the Survey tokens in the Grimoire corpus
- **Problem:** `technical-drawing.css:18-191` holds the old palette, with the dark values twice. Its names `--ink`, `--line` and `--band` have other values in the kit.
- **Goal:** The old names read house roles, so no component changes.
- **Changes:** Replace the colour blocks with a marked roles block and a short alias list. Set the theme colours in `index.html:11-20` and `SchemePreference.svelte`. Remove the Google Fonts links. No new layout.
- **Done when:** no hex in the first 200 lines outside the block; no request to another host for a font; the unit tests pass; picture check with fixture data.
- **Depends on:** S04, answer a5. **Parallel with:** all others. **Size:** medium. **Gated:** none. **Live change:** none, the corpus is off.

#### S30. Remove the unused style files of the Grimoire corpus
- **Problem:** `design-system.css`, `shared/tokens.css` and `contract.css` hold older palettes. They load on each corpus page.
- **Goal:** The corpus has one source of colours.
- **Changes:** Move each used rule into the sheet file, then delete the three files and their imports in `src/routes/+layout.svelte:2-3`, `src/routes/public/+layout.svelte:3` and `src/lib/global.css:10`.
- **Done when:** the build has no missing import; pictures before and after are equal, or each difference is named; a search finds no reader of the deleted names.
- **Depends on:** S29. **Parallel with:** all others. **Size:** medium, mostly deletions. **Gated:** none. **Live change:** none, the corpus is off.

### Track F: close the phase

#### S31. List each old colour copy that is left, with its reader
- **Problem:** Phase 5 removes the old copies. It needs to know which files still have a reader.
- **Goal:** CI fails when a new hand copy appears.
- **Changes:** A test in `projects/shared/design-system/` with a list of the files that may hold colour values. Each entry names its reader and the reason. Correct old comments that name `projects/design-system`.
- **Done when:** the Drift table of `docs/visuals.md:189-206` has no P3 row, except one with a named decision; a new hex in a listed app fails; each entry has a reader or the word "none".
- **Depends on:** S08 to S30 and S32. **Size:** small. **Live change:** none. **Gated:** none.

The pull request that completes a surface also removes its Drift row
(`docs/visuals.md:180`): S09 with S10 and S19, S08 with S11 and S12, S16, S17
with S18, S20, S21, S23, S25, S26, and the last of S22, S27 and S30. #10937 edits this file too.

### Track G: the fit of the Factory pages

Section 8 has the fit. Live change for each site entry: as in track B.
The tracker has S35a as HOME-2705, S35b as HOME-2706, S36 as HOME-2498, S37
as HOME-1710 and HOME-1941, S38 as HOME-2707, S39 as HOME-2708, S32 as
HOME-2709, S40 to S43 as HOME-2710 to HOME-2713, S44 as HOME-2714, S45 as
HOME-2726, S46 as HOME-2727 and S47 as HOME-2728.

**The kit line.** The open changes of the kit are one line in four
groups, and a group stands on the group before it:

| Group | Holds | Pull request |
| --- | --- | --- |
| A | Each piece gives its own look (HOME-2677) | #10965, commit 1 |
| B | The draws of a Plotted page (HOME-2657) and the marker (P2-13b) | #10965, commits 2 and 3 |
| C | The gaps of the kit and the React parts of a story page (S38) | #11026, commit 3 |
| D | The sheet (S39), the unit plot (S32) and the gaps of S47 | #11026, commits 4 to 6 |

#10965 merged at 04:56 UTC on 2026-12-26. Groups C and D are #11026, on
`main` after the site batch (#10999, merged at 05:41 UTC). It has seven
commits. Each kit commit stands with its React commit, so that the pull
request can share a round of the merge queue with the switch of the story
source. Its first two commits are of the site: the rename of the class
names `prose` and `stack` (S45), and a limit of 15 seconds for a unit test
(ruling 18 of section 6a). Its last commit repairs one test of the unit
plot. The first run of the checks failed in that test, which waited for a
scroll event until its limit of 120 seconds: at the oldest end of the grid
the step of the test changes nothing, and no event comes. Why the grid
stood there in that run is not proven. #11026 merged at 06:44 UTC on
2026-12-26. CI published its charts at 06:52 UTC, and Argo CD had the
applications synced and healthy at 06:57 UTC. `next.jomcgi.dev` serves the
new build of the site since 07:01 UTC.

Each group changes the marked style block of the login page of the broker,
of the join page of Grimoire and of the runbook pages. A landing publishes
a new chart for each service whose image holds the kit. #10965 published
five: Bosun, the factory, the two Grimoire web apps and the site. So the
pods of Bosun, of the factory broker and of the Grimoire campaign app start
again, and the site deploys again. The application of the Grimoire corpus
has no workload, so nothing starts there. #11026 did the same. Group A changed
no picture of the three pages in 456 pairs. The marker of group B adds
rules for a marked phrase only, and none of the three pages has one.

**The site batch.** #10999 is live on `next.jomcgi.dev` since 05:57 UTC on
2026-12-26, with chart 0.405.3. The stylesheet of the site has the three
font faces of Survey and no Inter, and each font file answers with the size
of its committed file. The page that the server sends for `/` has the rows
and the plate of the title sheet. The stylesheets of the home page and of
the walkthrough post have no font size under 14 px. `jomcgi.dev` has the
old home page: it gets the new one with a promotion, after Joe judged it.

**The fit chain.** S40, S41 and S42 are built. They stand in one order on
the kit line: Work, then Metrics, then the Overview, with the head
`a84b3989f1` of the branch `t3/site-fit-overview`. Hosted tests of the site
and of the design system on that head: 62 of 62 pass. The 18 commits of
the three builders become nine, three for each page. They are #11027.
It stands on `main` since the kit line landed, and it takes a round of the
merge queue alone. S09, S10, S19, S34, S18 and S45 are on `main`. The branch
`t3/site-fit-base` is not used any more.

**Two failed checks, and what they showed.** The checks of #11027 and of
#11028 failed at 07:05 UTC on 2026-12-26, each in one case of a browser
test. Both cases had passed before, and each passed only by its speed.

- The sheet test presses the up arrow one time more than the list has rows
  above. The page leaves that key to the browser, the browser scrolls a
  line with an animation, and the case read the scroll place while the page
  moved (`242 !== 243`). The case now waits until the page is at rest. No
  assertion changed.
- Enter on a held square opened the sheet, and the sheet put the focus on
  its back control. The keypress of the same key press then pressed that
  control, so the sheet closed at once. The case passed when it read the
  address before the sheet closed. This fault is in the unit plot of
  #11026, and the Overview of #11027 is its first user. #11027 has the
  repair as its commit 8: Enter in the plot cancels the key press. The test
  of the package fails when a keypress comes after Enter, and the case of
  the site fails when the press that opens the sheet presses the back
  control.

The two small phone repairs of #11027 are one commit now, so it stays at
nine. Its head is `7a2b659b8e`, on `main` of 07:18 UTC.

**The fit is on `main` and on `next.jomcgi.dev`.** #11027 merged at
08:19 UTC on 2026-12-26, in its second merge run. The first merge run
failed in one case of the unit plot, `pictures of the plot, 390 px, light`:
a press after a picture of the whole page held no square. That case is the
same on `main`, and it had passed in the check 15 minutes before. I read
the log and queued the pull request again with no change. CI published
chart 0.424.0 of the site at 08:23 UTC. Argo CD synced `jomcgi-site-dev`
from 08:28 to 08:35 UTC, and `next.jomcgi.dev` serves the new build since
08:29 UTC. The built script holds the four new texts of the fit, and no
longer the old sentence about a pull request that the factory opened. A
headless browser loaded `/factory`, `/factory/work` and `/factory/metrics`
at 390 px and 1360 px in light, and at 390 px in dark: status 200, one
`h1`, no page error, no text under 12 px, no sideways overflow, 3 figures
on the Overview and 7 on Metrics. Not verified: a real phone, Safari and
Firefox. `jomcgi.dev` keeps the old pages until promotion 2, which waits
for Joe's look. Seen during the deploy: the page read at 08:28:51 UTC named
a script that gave status 404 at 08:29:15 UTC, and the page read at
08:29:24 UTC named new scripts that loaded.

**Joe's first look, and another thread on the same pages.** Joe wrote in
another thread at 11:08 UTC on 2026-12-26: "Liking the update on
next.jomcgi.dev/factory!". That is a first reaction. It is not the OK for
promotion 2: Joe gave it in another thread, and asked there for more
changes of these pages
([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2748#comment-38856)).
That thread marks the Factory eras on the Overview and on Metrics
(HOME-2749, #11044), and it adds the masked token use of T3 sessions to
the public story (HOME-2750, #11042). So promotion 2 waits for Joe's OK
and for these two pull requests. A trial merge of #11044 with #11040 and
with #11043 is clean. This thread sent that thread one note with these
facts, and it changes nothing of its pull requests. #11044 merged at
12:00 UTC, and `next.jomcgi.dev` has it since 12:14 UTC (site chart
0.437.1). #11042 merged at 12:42 UTC.

**Two tests that fail when the executors are busy (HOME-2752).** Between
11:31 and 12:04 UTC many runs used the executors, and three checks failed
in one browser test each. Two are tests of this work, and neither pull
request touches its failed test. In the check of #11043, the case `the page
keeps its height with each answer, 390 px` of the package found the figure
20.3 px lower after the first peek than at its first measure: the helper
waits for the fonts when the page is still empty, so the first measure can
use a fallback font. In the check of #11046, the home page test found four
of the five parts that arrive: it reads the running animations in the
callback of a paint observer, and the animation of the title has no delay
and does not fill forwards. A builder showed both causes in hosted runs
with a planted delay, and the same runs pass with the repair (#11049, two
commits, tests only). The helper now loads
each font that the style of the page names, and the home page test records
the animations of each frame until the page is at rest. The check of the
first row of the home page had a third race of this kind, and the repair
covers it. No expected value, retry or time limit changes. The second
attempt of each failed check passed. The first check of #11049 passed at
13:12 UTC, and it merged at 13:31 UTC. It has only tests, so CI published
no chart. The third test is
one of Grimoire, and the thread that works on the speed of the checks
repairs it (#11045); it got one note with these two cases.

**Seen on next.** The project page says "1,142 of 1,512 issues shipped" in
its hero and "964 of 1,512 issues have merged since 14 Nov 2026" over its
burn-up. The two counts follow different rules. The Overview says so under
its grid, and the project page does not. The repair is that sentence under
the burn-up, from the same text in code. The Work page starts with the
notice about the charts, and it has no chart. Both are on the list of
HOME-2729. A builder repaired that list on 2026-12-26, on the branch
`t3/site-factory-faults` (three commits, hosted tests 47 of 47), as
seven points: a chart notice shows on no Work page and on no project page;
the notice stands at the end of a page, so nothing above the content
arrives late; the waiting form of an address has the frame of its own
page; the arrow of a closing row; two colour names with no user; the
project page says what its two counts mean; the up arrow at the first row
of Work does not scroll the page. A waiting page shows a key only in the
form of an issue key, and the name of a project only when the code has it.
Each other address waits with the word of its kind. Pull request: #11057,
merged at 17:54 UTC on 2026-12-26 and live on `next.jomcgi.dev` with site
chart 0.453.3 since 18:12 UTC. A measure of each frame of a load at 390 px
found that the head of a page keeps its place when the data arrives. One
move was left, and it is older than this change: each address got the first
HTML of the Overview, so the head of Work, of a project and of an issue
moved one time when the script started. HOME-2769 repairs it: each kind of
address has a shell of its own, and a `200` rule gives an address the shell
of its kind and keeps the address. With the fixture, the first heading of
Work, of a project and of an issue has one place in the first HTML, after
the script started and with data. Pull request: #11066. Its check passed, and
it is in the merge queue since 19:21 UTC on 2026-12-26. Two more repairs
are built on the branch `t3/site-first-paint`, on its head. The build writes
the name of the theme on the `html` element of each page, so a page has the
colours of its scheme before its script starts (HOME-2771). The head of a
session stands before the list of its turns, so its title has one place in
the first HTML, after the script started and with data (HOME-2772). The
delivery owner read both commits and their pictures, and took one wait out
of a browser test of the stars page: it waited for the name of the theme as
its sign of the script. Their pull request opens after #11066 landed. On a
phone, the list of the turns now stands between the title and the
transcript. A builder makes it one row that the reader moves sideways, on
a branch on the head of those two commits (HOME-2775, started on
2026-12-26). A comment of the generated palette file still names the
two removed colours: a small debt of the kit.

**Three more cases that passed by their speed.** The check of #11028 failed
at 07:58 UTC in two cases: `a line to a square out of view ends at the edge
of the view` of the package, and `a held issue reads its record once, and
shows the issues that it names` of the site. The third is the case of the
merge run above. The builder of the unit plot found each cause and showed
it with a local script. My reading was right for one case of the three.

- **A fault of the unit plot.** A press in the 80 ms after a scroll of the
  grid answers nothing, because the tap of a finger can only stop a scroll.
  The rule also took the click of a mouse. The grid scrolls to its newest
  end when it opens, and a busy page gives the event of that scroll late.
  Then a click on a square stayed a peek, and the answer went away with the
  mouse on its way to a button. A person can meet this on a slow page. The
  fault is on `main` since #11027. The rule is now for a finger and a pen
  only. A new case clicks in the event of a scroll and fails with the old
  rule.
- **A fault of a test.** After the Home key the page scrolls smoothly until
  the answer is in the window. Two cases of the site read a place at the
  start of that scroll and pressed another square. They now wait until the
  whole answer is in the window.
- **A fault of a test.** For a picture of the full page the browser changes
  the size of the window for a moment. The mouse is then out of the page,
  the peek ends, and the grid is built again. A press could land beside
  the grid. The window now has the height of the picture, and the picture
  is a clip.

No assertion is gone or weaker, no case has a retry, and no limit is
higher. The three repairs are the ninth commit of #11028. The builder also
saw one fault and did not change it: at 1360 px a click while the page
moves to the answer can stop the move, and the answer then stays 2 to 47 px
under the window. Its cause is not known (HOME-2729).

**What the current data shows.** The fill of the GitHub source ended at
08:20 UTC on 2026-12-26 (P15 of the story source). The Overview says
"1,129 of 1,501 issues shipped", with data to 26 December. Two things show
now. Issues that one pull request closes have the same title, because the
title of the pull request is the only text of a session issue. And the pace
charts count 2 merged issues for the week of 14 December: the count is
right by its rule and tells a wrong story (S64).

**The answers and the thread.** S43 and the thread of S32 are built, as
#11028: nine commits. Commits 1 to 4 give each chart of a Factory page an
answer and move Metrics to the parts of the package. Commits 5 to 7 are
the thread. Commit 8 gives a page one answer for its charts and its unit
plot: the unit plot takes its turn in the module that has the answer of
the charts, by the rules of `scrub.js`. Commit 9 has the three repairs
above. Two independent reviews read #11028 after its checks pass, one for
the package and the kit and one for the site. It lands alone in a round of
the merge queue. Its landing changes three pieces of the kit, so CI
publishes the charts of the kit readers one more time. Entry 19 of phase 2
(the kit as `house-3`) starts after it, because both change the kit.

The head of #11028 is `38c40aa9db` since 09:09 UTC on 2026-12-26, on `main`
at `5195a42f3d`. The delivery owner replayed the nine commits of the builder
and the three repair commits onto `main` with no conflict. The pull request
stays at nine commits: the fix for one answer and its test of the site are
one commit, and the three repairs are one commit. The change is the same as
before the join: the patch id of the whole diff is equal, and the tree is
the tree of the plain replay. Hosted tests of the site and of the design
system before the replay: 63 of 63 pass.

The check of that head ended green at 09:34 UTC. Two independent reviews
then read it, and both say that it can land: no blocking fault, three
faults to repair soon and fifteen smaller points. A drag on a chart that is
taken back in one frame can leave a held square that the page no longer
counts as held. A cancelled slide of a finger on the unit plot holds a
square that the reader did not choose. A press of a mouse stops the move to
the answer, and nothing starts it again: this is the probable cause of the
fault at 1360 px. The repairs are S65. #11028 went into the merge queue
alone at 09:53 UTC and merged at 10:22 UTC. `next.jomcgi.dev` had it at
10:32 UTC (S43 and S32 have the check).

#### S35. Say the age of the Factory data
- **Problem:** The data ended with factory v1. The pages show a snapshot time that is new each cycle, and they say "in progress now" and "Running now" for states that v1 left.
- **Goal:** A reader knows to which day the data goes, on `jomcgi.dev` too.
- **Changes:** Two pull requests. (a) The publisher writes one sentence with the date into `story.notice` when its newest event is older than 48 hours. The site of today shows that notice on each page, so `jomcgi.dev` gets it with no promotion. (b) The site shows "Data to D" in place of the snapshot time, on a phone too. On late data, each sentence has the date in the place of "now".
- **Done when:** with a clock of the test, fresh data has no notice and late data has one on each page; no sentence says "now" on late data; the notice holds a date and no word of an issue.
- **Depends on:** S10 for (b). **Size:** two small. Part (a) is #11016. **Gated:** none. The publisher is a publication boundary, so an independent review reads (a).
- **Live:** part (a) since 2026-12-26. The story of the mirror, of `next.jomcgi.dev` and of `jomcgi.dev` holds the notice "The newest work in this data is from 12 December 2026. Newer work of the factory is not published here yet." No person has seen it in a browser yet. Part (b) is in S41.

#### S36. Make the public story current again
- **Problem:** The story reads the delivery of factory v1, which stopped on 13 December. Since 15 December sessions deliver the work (fact 7 of section 8c), and no source of the story has it. The reader of the publisher has one connection, and factory v2 is in another database (HOME-2498).
- **Goal:** The story shows the work of today within an hour.
- **Changes:** [The story source](06-factory-story-source.md) has the design and its pull requests P01 to P18: repairs of the publisher first, then the issues that a session delivered, which the publisher reads from the public API of GitHub (decision 10 of section 6b), and later a small projection in the v2 database with its own read-only login and the join with the history of v1.
- **Done when:** the newest event of the story is less than one hour old while work lands; an issue that one source withholds is absent, whatever another source holds, with a test for each source; an issue of the Security project and a row of another project never get to the bucket, with a test for each; the public schema gets the origin of an issue and no other new kind of data; an independent security review has read each pull request.
- **Depends on:** nothing in this phase. **Size:** large, 18 pull requests. The first six make the story current. **Gated:** a change to the statement of an invariant of the storyboard. The design has none.

#### S37. Turn on the issue index and the token measures of the story
- **Problem:** The first visit reads each issue file, 1,367 in the capture of 23 December. Three token charts of Metrics are empty. Both wait for a flag of the publisher (HOME-1377, HOME-1941).
- **Goal:** One file gives the list of the issues, and the token charts have data.
- **Changes:** Both values of the publisher in one pull request. The site chart of `jomcgi.dev` knows both fields since the first promotion (0.275.13). The README of the site gets a rollback rule: a chart below 0.275.13 cannot read a story with these fields, so the flags go off before such a rollback. S44 ends that rule. The pull request lands after S35a, and never together with a promotion.
- **Done when:** `verify-rollout.mjs` passes after the next copy; the first load of `/factory` asks for no issue file; the three token charts show data on `jomcgi.dev` and on `next.jomcgi.dev`.
- **Depends on:** the first promotion, which is done, and S35a. **Size:** small. **Gated:** none.
- **Live:** since 2026-12-26 04:21 UTC (#11020, publisher chart 0.263.0). Its independent security review gave "land". The story of the mirror, of `next.jomcgi.dev` and of `jomcgi.dev` holds an index of 1,367 issues with the keys of the manifest, and the three token series have 587, 4 and 2 points. A cycle of the publisher takes 57 to 96 s, up from 37 s. Not done: the run of `verify-rollout.mjs`, and the look in a browser. A note of the review: a model with one measured run shows which model built that one issue. The routing of the models is in the public repository already.

#### S38. Give React the parts of a story page
- **Problem:** The React package has State and Foot only. A story page needs the hero, the figure with its claim and source line, the key numbers and the section head of the kit, and the Plotted level.
- **Goal:** A React page builds a story from shared parts, with the markup of the kit.
- **Changes:** `Hero`, `Figure`, `Mark`, `Stats` and `Section` in the package. The level `data-motion` on the root of a React page, with the times of the kit, and one hook that starts the draw of a figure once, when 35% of it is in the window.
- **Done when:** the React output equals the plain markup of the kit; both bindings have equal pictures; a figure draws once, and with less motion nothing moves; no inline style.
- **Depends on:** S05, HOME-2677, HOME-2657 and P2-13b. Until those land, the work stands on the base branch `t3/design-system-kit-next`, which joins the open pull requests of the kit and never merges. **Parallel with:** S39, S32. **Size:** medium. **Live change:** none. **Gated:** none.
- **Built:** the kit branch `t3/design-system-kit-story-gaps` and the React branch `t3/design-system-react-story`. More than the entry asked: `Page`, `Grid` and the roll of a count, and `Figure` takes a chart of the caller into the frame of the kit. The kit gets the link look of the stats, the figure and the page, and three block names for charts. A scroll no longer ends a draw.

#### S39. Give React the sheet with an address
- **Problem:** A row of Work opens a new page. The sheet of the prototype (D18) is plain script that moves elements, and it has no address.
- **Goal:** An issue opens as a sheet over the page of the reader, and Back closes it.
- **Changes:** Two parts. The kit gets the piece `sheet`, CSS only, and a row with an address (rulings 11 and 12 of section 6a). The package gets `Rows`, `Row` and `Sheet`, after the contract "Sheet" of the prototype (`showcase-src/HOOKS.md`): the two poses, the moves of 240 ms and 200 ms, the drag on a phone, the focus and the keys. New is the address: the router of the caller opens and closes the sheet.
- **Done when:** Back closes the sheet and the list keeps its place; the address of the sheet, opened from another site, gives the page of the issue; the focus goes back to the row; Escape and a drag of 30% of the window close it; with less motion each change is a cut.
- **Depends on:** S05, and the base branch of S38. **Parallel with:** S38, S32. **Size:** medium. **Live change:** none. **Gated:** none.
- **Built:** the branch `t3/design-system-react-sheet`, which stands on the React branch of S38. Rulings of the delivery owner, 2026-12-26: a script sets a custom property only when its name starts with `--sheet-`; Previous and Next stay, with a close guard of one second; the row with an address is a piece of its own (`row-link`), so a block with rows and no link does not hold it; a link in the prose of the sheet body gets its look from the sheet piece.

#### S40. Tell Metrics in three chapters
- **Problem:** Seven charts of equal weight stand in one column, with ink bars. Joe chose three chapters (decision 7 of section 6b).
- **Goal:** A reader gets one claim for the page and one for each of Speed, Cost and Quality.
- **Changes:** The Metrics page in `web/src/factory/` on the parts of S38: the hero with the marker and three key numbers, the three chapters, "How we count" and the foot. In `DashboardChart.tsx`, `DashboardPlot.tsx` and `BurnUpPlot.tsx`: the mark of the claim takes `--data-focal` and each other mark the context grey, a lead figure is 230 px high, and a rate over the weeks is a line.
- **Done when:** each chapter has one lead figure and one calculated line of comment; the three measures of the last 7 days stand in their chapters; a chart draws once; no chart has more than three hues; picture check of Metrics, which also joins the page check.
- **Depends on:** S10, S38. **Parallel with:** S41. **Size:** medium. **Gated:** none.
- **Built:** the branch `t3/site-fit-metrics`. The delivery owner accepted the page from its pictures with old and with fresh data. Choices of the builder that hold: the claim of the page is each merge since the first week; a claim about a week takes the last week that has ended, and the open week is hollow; a line that stays in the upper half has a scale from 50%, and its axis says so. The page has one `all: revert-layer` rule, because a rule of the site with no layer wins over the kit (S46). Its work found five gaps of the React parts (S47). In the fit chain Metrics stands on Work. Its builder also fitted the plot of a project page to a phone: 230 px high, only the dates that have room, and a thousands separator.

#### S41. Make Work a console with the issue sheet
- **Problem:** A row is 112 px high on a phone, and it opens a new page.
- **Goal:** A reader finds an issue in the form of the console that Joe approved, and opens it without a loss of place.
- **Changes:** `Work.tsx`, `Issue.tsx`, the rows of `parts.tsx` and the router of `factory-page.tsx`. The page takes the form of `showcase-src/content/real-work.html` (ruling 13 of section 6a): the head with the count of the work in progress, the state tabs with their counts, the filter bar, the readout line and the rows of the kit. A link to an issue inside Factory opens the sheet of S39 with the content of the issue page, and the arrows go to the next issue of the list. The sheet has the route of the states of the issue, with the time in each state from its timeline.
- **Done when:** a row has the three lines of the kit row at 390 px, with a tap box of 44 px; Back closes the sheet at the same row; a reload of the address gives the page of the issue; the route agrees with the timeline; the Quiet level, with no draw; picture check of Work with a sheet open, which also joins the page check.
- **Depends on:** S10, S39. **Parallel with:** S40. **Size:** medium. **Gated:** none.
- **Built:** the branch `t3/site-fit-work`. The delivery owner accepted the page and its sheet from 50 pictures as a base. The tabs of the shell are 44 px high on a phone now, so their 16 entries left the list of known faults. Done before it lands: a row that opens a sheet has the right chevron, from the package, and on late data the first screen gives the date of the data once. Open, in S47: the steps of a route with a time, a row without a state and the space above the content of a sheet move to the package.

#### S42. Tell the Overview as a story
- **Problem:** The Overview has a plain title, three numbers of equal weight and no word on how an issue gets from a brief to a merge.
- **Goal:** A visitor reads the claim, sees its proof and follows one real issue.
- **Changes:** The hero with the marker and the two counts, the unit plot of S32 as the proof, a figure "The way of one issue" from the timeline of the newest shipped issue, one roomy chart of merges for each week, the rows and the foot. The project page gets the same hero and its burn-up as a roomy figure.
- **Done when:** the first screen at 390 px has the claim and the start of the plot; the way of the issue agrees with its timeline; each row and each square opens the sheet of S39; picture check of the Overview and of a project.
- **Depends on:** S32, S38, S39. **Size:** medium. **Gated:** none.
- **Built:** the branch `t3/site-fit-overview`. The delivery owner accepted both pages from 60 pictures as a base. Choices of the builder that hold: the way of an issue shows its real steps on a scale of time; the loader reads up to 8 shipped issues to find one with enough steps; a row of links to Work stands under the plot, because a key entry has no address. Each repair is done in the fit chain: the numbers of the hero roll; a week that is not complete is a hollow column, as on Metrics; the way of one issue shows an issue with three steps or more, or the section is absent; a link of the trail has a tap box of 44 px. Both pages use the parts of the package and hold no copy of them. The sentence on a merge says "a pull request that closes it", because the story will also count session work.

#### S43. Let a Factory chart answer
- **Problem:** No Metrics chart answers a touch, a pointer or a key.
- **Goal:** A reader gets the value of each mark, as on a kit page.
- **Changes:** The contract Scrub of the kit README for the Astryx charts of the site: a peek with a mouse, a hold with a tap or a key, a release with Escape or a press outside, and one answer for each page.
- **Done when:** touch, mouse and keys give the numbers of the table of each chart; a press ends a draw and then gets its answer; the plot has a name for assistive technology.
- **Depends on:** S40. **Size:** medium. **Gated:** none.
- **Built:** commits 1 to 4 of #11028. The package has the answer of a chart (`react/src/answers.ts` and `answer.ts`): a chart in a `Figure` answers when its marks name their row of its table, and the app calls nothing. The columns, the bins, the lines, the plot of a project and the way of an issue answer with the texts of their table. A week without a measurement answers "no data". The card of Astryx on the plot of a project is gone. Limits that the builder named: the comment line of Metrics has the size of the kit now, 17 px, and the heights of that page differ by 2 to 26 px from before.
- **Landed:** #11028 merged at 10:22 UTC on 2026-12-26, as nine commits.
- **Live:** `next.jomcgi.dev` had it at 10:32 UTC, with chart 0.433.2. `jomcgi.dev` stays at 0.275.13. One rollout check, at 390 px with a finger and at 1360 px with a mouse: the way of one issue marks its step and its row of the table; the columns of the pace and a histogram of Metrics show a box with their number; the plot of a project shows the hair, a ring on each line and a box with the date and the two numbers, in the window at 390 px. Each answer goes when the pointer leaves or a tap lands outside. No page had a script error. Not checked: Safari, Firefox, a real phone and a screen reader.

#### S44. Keep the last good story when a reader rejects new data
- **Problem:** The site rejects a story with a field that its build does not know, and `/factory` and `/factory/metrics` then say "Story not available.". The copy job of the site checks only the manifest against the schema of its build, and the publisher does not check its objects against the public schema. So a new field can blank a site that runs an older chart.
- **Goal:** A story that a reader cannot read never replaces a good one.
- **Changes:** The publisher checks each object against the public schema before its first write. The copy job checks the story and the goals with the schema of its own build. On a failed check it keeps the Factory snapshot that it has, says so in its log and its exit state, and still refreshes the other data.
- **Done when:** a story with an unknown field does not reach the bucket, with a test; a site build whose schema rejects the newest story keeps its last good story, with a test; the rollback rule of S37 goes.
- **Depends on:** nothing. It lands before the publisher writes a new field (P18 of the story source). **Size:** two small. **Gated:** none. The publisher is a publication boundary, so an independent review reads that part.
- **Tracker:** HOME-2714. A builder started on 2026-12-26 at 13:55 UTC, on two branches from `main`: `t3/site-keep-last-story` and `t3/story-schema-check`.
- **Built:** two pull requests, both drafts since 15:00 UTC on 2026-12-26. #11059 is the copy job part (hosted tests 48 of 48). The job reads the Factory data that the site of its own stage serves, because the mirror keeps old objects for about a day only. That adds one egress rule: the two jobs reach the site of their own stage on port 443. A table in the README of the site says what a release gets, and a test holds each row. #11060 is the publisher part (hosted tests 20 of 20): a checker of its own in the standard library, held to the reader by 40 shared cases and compared with the library of the tests on 13,786 changed fixtures. The check of each passed, and an independent security review read each first commit. Each branch then got one repair commit: the copy job got the three rules after the review (below), and the publisher check got a stricter rule for a pattern of the schema and one message for each fault of the schema file. The check of each new head passed. A second review read both repairs and said that each part can land: no finding that blocks, and six notes. Both pull requests merged at 19:27 UTC on 2026-12-26. The storyboard chart 0.316.17 is live since 19:35 UTC. The first publisher Job with the new check ran for 57 seconds and succeeded (a run took 30 seconds before), and the manifest of the public mirror has the date of that run. The site chart 0.453.17 is live on `next.jomcgi.dev` since 19:41 UTC, and its deploy Job logged that it copied 2,637 objects of the story. The notes ask for one more test case, the reason of a failed read in the log, exact sentences in the two READMEs and one more refusal of the schema file. They go into one later pull request (HOME-2764). It is built on the branch `t3/story-review-notes`, which holds the commits of both pull requests: two commits, head `e6612ace20`, hosted tests 48 of 48 and 20 of 20. The delivery owner read both. The new log line has the form of the lines of the earlier tries: the address, the try, and the status or the fault of the connection. A schema file that lacks a kind of document stops the cycle at its start. Its pull request is #11067, with the two commits replayed onto `main`. Its check passed, and it is in the merge queue since 20:00 UTC on 2026-12-26.
- **The data of today fits:** on 2026-12-26 the reader and the new checker both accept the manifest and each of the 2,632 objects that `next.jomcgi.dev` serves (one story, one goal, 1,518 issues, 1,112 sessions). So neither check stops a run at its rollout.
- **Rulings:** the Factory snapshot is one set: if one object fails the check of the copy job, the release keeps the snapshot that the site has, and Stars and Hikes still refresh. The run then ends with a failed exit state, so that a person sees it, and no alert rule changes. The publisher checks only an object that the cycle would write. A failed check writes no object and no manifest, and its log line has no value of an object. The site chart of the second promotion should have the copy job part, so that P18 can follow that promotion.
- **Rulings after the first build (2026-12-26):** a sync never fails for data that does not fit, because a failed sync stops the edge Job and the site check, and Argo CD starts it again with a new deploy. Only a refresh ends with the failed state, and it has no second try in its slot. A kept story never outlives a withdrawal: the job keeps a story only when each name of its manifest is in the new manifest too, so the withdrawal steps of the publisher stay true. A run keeps a story only while it is 23 hours old or less, because a text can change inside an object that keeps its name. With a refresh each 30 minutes, a kept story then leaves the site about 24 hours after its `generatedAt`. The image of the publisher gets no new package, because the publisher holds credentials: it gets a small checker of its own, which tests hold to the reader of the site and compare with the library of the tests.
- **Rulings after the review (2026-12-26):** when the job cannot read the manifest of the site, it copies the new set in a sync and in a refresh, so a withdrawal never waits for that read. A story that is dated more than 5 minutes after the run is not kept. A refresh that cannot read an object of a story that it can keep still fails before its deploy, and its log line about the misfit comes first. The publisher check keeps the form that refuses: one misfit stops the cycle, as a finding of the secret scan does. A withdrawal by label then waits as with each failed cycle, so the README tells an operator to lower the chart pin first. A private ticket holds the follow-up (HOME-2761): the change is built and is #11070, a draft since 20:39 UTC on 2026-12-26. Its first check passed each test and failed on the document check: the README now links `ARCHITECTURE.md`, so one exemption line was stale, and the last commit removes it. It gets an independent security review after its green check, and it stays a draft until Joe answers one question about the rule.

#### S45. Keep the class names of the site apart from the kit
- **Problem:** The Factory pages load all of `parts.css` of the React package. It has 4 class names on `main` and 83 at the head of the kit line. Three names of the site are also names of the kit: `lead`, `section-head` and `chart`. With the 83 names, each section head of the Overview gets a grey line, and no site test fails.
- **Goal:** The kit grows with no change of a site page.
- **Changes:** The three names get a prefix of the site (ruling 14 of section 6a). A new site test follows the imports of each page: a page that loads the package fails when its sheets or its markup have a class of the kit. The sheet of the leaderboard is the one exception, until that page loads the package.
- **Done when:** the pictures of ten Factory pages are equal before and after; with the 83 names no picture changes; the test fails on a new clash.
- **Depends on:** nothing. Group C of the kit line lands after it. **Size:** small. **Live change:** none. **Gated:** none.
- **Built:** the branch `t3/jomcgi-site-kit-class-names`. It lands in #10999, as commit 5. On the fixtures, 30 of 30 pictures of ten Factory pages are equal before and after. With the 83 names, 6 of 21 pictures change without the change, and none with it. The test reads the source with patterns, so it does not see a class name that a script puts together. A later look found two more names, `prose` and `stack`: the unit plot brings them with the table of the kit. The first check of the delivery owner read only two sheets. The rename is the first commit of #11026, and the class test fails without it.

#### S46. Put the own rules of the site in a cascade layer under the kit
- **Problem:** The rules of `site.css` and of the page sheets have no cascade layer, so each of them wins over a rule of the kit. A page on the React parts must undo the site rules on the elements of those parts. Metrics does this with one `all: revert-layer` rule.
- **Goal:** A part of the kit looks right in a site page, with no rule that undoes the site.
- **Changes:** The own rules of the site get a layer. The entry sheet names the order one time: the layers of Astryx, the site, the kit. Each `all: revert-layer` rule of a fitted page goes.
- **Done when:** a part of the kit has its look in a site page with no `revert-layer` rule; the pictures of each page of the page check are equal before and after; `DESIGN.md` states the order.
- **Depends on:** S40 to S42. **Size:** medium. **Gated:** none.

#### S47. Close the gaps of the React parts that Metrics found
- **Problem:** Metrics is the first page on the React parts of S38. Its builder found five gaps: the ref callback of the draw hook reads `closest` of `null` when React removes a part below Plotted or with no CSS; `Figure` has no place for a line of comment; `Section` has no focus target for a jump; the package has no strokes for a chart that the app draws; `Stats` needs two numbers or more, and its link has a tap box under 44 px.
- **Goal:** A page takes each of these from the package, and builds none by hand.
- **Changes:** Each repair in the package with a test, and in the kit piece where the markup changes. Metrics drops its helper and its own rules for them.
- **Done when:** each of the five has a test in the package; Metrics has no helper and no own rule for them; the React output equals the plain markup of the kit.
- **Depends on:** S38. The repair of the draw hook lands with S38 or before a fitted page. **Size:** medium. **Gated:** none.
- **Built, with a part open:** the package has each part, in #11026. Metrics uses the parts of the package with commit 1 of #11028. Open: the four gaps of Work stay for a later change. The repair of the draw hook exists, and its five test cases fail without it. The Overview found four more gaps, and they join this entry: the roll of a number is not exported; the unit plot prints a count with no separator; there is no `Meter` part and no place for actions in `Hero`; a row that is a plain link shows the mark of a row that opens in place. A row has one of three marks: down for a row that opens in place, right for a row that opens a sheet or a page, and none for a row with no action.

#### S64. Say why the week of 14 December counts 2 issues
- **Problem:** The pace charts of the Overview and of Metrics count 2 merged issues for the week of 14 December 2026, and "The pace" opens with that number and "The week before had 326." GitHub shows 148 merged pull requests for that week, 128 of them from sessions. 73 of the 128 referred to an issue, and 3 said that they close one. The page counts an issue of a session only when a merged pull request says that it closes the issue.
- **Goal:** A reader of the pace knows what the count of that week leaves out.
- **Changes:** A list of dated events of the pace in the site, with one entry. The claim makes no comparison with an event week, the line under it names the cause ("Factory v2 replaced the first version on 15 Dec", a fact of the root README), and the caption under the chart says that the week misses work. "How we count" on Metrics says when an issue of a session counts. Words only: no new mark in a chart and no new field of the public data.
- **Done when:** a test holds the words of both pages on a day in the week of 21 December and on a day in the week of 28 December; data with no event week gives the words of today.
- **Depends on:** S40 to S42. It keeps away from the lines of #11028. **Size:** small. **Live change:** words of two Factory pages. **Gated:** none.
- **Tracker:** HOME-2739.
- **Built:** #11032, one commit on the branch `t3/site-pace-events`. The event list is `pace-events.ts`. On the data of today the Overview says "2 issues merged in the week of 14 Dec" and "That week misses work: Factory v2 replaced the first version on 15 Dec." From the week of 28 December it says "The week before counts 2 and misses work", with the same cause. Metrics says the same and makes no comparison. Both captions end with "The week of 14 Dec misses work: most of its pull requests did not name the issue that they close". Hosted tests of the site: 47 of 47 pass. The comparison forms that a test held for a week after 14 December are held for weeks with no event in the new test file.
- **Landed:** #11032 on 2026-12-26 at 09:26 UTC. Its first check lost its runner, because the CI runner pods were replaced at about 09:03 UTC. No test failed, and the second run passed.
- **Live:** `next.jomcgi.dev` since 09:37 UTC. The scripts of `/factory` and of `/factory/metrics` hold both sentences, and a picture of the Overview at 390 px shows them under The pace.
- **Corrected by another thread:** the cause sentence came from the root README ("Factory v2 replaced the first version on 2026-12-15"). Joe said on 2026-12-26 that Factory v1 is retired, that the work since then is in T3 sessions, and that Factory v2 has no launch date (HOME-2748). #11044 of that thread replaces the event list with one transition date and the words "I retired Factory v1 on 15 Dec 2026". The old sentence was live only on `next.jomcgi.dev`. The root README still has it.

#### S65. Repair the findings of the review of the answers
- **Problem:** Two reviews of #11028 found three faults to repair soon and some smaller ones. The text of #11028 has the list.
- **Goal:** The one answer of a page holds through a cancel, a late peek and a stopped move.
- **Changes:** In the package: the answer before a drag comes back after a cancel in the same frame; a cancelled slide on the unit plot gives back the answer before it; only a finger or a pen stops the move to the answer, and a press in the part starts it again; a late peek does not take a hold; the row of links keeps its place at new data. In the site: a text that is cut at its limit gives no shorter key; the merged dot of the burn-up is over the scope dot; a test holds the series of a burn-up mark to its value; three sentences and two comments are exact. No kit source changes.
- **Done when:** each of the three faults has a test that fails before its repair; no assertion of a strict test is removed or loosened.
- **Depends on:** #11028. **Size:** small. **Live change:** the Factory pages in rare cases. **Gated:** none.
- **Tracker:** HOME-2743.
- **Built:** two commits on the branch `t3/answers-review-repairs`, by the builder of the unit plot. A drag that the browser takes gives back the answer before it, in each part, also when the cancel comes in the frame of its start. Escape ends a slide, and the lift after it holds nothing. A mouse no longer stops the move of the page to a held answer. That ends the fault at 1360 px (HOME-2729): the answer stayed 2 to 47 px under the window, and now 0 px. The builder ran the new tests against the old sources in one hosted run, and they fail there. Hosted tests: 63 of 63 pass. The delivery owner read the change: no assertion is gone or weaker. The pull request opens after S06 lands, because both change the package.
- **Accepted as limits:** the live region is in `body`, so a chart in a modal dialog would not be spoken, and no page has such a chart; the mark "12 of 40 linked" can break its line on a phone of 320 px, and its repair is in a kit source, so it waits for a later change of the kit.
- **Landed:** #11040 merged at 11:39 UTC on 2026-12-26, as two commits on `main`. Its check and its merge run passed at the first attempt. The replay onto `main` after #11036 changed one line of context in the README of the package and nothing else.
- **Live:** `next.jomcgi.dev` since 11:56 UTC, with the site chart 0.436.3. A rollout check with a mouse at 1360 px and with a finger at 390 px passed. A held square of the Overview answers inside the window. Six charts of Metrics answer inside the window, and the table of tokens by model prints its values. The burn-up of a project page shows both end labels. Not checked: Safari, Firefox, a real phone, a screen reader.

### Track H: the fit of the other pages of jomcgi.dev

Section 8d has the fit. Live change for each entry: `next.jomcgi.dev`
after the merge, and `jomcgi.dev` with promotion 3. Rulings 20 to 24 of
section 6a hold for each entry. S57, S61 and S62 have no entry: the
number S57 is not used, and `/stars` and `/hikes` are not built now.

#### S48. Check the text of /homelab against main
- **Problem:** Seven statements describe the factory and the cluster of before 15 December.
- **Goal:** Each sentence of the page is true on its review date.
- **Changes:** `homelab-data.ts` and `homelab.test.tsx`. Each static fact gets a `source` field with a path in the repository. `REVIEWED` gets the new day. No change of layout. The three-node sentence of the root README goes in the same pull request.
- **Done when:** a test fails when a directory of `projects/` is in no list; a test fails when a `source` path does not exist; no line of the table above is left; a reviewer other than the author read the page against the threat model.
- **Depends on:** nothing. **Size:** small. **Live change:** the words of `/homelab`. **Gated:** none.
- **Tracker:** HOME-2732.
- **Built:** #11029, two commits on the branch `t3/site-homelab-true`. The first is of the builder: seven corrected statements, eleven new project rows with words of the root README, a hidden `source` for each static statement, and the two tests. An independent reader then read each sentence against the code of `main`, not only against the documents, and gave `block`. Two sentences were false: a factory agent reaches the session mesh too, and the production pin of the site moves by pull request. Four more said more than the documents. The second commit cuts or narrows each, and the directory test now says what to do when it fails. The reader found the project rows and the tests right, and no detail that the page did not state before. Its notes about other documents have tickets of their own.
- **Live:** #11029 merged at 08:46 UTC on 2026-12-26. `next.jomcgi.dev` had it at 08:56 UTC, with chart 0.424.4: the page that the server sends has each of the five repaired sentences and none of the four that went, and it says "Reviewed 26 Dec 2026". A picture at 390 px shows no broken row. `jomcgi.dev` gets it with promotion 3.
- **Stays:** three sentences as Joe wrote them, which the repository does not prove: "It is planned", "The factory's is next" and "There are no open inbound ports". A pull request that adds a directory under `projects/` fails the test of the page until the page has a row, or the test names a reason.

#### S49. Let a row and a sheet hold any thing
- **Problem:** `Row` and `Sheet` take one of nine states of work and a key such as HOME-12. A model, a project or a post has neither.
- **Goal:** Each list of the site uses one row and one sheet.
- **Changes:** The optional `state` and `id`, the slot, and the fold row in the package. The kit piece and its README get the same form.
- **Done when:** the pictures of Work and its sheet do not change; a row with no state has no empty column; a fold works with no script; the React output equals the plain markup.
- **Depends on:** S39, S47. **Size:** medium. **Gated:** none.
- **Tracker:** HOME-2740. It also takes the bar of a row from S50, because both change the file of the rows.
- **Built:** three commits on the branch `t3/react-rows-any`, on top of the branch of S06. A row takes a `tag` (a mark or a word of the page in the place of the state, such as a date), a `bar` for a ranked list, and children that make it a fold. `state` and `id` are optional in a row and in a sheet. A list has only the columns that one of its rows has. The third commit is a test: each list has the same picture under the reset of Astryx that the site loads, so the rows need no repair there. Hosted tests: 92 of 92 pass with each reader of the kit, and 65 of 65 after the third commit. 44 pictures with the old and the new kit are equal.
- **Lands with S50** as one pull request, after entry 19 of phase 2 (the kit as `house-3`) and after S06. The kit changes here, so that pull request removes the test that holds the frozen copy against the kit.
- **Known:** a loading list has the height of a work row, so a list of another form changes its height when its data comes.

#### S50. Give React the flow, the table and the bar
- **Problem:** The kit has `flow`, `key`, `table` and the bars of a table. The package exports none.
- **Goal:** A React page uses each with the markup of the kit.
- **Changes:** `Flow`, `Key` and `Table` in the package, and the bar as a part of `Row` and `Table`.
- **Done when:** both bindings have equal pictures at 390 and 1360 px; `Flow` refuses an edge with no verb in its types; a table with `.stack` needs a label for each cell in its types; no inline style.
- **Depends on:** S47. **Size:** medium. **Gated:** none.
- **Tracker:** HOME-2741. The bar of a row went to S49.
- **Built:** three commits on the branch `t3/react-flow-table`: `Flow`, `Key` and `Table`, with the bars and the sort of a table in the render, so that a page has them with no script. Hosted tests: 29 of 29 pass.
- **Rulings of the design lead:** the rows of a sorted table slide to their new places in 200 ms at Quiet and at Plotted, as in the kit, and cut at Still and with less motion (`docs/visuals.md`: a control and a row answer with a short move). Under a reset that makes each `svg` a block, the bar of a cell stood under its number. The repair is `display: inline-block` in the kit piece, and no rule in an app.
- **Joined with S49:** the branch `t3/react-parts-other-pages` has the three commits of the rows, then the parts of this entry, the repair of the bar in the kit and the slide of a sorted table. The block of the package is written again with the kit command. No class of the site needed a new name, because the leaderboard does not load the package. The classes `key` and `edge` of the post parts get their new names with S54. Hosted tests: 88 of 88 pass, with each reader of the kit.
- **Landing branch:** `t3/react-parts-landing`, by the builder of this entry. Its first commit removes the test of the frozen `house-3` copy, by the rule of that test: the hash pins hold the three copies. Then come the six commits of the join. The last commit repairs the kit test of HOME-2746: with script, a look waits until each part that loads has its words, before it reads a size. A planted delay of 600 ms after the picture fails in exactly the two pieces of the failed run when the repair is absent. Hosted tests: 89 of 89 pass. The delivery owner replays the eight commits onto `main` after entry 19 of phase 2 lands.
- **Pull request:** #11043, a draft of the eight commits on `main` after entry 19 of phase 2 landed, since 11:31 UTC on 2026-12-26. Each commit has the same patch as on the landing branch. Outside the package it changes four pieces of the kit, one kit test, the files of the freeze test, and the kit block of the runbook style sheet and no other line of that file. It closes HOME-2740, HOME-2741 and HOME-2746.
- **Checks:** the first check failed in one case of `units_test` that this change does not touch (HOME-2752). The second attempt passed at 12:27 UTC. A trial merge of the head with `main` at 12:30 UTC is clean. The merge queue takes eight commits only when the entries ahead hold one commit at most. The queue was empty at 12:58 UTC, and the pull request merged at 13:14 UTC. The last of its eight commits on `main` is `6cefd07131`. Live: CI published the site chart 0.444.1 and the Bosun chart 0.213.1 at 13:19 UTC. The Bosun app was Synced and Healthy at 13:25 UTC, and the site of `next.jomcgi.dev` at 13:32 UTC. The Overview, Work and Metrics pages were read at 390 and 1360 px: the rows of Work have their phone form and their wide form, no text is under 12 px, and no page has a script error.

#### S51. Give ready HTML the draw and the answer of the package
- **Problem:** The body of a post is ready HTML from the build. A React `Figure` cannot hold it, so a post cannot draw a figure or answer a touch.
- **Goal:** One hook takes a container and starts the draw and the answer of each kit figure in it.
- **Changes:** A hook in the package, such as `useFigures(ref)`. It finds `figure.figure` and the marks with `data-mark` and `data-index`. It uses the same code as `Figure`.
- **Done when:** a page of ready HTML and the same page in React have equal pictures; each figure draws once; with less motion nothing moves; one answer is open at a time; no inline style.
- **Depends on:** S43 (#11028), S47. **Size:** medium. **Gated:** none.
- **Tracker:** HOME-2742.
- **Built:** one commit on the branch `t3/react-figures-ready`, on the head of the callout branch (S06). `useFigures` gives a container a ref. Each kit figure in it draws once and answers, with the code of `Figure`. Two choices of the builder that the design lead accepts: a kit chart with no named marks draws and does not answer, as in a `Figure`, and new HTML in the container draws again. Hosted tests: 65 of 65 pass. The pull request opens after S06 lands.
- **Pull request:** #11048, one commit, opened at 12:22 UTC on 2026-12-26. The commit stands on `main` after #11036, with an equal patch. A trial merge of its head with `main`, and with `main` plus #11043, is clean. Its first check passed at 12:32 UTC, and it merged at 12:57 UTC as `7cc2a27f1d`. CI published no chart for it: no page uses the hook yet.

#### S52. Tell /homelab as a story
- **Problem:** The page is seven lists. No sentence says why a reader should care, and three paths look like three rows of buttons.
- **Goal:** One claim, three figures, one table and one list.
- **Changes:** `homelab-page.tsx`, `homelab-data.ts`, `homelab.css` (most of its 260 lines go), a part for the marks of the stages, and the tests. Takes the work of S13. A number of the Factory story on this page is a later entry.
- **Done when:** the title and "live projects" are calculated, and a test changes the list and reads the new number; each edge has a verb; five stage words have five shapes in a grey picture; with no script the page has each word; no number of the Factory story is on the page; picture check at 390 and 1360 px.
- **Depends on:** S06 (Callout), S48, S49, S50, and S46 or the `revert-layer` rule. **Size:** medium. **Gated:** none.
- **Tracker:** HOME-2744. It starts on the joined branch of S49 and S50.
- **Rulings:** the title is calculated: "6 nodes at home", with the marker under the count, and it makes no claim about the factory. The first form said "6 nodes at home run a software factory"; the claims review found that the Factory page of the same site qualifies that claim (Factory v1 is retired, v2 has no launch date). The lede is the first sentence of the old intro, word for word, so the page says about the factory what it said before and no more; the sentence itself is Joe's choice (HOME-2734, question 7). It says nodes and not machines, because the cluster documents count three servers and three agents. The claim does not say "no open internet port" or "0 open ports": the repository proves that for the nodes and not for the home router (S48, "Stays"). No number of the Factory story is on the page in this entry, so the deploy job gets no new reader. The reach of each position is a table of two columns with whole texts. An edge has a verb only when a source of its path proves it, and "goes to" if not. The five stages have five squares with no hue: full, half, hollow, hollow with a dot and hollow with a line.
- **Built:** one commit on the branch `t3/site-homelab-story`, on the joined branch of S49 and S50. Each of the twelve edges has a verb. Eleven have a place in the repository that proves them, and the edge from a task to the agent says "goes to". Each principle stands one time: five beside the node where they work, and three under the table. Gone: two sentences of the intro, the index of four anchors, the four group heads and three labels. The four old addresses still open their sections. The page has no new sentence: the title, the two numbers and the head of the projects are calculated. Hosted tests of the site: 48 of 48 pass. Two changes followed. The first figure said its fact two times, so the sentence of the site left it. The projects stand in one group for each stage (Live 17, Moving 1, Not deployed 3): the head of a group has the mark, the word and the count, and no row repeats the stage. The branch has three commits now. An independent reader checks the verbs and the places of the principles against the code after the check is green (ruling 26). Pull request: #11051, a draft of three commits on `main` after #11043, since 13:17 UTC on 2026-12-26. The replay onto `main` kept each patch equal. Its first check passed at 13:30 UTC. The reader finished at 13:36 UTC: verdict land, with five points to repair soon. The title made an h1 of the claim about the factory. "Nothing listens openly" stood beside Cloudflare in the path of a visitor, where none of its controls is. The line under the count lost "k3s". "starts" said too much for the edge from a task to a sandboxed agent. No test held the node count to a file of the cluster. The builder repaired the five in two commits, so the branch has five: the title and the lede as ruled, that principle and "Recovery is part of the design" under the table, "3 k3s servers and 3 k3s agents", "goes to" for that edge, and the marker test also reads the source paths. A new test compares the node count with the node lists of the script that starts the nodes of the cluster, and its message says which file to change. For that test, the package of the script names the site as a reader: one block outside the folder of the site. Hosted tests pass. The first screen of a phone still has the title, the lede, both numbers and the first way on. The text of the pull request has the result of the review. The check of the five commits passed, and the pull request went into the merge queue at 15:20 UTC. It left the queue at 19:13 UTC from the first place: the run of its group lost its runner, and no test failed. The group behind it, with the same five commits, passed. It went back at 19:43 UTC, when the two entries ahead had one commit each (HOME-2654). One note of the reader is about Factory v2 and not about the page: it has a ticket of its own (HOME-2755).

#### S53. Make the blog index a list
- **Problem:** Twelve filters stand above three posts, and an unknown tag says "Nothing published yet."
- **Goal:** The three posts stand on the first phone screen.
- **Changes:** `blog-page.tsx`, `blog.css`, `blog.test.tsx`.
- **Done when:** at 390 by 844 px each of the three titles is in the window; no control is lower than 44 px, and the two `/blog` lines leave `house-faults.json`; an old `?tag=` address shows its posts; a test with 12 posts and 3 useful tags shows the filter.
- **Depends on:** S49 for the row. **Size:** small. **Gated:** none.
- **Tracker:** HOME-2745, with S54 on one branch, `t3/site-blog-fit`, because both change the same files. The builder of the leaderboard started on 2026-12-26 at 10:17 UTC, on the head of the rows branch.
- **Rulings:** a post is a `Row` of the package: its tag is the date, its title the title, and its facts the one sentence. The filter shows when at least three tags each have two posts or more, and fewer than all posts.
- **Built:** with S54, as five commits on the branch `t3/site-blog-fit`, on the rows branch of S49. Hosted tests of the site: 48 of 48 pass. The first screen of a phone has the three titles. On a wide page the summary first stood in the 13rem column of a row, far from its title, so the index is at most 44rem wide and a row keeps its phone form on each width. A limit stays: the wide form of a row starts at a fixed 760 px, and 44rem follows the font size of the browser, so at a root size of 20 px the summary goes back to the small column. The same holds for the list of `/homelab`. The repair belongs to the row of the package.
- **Pull request:** #11053, a draft of five commits on `main` after #11043, since 13:34 UTC on 2026-12-26. The replay onto `main` kept each patch equal. Its first check passed at 13:49 UTC. It merged at 17:53 UTC and is live on `next.jomcgi.dev` with site chart 0.453.3 since 18:12 UTC: the index is a list of three posts, and a post starts with its hero.

#### S54. Give a post its hero, its measure and its foot
- **Problem:** A post starts with a small date and ends with nothing. A reader from another site has no way on.
- **Goal:** Each post has the frame of a story.
- **Changes:** `blog-post.tsx`, `blog-shared.tsx`, `blog.css`, the post manifest with the key `mark`.
- **Done when:** the text is at most 68 characters wide at 1360 px; each post ends with a next post and a way on; the EmberVM post keeps its note, as a callout; the text of each post equals its markdown; Back from a section link returns to the place before it.
- **Depends on:** S06 (Callout), S38. **Size:** medium. **Gated:** none.
- **Tracker:** HOME-2745, with S53.
- **Rulings:** the key `mark` is in the front matter, and the generator refuses a part that is not in the title. The foot has the source of the post, the next older post and one way on. It has no sentence about the age of numbers: the hero has the date. The 4090 post gets no retired note now. The root README and `docs/archive.md` list `oom-inference` as retired code of the hub, removed on 2026-11-25. But one test holds the note of a post and the list of the home page to the same tags, so the note would take that post off the home page. That is a choice of Joe (HOME-2734).
- **Ruling on the known faults:** the entry renames classes of the post pages, and a line of `house-faults.json` names an element by its classes. A rename changes the class part of a line and nothing else: the page, the width, the theme, the rule and the size stay, no line is new, and the pull request gives the count of lines before and after.
- **Built:** a post has the hero, the callout and the foot of the package. The retired note has its words of before, as a title and a body. A test holds one digest for the words of each post. `house-faults.json` went from 298 to 294 lines: 30 lines changed only in a class name, and 4 lines went, because the tag links of `/blog` and of the 4090 post are now 44 px high. A new test reads the built HTML of each post body for a class with a name of the kit, because the strict test of class names does not see the build inputs of a post. What the parts of the package could not do, for a later entry: `Hero` always prints a note with the sheet letter and has no place for tags; `Callout` always needs a title; the phone margin of `Page` is 20 px and the site has 16 px; a link of two lines goes out of its row in `Foot`.

#### S55. Give the figures of the 4090 post a claim, a source and one draw
- **Problem:** Nine figures have a frame of their own, text from 10.4 px, no source line and status colours as data.
- **Goal:** They are figures of the kit.
- **Changes:** The frame `ix/Fig.svelte`, the nine figures, their data files with a `claim()` each, `blog-content.mjs`, and S17 for the Haynes figure. Ship it in two parts: first the frame, the text size and the colours, then the draw and the answer.
- **Done when:** a test calculates each claim from its data; no `/blog/125b-on-a-4090` line is left in `house-faults.json`; at most three hues, and none is a status colour; each of the nine figures has its table from the markdown; picture check.
- **Depends on:** S51 for the second part, S54. **Size:** large. **Takes over:** S17. **Gated:** none.
- **First part built:** HOME-2751, five commits on the branch `t3/site-post-figures-floor`, on the head of the blog branch. It gives the page the text floor, the touch height and the house colours, and it removes capitals that CSS makes. A chart draws its marks in an SVG that stretches and its labels are HTML, so a label is 14 px at each width. The subject of a title has the focal hue; three figures compare two named series and have the comparison hue too; each other mark is ink or the context grey. The memory marks of the first figure are ink, so one memory tier has one colour in the post. A hollow bar replaces each hatched bar. The drawing of one layer and the incident graph scroll sideways on a phone, each in a frame with a label that takes the focus. The list of house faults has 94 lines, down from 294: each of the 200 lines of this page went. The first commit holds the words of each figure, the key and both recordings, and later commits change none of them. Hosted tests: 66 of 66 pass. The design lead looked at the pictures at 390 and 1360 px, light and dark, and accepts the part. Not verified: a real phone, Safari, a screen reader. Left for the second part: the recording of the EmberVM post, and the drawing guide of the posts, which still asks for 11 px labels. The blog pull request merged at 17:53 UTC on 2026-12-26. The five commits then moved onto `main` with equal patches (head `23273e22c9`), and #11065 opened at 17:55 UTC. Its check passed, and it is in the merge queue since 18:25 UTC. Rulings of the design lead: no word of the post, a figure, a key or a recording changes, and a label that is too wide wraps; the focal hue is for the thing that the title names, a second hue only when the title compares two named series, and no third hue and no pattern; a test holds the words of each figure, and it is committed before the first change. The claim, the source line, the tables, the draw and the answer wait for Joe's choice 5 of HOME-2734 and for S51.

#### S56. Tell the walkthrough as one page
- **Problem:** The deck breaks Back and Page Down, and the post does not say that its factory is gone.
- **Goal:** One story to scroll, with the same words and the same four figures.
- **Changes:** `blog-homelab-walkthrough-page.tsx`, `homelab-walkthrough.css` and the tests. The state note can land first, alone, with no decision.
- **Done when:** each of the four old addresses opens its section; Back after a section link stays in the post; no key works outside a focused figure; the text of the post is equal before and after; at 390 px only the map scrolls sideways, in its frame; picture check of each figure in two states.
- **Depends on:** S54 and Joe. **Size:** large. **Gated:** Joe's choice (decision 3).

#### S58. Close /engineering and publish its texts as dated posts
- **Problem:** Eleven articles describe retired systems as current, with no date.
- **Goal:** Each text has its date, and one address has each system.
- **Changes:** `public: true`, tags and a state for each of the ten posts. The redirect in `web/public/_redirects`, beside `/docs`. Remove the page, its data, its CSS, its diagrams and its tests (about 1,750 lines), and its entry in `sections.ts`. Correct `edge/apply.test.mjs`, `home-built.mjs` and `house-browser.mjs`.
- **Done when:** `/engineering` answers 301 in the edge test; each of the ten posts shows its date and its state in the first screen at 390 px; the text of each post equals its markdown; no `/engineering` line is left in `house-faults.json`.
- **Depends on:** S54 and Joe. Best after S53. **Size:** medium, most of it removal. **Replaces:** S16. **Gated:** Joe's choice (decision 1).

If Joe picks B, the entry is the same with no posts. If he picks C, S16 stays,
and the page needs a title with its date and a state for each article.

#### S59. Say the truth on the leaderboard
- **Problem:** The page opens with an old factory table, gives its date in a tile and calls a model with 5 results the leader.
- **Goal:** A reader of the first screen knows what the data is, and from when.
- **Changes:** Remove `factory-outcomes.tsx`, its JSON file, the index part and its types. The head gets the date sentence. The tiles "Leader" and "Cheapest full marks" go. The summary line comes from a function over the shared tasks. The table gets a column with the number of hard tasks that the model ran.
- **Done when:** a test calculates the summary line from the file, and a changed file changes it; at 390 px the date is on the first screen; no text says "leader" or "updated"; `factory-outcomes` is in no file of `web/src`.
- **Depends on:** nothing. Only this page and its test read the outcomes file. **Size:** small. **Live change:** words and one table. **Gated:** none.
- **Tracker:** HOME-2733.
- **Live:** #11030 merged at 08:32 UTC on 2026-12-26, as two commits: the page, and the sentence of the not-found page (S63). `next.jomcgi.dev` had it at 08:41 UTC, with chart 0.424.2: the page that the server sends has the date sentence and the column "hard tasks graded", and no longer the old heading or the tile "Cheapest full marks". At 390 px the date is on the first screen. The summary line of today's file: "22 of the 27 models have a result for the same 7 hard tasks. 9 of these 22 solved all 7, for a total of $0.044 to $6.01 per model."
- **Stays for decision 2:** "graded by the repo's own tests" (true for 12 of the 17 tasks, and a tile gives that count), the order of the ranked table, and the label "ceiling" of two older models.

#### S60. Make the leaderboard one list with a sheet
- **Problem:** Six views show the same 27 models, only a mouse gets an answer, and eight hues stand for providers.
- **Goal:** One list that a reader sorts, searches and opens.
- **Changes:** New list and sheet. Remove `leaderboard-charts.tsx` (566 lines), `leaderboard-selector.tsx`, most of `leaderboard.css` and the names `--lb-provider-*`.
- **Done when:** no `--lb-provider-` name is left; each value of the old table is in a row or a sheet; the keys and a touch open a model, and Back closes it at the same row; a link with `?m=` shows its models; the tools stay in view at 390 px and take at most a quarter of the window; the static page has all 27 models; picture check.
- **Depends on:** S59, S49, S50 and Joe. **Size:** large. Ship the list first and the sheet second. **Replaces:** S14. **Gated:** Joe's choice (decision 2).

#### S63. Correct the not-found page and print the CV
- **Problem:** The not-found page says that a move is in progress. No test looks at the CV on paper.
- **Goal:** Both pages are true and plain.
- **Changes:** `not-found-page.tsx`, `SectionGrid.tsx`, a print block in the CV style, and the page check gets `/404`.
- **Done when:** no sentence speaks of a move; each listed section is a row of 44 px or more; a PDF picture of the CV has no menu; a job with no named part, and each named part of a job, is on one sheet.
- **Depends on:** S49 for the row. **Size:** small. **Gated:** none.
- **Tracker:** HOME-2735. The sentence about a move is gone: it landed with #11030, and a not-found address of `next.jomcgi.dev` shows only "Every section is listed below."
- **Built:** two commits on the branch `t3/site-notfound-cv`, on the joined branch of S49 and S50. Each group of the not-found page is one list of rows with the name over the summary, and the full row is the link, with no script. The page check opens `/404` and has no new known fault. On paper the CV is black on white with no menu and no jump links, and a link is its text. The screen pictures are equal before and after, and no word changed. Hosted tests of the site: 48 of 48 pass.
- **Ruling changed:** the first rule kept each job whole. That left the lower half of the first sheet blank, because the longest job moved whole to the second sheet. Now a job with named parts can break between its parts, each part stays whole, and the head of a job stays with what follows it. Changed a second time: a part of the page with a list can break between its items, because one such part stayed whole at 31% of a sheet, near the limit of a third. An A4 print has 3 sheets with blank feet of 21%, 6% and 44%, and the last sheet has no limit. The branch has four commits now.
- **Pull request:** #11052, four commits on `main` after #11043, since 13:31 UTC on 2026-12-26. The replay onto `main` kept each patch equal. Its first check passed at 13:49 UTC. It merged at 14:34 UTC.
- **Live on next:** site chart 0.446.3, in sync since 14:53 UTC on 2026-12-26. A wrong address answers 404 with the sections as rows, at 390 px and at 1280 px. `/cv` answers 200, and the style sheet that the site serves has both print blocks.

## 4. Dependencies

React surfaces:

```mermaid
flowchart LR
  P15[P2-15 and P2-16] -->|frees kit build| S04[S04 blocks]
  S04 -->|gives piece CSS| S05[S05 State, Foot]
  S05 -->|extends| S06[S06 data states]
  S02[S02 page check] -->|shows pictures| S08[S08 factory marks]
  S05 -->|gives State| S08A[S08a two states]
  S08A -->|gives Merging, Stopped| S08
  S01[S01 palette] -->|gives colours| S09[S09 site colours]
  S08 -->|no hue in a label| S09
  S09 --> S10[S10 site type]
  S10 -->|opens| PAGES[S12 to S14, S16 to S19]
  S06 -->|gives Part| S11[S11 factory data states]
  S10 --> S11
  S01 -->|gives colours| S20[S20 landing page]
```

The fit of the Factory pages:

```mermaid
flowchart LR
  M[P2-13b marker] -->|gives the mark| S38[S38 story parts]
  S45[S45 class names] -->|frees the names| S38
  S38 --> S40[S40 Metrics chapters]
  S40 --> S43[S43 chart answers]
  S39[S39 sheet] --> S41[S41 Work console]
  S32[S32 unit plot] --> S42[S42 Overview story]
  S38 --> S42
  S39 --> S42
  S36[S36 v2 source] -->|gives data of today| FIT[Joe's look on next]
  S40 --> FIT
  S41 --> FIT
  S42 --> FIT
  FIT --> P2[second promotion]
```

S35 and S37 need no other entry of the fit. S07 follows S06. S15 needs S01, S02 and the end of #10824. S13 also needs S05.
S32 needs S08 and S10. S34 needs S19.

Server pages and Grimoire:

```mermaid
flowchart LR
  S04[S04 blocks] -->|gives style block| SMALL[S21, S23]
  S04 --> S04B[S04b block marks]
  S04B -->|gives a block with no image| S22[S22 join page]
  S04 -->|gives the block| S66[S66 to S76 memory viewer]
  S01[S01 palette] --> S27[S27 friends theme]
  S03[S03 theme check] -->|guards output| S27
  S27 --> S28[S28 session state]
  S04 --> S29[S29 corpus tokens]
  S29 --> S30[S30 corpus cleanup]
```

S28 also needs S06. S33 needs S27c. S31 waits for each pull request that
changes a look.

## 5. What must not change

| Exception | Path that holds it | How a builder keeps away |
| --- | --- | --- |
| Images in Discord on white | `projects/factory/discord/render/` and `alert-relay/graph.go:137` | S26 keeps the white ground and uses light values only |
| Blog figures, Haynes register | `docs/posts/README.md`, `docs/posts/figures/figlib.py` | S17 changes text size and tier colours. Outlines, callouts and key tables stay |
| Home page hardware unit, until S34 lands | `web/src/palette.css:66-75`, `home.css` | S01 removes `--home-*` from the generator. S09, S10 and S19 show no diff on those lines. S34 ends the exception |
| Portrait ramps of the home page | `web/src/palette.css:76-95` | Image colours. No pull request touches them |
| Maps and the effort ramp of hikes | `web/src/palette.css:104-108`, `stars-map.tsx`, `hikes/` | S15 changes the three marks of the stars list. The cells of the stars map take their fill from those marks, so they follow. The base map and the ramp of hikes do not change |
| Lifecycle dial, four hues | `web/src/palette.css:53-57`, `components/LifecycleDial.tsx` | S01 removes `--dial-*` from the generator |
| Host-themed surfaces | GitHub Mermaid, Grafana, Home Assistant, Discord embeds, `projects/factory/chart/files/itsaplan/` | No pull request here touches them |
| Chat frames and Roam controls | `tokens/survey/t3-bridge.css`, `projects/roam/` | S01 does not change these outputs. `drift_test` shows it |
| Diagram font of the site | `web/src/palette.css:59-61` | Layouts are measured with it. S10 keeps it, and only S16 may change it |
| Security headers | `join_landing.py:361-369`, `hindsightview/server.go:24`, `projects/factory-landing/server.mjs:21` | No CSP value changes in this phase |

## 6. Rulings and open questions

### a. Rulings of the design lead, 2026-12-25

1. **A small server page holds a block.** The runbook, join and login pages
   take a marked style block that a script writes from the kit. A test fails
   when the block differs from a fresh build. These pages load no file from
   another host, so a runbook opens in an outage, and the join page keeps its
   CSP. The P3 row of the plan says that they load `house-3`: the block gives
   the same roles and pieces from the same source. The Hindsight viewer takes
   a block too (changed on 2026-12-26, section 8e).
2. **A state of work has one of the words of the kit, with its mark.**
   No surface draws a shape of its own for a state of work. A word that the
   kit does not hold gets its mark in the kit first, in one pull request, and
   then each surface has it. S08a is the first case: the story needs Merging
   and Stopped, so the kit holds nine words. A surface shows the word of the
   kit, so the story reads "Running" where it read "Working". "Did not load" is no state of work. It is a data
   state (D21), and it takes the form of a gap. The five words of `/homelab`
   are stages in the life of a project, not states of work. They keep five
   shapes of their own, and each differs from the others in a grey picture.
   The briefs of S08, S13 and S21 name each word with its mark.
3. **One focal hue, and names on the marks.** This rule sets the claim of the
   leaderboard (S14), the memory tiers of the blog figures (S17) and the
   entity types of the corpus (S29). No hue has a meaning that only a legend
   gives. The brief of each pull request has the details.
4. **No stored golden picture for a page.** Pictures are outputs of a test,
   and the delivery owner reads them. The catalog of S07 can store one.
5. **The factory landing page names the Survey fonts and loads no font
   file.** Its server sends `Cache-Control: no-store` for each file, so a
   browser would fetch 212 KB of fonts again at each view. That server holds
   an invariant, and S20 does not change it. The font files wait for the
   move into Roam in phase 4, or for a cache rule in that server.
6. **S32 is new.** D20 names the grid of the story. The P3 row of the plan
   does not list it.
7. **A style block has no central list of readers.** The begin marker of a
   block names its pieces. A Bazel test in the package of each reader compares
   the block with a fresh build, so a new reader changes no file of the kit. A
   block can ask for `base`, and never for the fonts.
8. **An Astryx theme leaves no default colour.** Information has no hue: it
   takes `ink2` as a fill and `band` as a muted fill. The muted fill of a
   state is the tint of the callout of the kit (11% of the state colour over
   the ground), and its banner has a start line in the state colour. Text on a
   state fill takes the text of a filled button. A grey takes a house neutral,
   and disabled text takes `context`. A translucent layer is a mix of the ink,
   and a ring takes the line, the action or a state role. A skeleton takes the
   hairline and stands still. The scrim, the syntax colours and the nine hue
   families stay with Astryx, on a recorded list. The site palette of S01 has
   the same gap for `jomcgi.dev` and the landing page (HOME-2663).
9. **The shared folder has two framework parts.** `react/` holds the parts
   that Astryx lacks, with the markup of the kit and no Astryx import, so a
   Roam plugin can use them. `astryx/` holds the one house theme for Astryx:
   the colour pairs from the token source, the type, the corners and the
   component rules of S27b and S27c. Each app compiles that theme with its own
   pinned Astryx version, and S03 compares the result. The token source, the
   kit, the check and the tools import nothing from the two folders, and a
   test holds that.
10. **A piece gives its own elements all of their look.** Each element that
    the markup of a piece names takes its margins, its markers and the line
    and colour of its link from the piece. A block without `base` then needs
    from its page only the font, the ground and the room around the piece.
    The Foot meets the rule since S05. HOME-2677 does the other pieces in one
    pull request before S06. In an app, the styles of Astryx load before the
    React package, because a cascade layer that is named later wins.
11. **The sheet is a piece of the kit.** Its CSS is a piece like each
    other, and the React package reads it as a block: the package holds
    one block of the kit and no CSS of its own. The kit has no script for
    the sheet yet, no page of `kit/pages/` shows it, and the brief for a
    model does not name it. A test page proves its look. The route of the
    sheet is in ink, with the form of `steps` (D3).
12. **A row with an address is a link, and a row without one is a
    fold.** A plain press on a link row opens the sheet. A press with a
    modifier key, or with the middle button, opens the address in a new
    tab. Without script the link opens the page of the issue.
13. **Work keeps the form of the approved console.** The page
    `showcase-src/content/real-work.html` is the form that Joe approved in
    round six: the head with the count, the state tabs with their counts,
    the filter bar, the readout line and the rows of the kit. An earlier
    draft of S41 had a row of two lines and 64 px. It is withdrawn.
14. **The site keeps its class names apart from the kit (2026-12-26).**
    A page that loads the style of the React package gives the rules of
    the kit to each class with a name of the kit. The site changes, and
    the kit keeps its names: a class of the site never has a name of the
    kit, and the site writes no rule for a class of the kit. A site test
    holds both (S45). The names of the kit are the markup contract of each
    page that a model wrote and of each style block, so they do not move.
15. **One pull request can hold two entries (2026-12-26).** Each landing
    waits for a full run of the merge queue. Entries of one area with no
    review of their own land together: S10 with S19, S34 with S18,
    HOME-2657 with P2-13b, and the sheet with the unit plot. The pull
    request names each entry and closes each ticket that it ends. Since
    04:00 UTC the batches are larger: S10, S19, S34, S18 and S45 in
    #10999, and HOME-2677, HOME-2657 and P2-13b in #10965. A group of the
    merge queue that is more than 10 commits ahead of `main` can fail a
    gate (HOME-2654), so the entries of one round have 9 commits at most
    together. For that limit the delivery owner joins the commits of one
    entry into one commit, with each reason in its message. The joined
    tree must equal the tree that passed the tests.
16. **Who reads a change (2026-12-26).** For a change of look, the
    delivery owner reads the diff and the pictures of the builder, and
    the required review check records the pass of the author. A change on
    a boundary (the publisher, the recall, the tools) and a change of
    logic with risk get an independent review after green checks.
17. **The site has its own names for custom properties (2026-12-26).** A
    source file of the site never names a custom property that the style
    of the React package declares. The site test that holds this stays as
    it is. The redrawn home page named six motion tokens of the kit
    (`--m-*`, `--e-*`), and at the head of the kit line the package
    declares them too. The home page takes the same times and curves under
    names of the site, and `motion_test` holds each value equal to the kit.
    The change is in the commit of the home page in #10999, so `main`
    never has the clash.
18. **A unit test of the site has 15 seconds (2026-12-26).** The default
    limit of the test runner is 5 seconds. A hosted executor with much
    load took 6.5 seconds for a test with no fault, and a check of a pull
    request failed on it. The limit is a setting of the runner, and no
    assertion changes. A longer limit is not a weaker check.
19. **A text correction after the last review (2026-12-26).** When a
    review ends with notes on texts only, the delivery owner writes the
    corrections as one docs commit and says in the pull request that no
    review read that commit. A change of code gets a new review.
20. **Three plain kinds of page (2026-12-26).** The blog index and the
    not-found page are lists, and the CV is a document. Each is plain: no
    hero and no draw. Section 8b has them.
21. **The words of Joe's own pages (2026-12-26).** The other pages of
    `jomcgi.dev` are Joe's own pages. A builder cuts, orders, titles and
    frames what is there. It writes a claim only as a statement that code
    calculates from data. It writes no opinion and no history in Joe's
    voice. The text of a post does not change (`docs/posts/README.md`), and
    a note about the state of a post stands above its text.
22. **A correction of `/homelab` (2026-12-26).** A sentence that is true
    stays to the letter. A new sentence states only what a public document
    on `main` states, in its smallest true form. The page names no new
    weakness: a sentence that claims too much loses its false part. The
    claim "no open internet port" stands in a hero only when a document on
    `main` states it. The page reaches `jomcgi.dev` only with promotion 3,
    after Joe's look.
23. **The figure titles of the 4090 post wait for Joe (2026-12-26).** The
    fit proposes nine claims that the data states. A title of a figure in a
    post is a word of the post, so decision 5 of section 8d asks Joe.
24. **S13, S14, S16 and S17 go into S52, S60, S58 and S55 (2026-12-26).**
    Nobody builds them alone. If Joe keeps `/engineering`, S16 stays.
25. **A key press that opens something ends there (2026-12-26).** A part
    that takes a key press to open or to pick something cancels that
    press. Then the rest of the press cannot reach a control that gets the
    focus. The unit plot did not do this for Enter (track G).
26. **A page of claims is read against the code (2026-12-26).** The
    independent reader of a page that states facts about the system reads
    each sentence against the code and the configuration of `main`, not
    only against the documents. A document can be behind the code: two
    sentences of `/homelab` agreed with the threat model and were false. A
    sentence that the code does not support goes, also when a document
    states it.
27. **A count that misses work says so (2026-12-26).** When a count of a
    page is right by its rule and misses known work of a period, the claim
    makes no comparison with that period, and the page says what the count
    misses. The words are fixed in the code of the site and checked by
    hand, because the public data has no field for them (S64).

### b. Decided by Joe

1. **Decided 2026-12-25: the shared React parts live in
   `projects/shared/design-system/react/`, and the house theme for Astryx in
   `projects/shared/design-system/astryx/`.** Joe's answer was
   "projects/shared/design-system/{react,astryx}"
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2643#comment-38114)).
   It is the decision that `web/AGENTS.md` asks for before a second component
   library. The folder holds the package `check/` already, so both follow its
   pattern. Ruling 9 of section a keeps the token source and the kit free of
   framework code. This opens S05 to S14, S16 to S19, S28 and S32.
2. **Decided 2026-12-25: `jomcgi.dev` takes the new look in three
   promotions.** Joe's answer was "Three promotions"
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2643#comment-38129)).
   A merge changes only `next.jomcgi.dev`. This thread raises the production
   pin (HOME-2499) three times: today's stage once before S08, so that the
   look is the only change later; once for the Factory pages, after their
   fit and Joe's look (decision 8); once after the other pages. Before each
   promotion it reads what else
   `next.jomcgi.dev` holds. The site has one chart, so a promotion takes
   each page of `next.jomcgi.dev` at that chart, and the question to Joe for
   a promotion names each page that changed since the promotion before. Work of another session with an open decision of
   its own makes the promotion wait. The other choices were one promotion at
   the end, each pull request as it merges, and a promotion by Joe. The first
   promotion is #10980: site chart 0.170.1 to 0.275.13, the chart that
   `next.jomcgi.dev` has served since 2026-12-23. It is live since
   2026-12-25, 18:03 UTC
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2499#comment-38210)).
   Two promotions remain.
3. **Decided 2026-12-25: the public story shows which issues an issue
   names, keys only.** Joe's answer was "Yes, keys only" (the same record).
   The thread of S32 draws a line to each issue whose key stands in a title
   or a description. No other word of a description leaves it. The other
   choices were only the keys that a title names, and no thread on the
   public page.
4. **Decided 2026-12-25: the home page is redrawn in Survey and keeps its
   interactions.** Joe wrote: "interactions on it are nice but it doesn't
   really fit with everything else". The answer was "Redraw in Survey"
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2699#comment-38350)).
   The page becomes a map sheet that keeps the typed readout, the rows that
   answer a press, the live clock and the portrait. The other choices were
   to bring the unit nearer to Survey and to keep it. This is S34. It ends
   the exception "Home page hardware unit" and ruling 8 of S10. A promotion
   takes S34 to `jomcgi.dev` only after Joe has judged the page on
   `next.jomcgi.dev`.
5. **Decided 2026-12-25: each page gets a fit.** Joe asked: "are we
   reskinning these 1:1 or considering how they fit into our new paradigm?
   (like narrative vs console and how best to display & interact with it)".
   The answer was "Yes, fit each page"
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2643#comment-38378)).
   Each page gets a kind, and its layout, charts, motion and the way that
   things open follow that kind. The entries that are built stay as the
   base. The other choices were a fit for the Factory pages only, and to
   finish the 1:1 pass first. Section 8 has the fit.
6. **Decided 2026-12-25: Factory is a story and a console.** The answer was
   "Story + console" (the same record). Overview and Metrics are a story.
   Work, an issue and a session are a console: an issue opens as a sheet
   over the list, and Back returns to the reader's place. The other choices
   were all a story, and all a console.
7. **Decided 2026-12-25: Metrics has three chapters.** The answer was "Three
   chapters" (the same record): Speed, Cost and Quality. Each chapter has
   one claim, a line of comment and its charts. A chart draws once when it
   comes into view. The other choices were a scroll story, and to keep the
   list of charts.
8. **Decided 2026-12-25: the second promotion waits for the fit and for
   Joe.** The answer was "After the fit and your OK" (the same record).
   `jomcgi.dev` gets the Factory pages once, in their final form, after Joe
   has judged them on `next.jomcgi.dev`. The other choice was a promotion
   with the 1:1 look. This changes the order of decision 2.
9. **Decided 2026-12-25: the content of a page is in scope.** Joe wrote: "if
   the right data isn't there we can get it or rethink it"
   ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2643#comment-38379)).
   A fit can add data to a source, and it can drop a chart. Joe asked for
   one feel on each surface, so the fit covers each surface of this phase.
   The rules of the public story do not change: decision 3, and the rules
   for an issue of the Security project.
10. **Decided 2026-12-26: the public story counts the work of the factory
    and of sessions, with GitHub facts only.** The question gave fact 7 of
    section 8c. The answer was "Factory + sessions, GitHub facts"
    ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2498#comment-38445)).
    Each `HOME` issue that a merged pull request closes counts, whoever
    built it. For session work the page shows only what GitHub shows: the
    title of the pull request, its times and the issue key. No text of the
    tracker leaves it. The other choices were session work with its
    briefs, factory v2 only, and to close the story. The publish rule
    holds: a withheld issue is absent also when a public pull request
    names it. P15 of [the story source](06-factory-story-source.md) builds
    it.

Two surfaces have no reader today, and this phase does not style them: the
notes viewer has no deployment, and no runbook links to the revert review
page. S31 lists both with the reader "none". The cleanup of the v1 core
(HOME-2506) can remove their code.

### c. Not verified

- **Unpushed work.** Other sessions have local branches for the landing page, the public storyboard, Grimoire and Scotland. I see only open pull requests. Ask those sessions before S08, S19, S20, S22 and S27.
- **Live state.** I opened no site. I read from the code that the corpus and the notes viewer are off and that the landing page has no status source.
- **Test targets in Go folders.** Some Go folders have no `BUILD` file on `main`, because a tool makes it. I did not check how a drift test reads the files of S23, S24 and S26 there.
- **Style layers.** The kit uses `@layer` and so does Astryx. I did not test the order of both on one page. S05 must test it.
- **Sizes.** All sizes are estimates from line counts.

## 7. Risks that the plan does not list

| Risk | Control |
| --- | --- |
| The new palette lands before the new marks, and "In review" looks like "Shipped" | S09 depends on S08 |
| A site change merges and nobody promotes it, so production falls further behind | Joe set three promotions (decision 2 of section 6b), each with a picture check |
| The first promotion also carries more than 100 older chart versions | Promote the present stage once before S08, so the look is the only change |
| Survey text is wider or taller than Inter and breaks a title on a phone | S10 checks each page at 390 px for broken words and overflow |
| A kit class name meets an old rule of a page | The adopting pull request deletes the old rule, and a component loads its CSS only where it is used |
| A shared role name has another value in an old file, such as `--ink` in the corpus | S29 replaces the old block in one change and keeps one alias list |
| The runbook page breaks and an operator has no steps in an incident | The style is in the page, with no other host, and tests cover the page without live data |
| A style change opens a data path of the Hindsight viewer to the wrong member | The server pages need no new path. S76 opens exact static paths of the root page only, with a test for each group and a security review |
| Two Astryx versions render the shared package in different ways | S05 tests the package with both pinned versions |

## 8. The fit of each page

Until 2026-12-25 this phase gave each page the new marks, colours and type.
No entry changed what a page says or how a reader moves in it. Decisions 5
to 9 of section 6b add that step. S08 to S10, S18, S19 and S34 stay as the
base.

### a. What a fit states

A fit comes before the brief of a page. It has seven statements:

1. **Reader and job.** Who opens the page, from where, and for what.
2. **Kind.** A story or a console, by the table "Page behaviour" of
   `docs/visuals.md`.
3. **What it says.** A story has claims, in the order that a reader needs
   them. A console has tasks.
4. **Data.** The source and the age of the data of each claim and task.
   Data that is missing is added to the source, or the claim goes.
5. **Display.** The layout, the form of each chart, and roomy or dense.
6. **Interaction.** The motion level, what opens and how, touch, keys, and
   where Back goes.
7. **Data states.** Loading, empty, late and failed, for each part.

### b. The kind of each page

| Page | Kind | Decided by |
| --- | --- | --- |
| Factory: Overview, Metrics | Story | Joe, decision 6 |
| Factory: Work, an issue, a session | Console | Joe, decision 6 |
| Factory: a project | Story | The design lead: it is a chapter of the Overview |
| Home | Title sheet | Joe, decision 4 |
| Homelab, a post | Story | The design lead. Joe saw the proposal |
| Engineering | Story, or it closes | Joe: decision 1 of section 8d, not asked yet |
| The blog index, the not-found page | List | The design lead, ruling 20 |
| The CV | Document | The design lead, ruling 20 |
| Leaderboard, Stars, Hikes, Trips | Console | The design lead. Joe saw the proposal |

A story page has the hero of the kit with its neatline, a claim as its
title with the key numbers on the marker, sections with a head line, figures
with a claim and a source line, the Plotted level and roomy charts. A
console has a plain head, tools that stay in view, dense rows, the Quiet
level and dense charts. The sample pages `report.html`, `real-story.html`
and `real-work.html` of `showcase-src/content/` are the forms that Joe
approved. `web/DESIGN.md` says that only the home page has a title block:
S40 changes that sentence.

### c. The Factory pages

**Reader.** A visitor with a link, on a phone, who reads once: what is this,
is it real, and how well does it work. Joe is the second reader. Joe's
console is the front page behind the sign-in.

**The way through the pages.** The Overview has the claim and its proof.
Metrics says how well the factory works. Work is the evidence, with one row
for each issue. An issue is one way from a brief to a merge. A session has
the words of the agent.

**Facts that the fit starts from.** A research pass read the site at
`1d323b6ba8` and all other code at `f9ea56e0bf` on 2026-12-25. It ran no
live request.

1. The data ended with factory v1. The newest merge in the capture of
   2026-12-23 is of 12 December. No page says so: the snapshot time is new
   each cycle, and 87 issues count as "in progress now".
2. The publisher writes no narrative, no chapter, no tool call, no diff, no
   check and no queue event. The page code for them has no data.
3. Three token charts are off by a flag, and the three measures of the last
   7 days say "no data".
4. The first visit reads each issue file, because the issue index is off.
5. No Metrics chart answers a touch or a pointer. The floor answers no touch
   and no key. A row opens a new page.
6. Data that no page shows: the time between the events of an issue, which
   issue took how long, which pull request had how many rounds, and the
   links between issues.
7. Since 15 December the factory bot merged 0 pull requests, and sessions
   merged 600 (GitHub, read on 2026-12-25). From 1 to 12 December the bot
   merged 639. So the story is current only with the work of sessions
   (decision 10 of section 6b).
8. The GitHub source counts an issue that a merged pull request closes.
   A dry run on 2026-12-26 found 128 such issues since 1 December. Of the
   612 pull requests that sessions merged since 15 December, 79 have a
   closing line and 380 name their issue only with `Refs`.
9. With that source, the counts, the lists and the merges of each week
   are current. The hours from an issue to its merge, the review charts
   and the token charts keep the data of factory v1, to 12 December. An
   issue that only GitHub has holds two events and no brief.

| Page | It says | Display | Interaction | Data |
| --- | --- | --- | --- | --- |
| Overview | "N of M issues shipped", with its proof: one square for each issue. Then what runs, how one issue got from its brief to its merge, and the pace | The hero with the marker. The unit plot. The figure "The way of one issue". One roomy chart of the merges of each week. Rows. The foot with the date of the data | Plotted. A square and a row open the issue as a sheet | The index, and the timeline of one issue |
| Metrics | One claim for the page, then Speed, Cost and Quality | The hero with the marker and three key numbers, each a link to its chapter. A chapter has a head line, a lead figure of 230 px, its other figures in two columns on a wide window, and one line of comment that the page calculates. "How we count" stands last | Plotted: a chart draws once, at 35% in the window. A touch, a pointer and the keys read a value | The charts and `stats` of the story. The token charts need S37 |
| A project | Its name, how far it is, and the burn-up | The hero, the meter, the burn-up as a roomy figure with the marker | Plotted | `Goal.burnUp` and the index |
| Work | Each issue, to find and to open | The head with the count of the work in progress. The state tabs with their counts, the filter bar and the readout line stay in view. A row is the row of the kit: state and key, title, facts | Quiet. A row opens the issue as a sheet, and Back closes it at the same row. The arrows go to the next issue | The index |
| An issue | One way: brief, sessions, reviews, merge | The sheet: state, key, title and facts. The route of its states, with the time in each. Pull requests, brief, history | Quiet. A sheet from a list, a page from a link of another site | The issue file |
| A session | The words of the agent, turn by turn | A page. Dense turns, the turn links, folds | Quiet. Arrows and swipe as today | The session file |

Five rules hold for each Factory page:

- **Two counts, two words.** "Shipped" is a state of the board, and "merged"
  is the merge of a factory pull request. In the capture, 993 issues are
  shipped and 807 have a merge. A story page says both once. After that, one
  word means one thing.
- **The age.** Each page says to which day its data goes. When the newest
  event is older than 48 hours, the page says so once under the tab bar, and
  no part says "now".
- **One way to open an issue.** A link to an issue inside Factory opens the
  sheet over the page of the reader. The address is that of the issue, so a
  link from another site opens the same content as a page.
- **Old series.** A sentence about a series whose newest point is older
  than 14 days is in the past tense and names its last day. The key
  numbers of a hero and of a chapter take a measure that is current.
- **An issue with few facts.** An issue that only GitHub has shows no
  heading over an empty part, and no sentence says that the factory
  opened its pull request. "The way of one issue" takes an issue with
  five events or more and says its date.

The fit publishes no new kind of data but the origin of an issue (decision
10). Cost in dollars, tool calls, diffs, checks and queue events are in
factory v2 and not in the public schema. Each of them is a decision for Joe.
Until the story source lands, the pages say that their data ends on 12
December (S35).

A later slice can add these with no new kind of public data: the hours
from the opening of a pull request to its merge, as a new key of
`stats`, and the reverts that GitHub shows, for the change failure rate.
The tokens of a session need a new source and a security review.

### d. The other pages and surfaces

The facts are in the research report, part 3 and part 4. The fit of each
page follows the Factory pages, in this order: the other pages of
`jomcgi.dev`, the factory landing page, the server pages, Grimoire.

**The other pages of `jomcgi.dev`.** Their fit is written (2026-12-26), and
track H has its entries. Truth comes before form: S48 and S59 change words
and not the look, and they started first.

| Page | Kind | What it says or does | The largest change |
| --- | --- | --- | --- |
| `/homelab` | Story | One claim about the machines and the factory, from the checked facts | The text is checked against `main` first (S48). Then three figures, one table and one list replace seven lists (S52) |
| `/blog` | List | The posts, newest first | The row of 12 tag filters goes (S53) |
| A post | Story | Its own title is the claim | A hero, a text measure, figures with claim and source, and a foot (S54, S55) |
| The walkthrough post | Story | The homelab on 9 December 2026 | One page to scroll replaces the deck, if Joe agrees (S56) |
| `/engineering` | Closes, if Joe agrees | Its texts become dated posts | A redirect (S58) |
| `/llm-leaderboard` | Console | A summary that code calculates over the tasks that the models share | The date and the true summary first (S59). Then one list with a sheet, if Joe agrees (S60) |
| `/stars`, `/hikes` | Console | Not built now | Other sessions have open work there |
| `/cv` | Document | Work history | Almost nothing (S63) |
| Not found | List | "This page isn't here." | One false sentence goes (S63) |

The statements of `/homelab` that do not match `main` any more, as the fit
found them: the number of machines, who holds a credential, who opens a
pull request, the public routes, what replicates, two links to analyses
that are gone, and the list of projects. S48 checks each one, by ruling 22.

The package needs four things for these pages: a row and a sheet for any
thing, and a row that opens in place (S49); the flow, the table and the bar
as React parts (S50); the draw and the answer on ready HTML (S51); and the
callout (S06).

**Decisions for Joe, not asked yet.** Nothing is built for them until Joe
answers. The first choice is the proposal. The tracker has them as
HOME-2734.

1. `/engineering`: publish its ten drafts as posts of 22 August 2026 and
   redirect the page; or redirect only; or keep it as a dated archive page.
2. The leaderboard, whose results are from 2 October 2026 and whose writer
   is deleted: rebuild it as one short list with a sheet for each model,
   unlisted; or make it one dated post with one table; or close it with a
   redirect.
3. The walkthrough post: one page to scroll with the same words and
   figures; or keep the deck and repair Back and Page Down; or only a note
   about its date.
4. The CV: Joe reads it once, and the page gets "As of" with that month;
   or the date of the last change in Git; or no date.
5. The nine figure titles of the 4090 post: claims that code calculates
   from the data; or Joe's titles stay, with a source line only.

**The other surfaces.** Two facts set their content work:

- The landing page has no data source (HOME-2510), so it shows tool links
  only.
- The server pages and Grimoire have their look. Their fit is not written.
- The Hindsight viewer has its fit: section 8e.

### e. The fit of the memory viewer (2026-12-26)

The design is done (HOME-2756). It read the code and opened no live page. It
changes nothing of what a member can see.

| View | Kind | The reader comes to |
| --- | --- | --- |
| Root page | Console | Pick a server. The admin also sees if each server still stores |
| Server page, member | Console | Look something up, and see its channel and day |
| Server page, admin | Console | Try a question, inspect a memory, compare with the member view |

**What changes for the reader**

- The page has the name of its job: "What Bosun remembers". The words of the
  store go. A member reads "Day", "Saved on request", "Fact", "By Bosun" and
  "Summary". The meanings of the three kinds follow the paper of the store
  (arXiv 2512.12818).
- The search field comes first and stays in view. A memory opens in its place,
  with its channel, its day and a link to that day. It gets no sheet: the
  viewer cannot read one memory by its id, and a repair of a day can change
  the id.
- The bar of three colours goes on both pages, and no chart replaces it. It
  makes no claim, and no task uses the share. The numbers stand in the kind
  select. So no view has a data hue.
- The page says its limits in the first screen: read only, which channels, and
  the last change.
- The channel filter becomes true. Today it hides loaded rows, so "No stored
  memories match" can be false. The page says "12 from this channel, in the
  first 200 of 2,310" with "Look further".
- Each failure has a reason and "Try again". The page finds an ended sign-in.
  A failed read of more rows keeps the rows that are there.
- The address keeps the view, the channel, the kind and the day, and Back
  returns to the same row.

**Rulings of the design lead**

1. **The viewer takes the kit by a block.** This replaces "the viewer serves
   `house-3`". Three server pages already take the living kit this way. The
   frozen files lack the rows that this page needs, and their marks are
   `data:` images, which the policy of the viewer refuses. Its own script
   gets the data. The script of the kit pieces that it uses comes as a file
   of its own host, which the block tool writes and checks (S69). That file
   holds the data states and the moves. The tabs have the look, the slide and
   the keys of the kit, and the page keeps its own switch: the tabs script of
   the kit counts and filters rows that are all on the page, and each view
   here reads its own data from the server.
2. **Shared first, after a page proved the form.** The console (S70) needs
   four forms that the living kit lacks: a row of running text, tools that
   stay in view, a "more" line with the reason of a failed read, and tabs for
   views that come from a server. The viewer builds them as rules of its own,
   after its block. S77 then moves them into the kit, and the viewer names
   them in its block. Only layout that is special to this page stays a rule
   of its own.
3. **Marks are files of the same host,** each one equal to its mark in the
   kit, by test. The policy does not change.
4. **The words of a search stay out of the address.** They live in the history
   entry of the tab, so Back and a reload keep them, and a link holds none. A
   question is never in an address.
5. **The store filters one channel of the scope** (S75). The change only
   narrows. For a member, the server takes the channel only from its own list,
   from the channels that the same request without it reads. Each other
   channel gets an empty answer and no request to the store, the same for a
   private channel and for a number that is no channel. For the admin, who
   reads each channel, it takes a value of digits. Each item still passes the
   check of the full scope. It gets an independent security review.
6. **Members and the admin keep one shared limit of questions.**

**The entries.** One builder did S66 to S68 in one pull request: #11061, a
draft since 15:31 UTC on 2026-12-26, on the branch
`t3/viewer-true-and-readable`. Its hosted tests pass, and a new test opens the
real viewer program in a browser with an invented store. The delivery owner
read each file of the change: no route, API answer, header, policy or member
scope changes. Its check passed, and an independent security review said that
it can land. The review found three values that a member page showed for the
first time, each one already in the API answer of that member. The day of
storing is now for the admin view only. The names of the open channels in the
channel choice and the number of open channels stay: they are facts of the
scope, and no memory. The builder added a fourth commit with six repairs
after the review, and its hosted tests pass: a true line for a name with no id
in the admin view, a new try that sends a question only from the question
tool, the day of storing, one more sentence for a server with more channels
than the page reads, a longer time limit for a question, and exact words about
the reasons.

S69 is built: #11062, a draft since 15:58 UTC, with two commits on the branch
`t3/kit-block-strict-policy`. The word `mark-files` in the marker of a block
gives each mark that the block reads as a file beside the style. A `.js` file
with a marker in its first line gets the named scripts of the kit, with the
text of the built `kit.js`. The built kit is equal byte for byte, and no
present reader changes. A test page with the policy of the viewer holds the
folds, a failed part, rows that come late and the tabs.

The first check of #11062 failed in two cases of the unit test of the tool.
The test copied its page with the file modes, and the files of a hosted build
are read-only, so the test could not change its copy. The copy is now by
content, inside the same two commits (head `02a815445e`). The delivery owner
saw both cases fail and then pass with read-only files. The check of the new
head passed at 16:44 UTC.

S70 started at about 16:08 UTC (HOME-2762), in the thread of the viewer
builder. Its base is the branch `t3/viewer-console`: the four commits of
#11061 and the two of #11062, so that the builder has the tool. Its commits
move onto `main` after both pull requests merged. In the merge queue, #11062
stands behind the two pull requests of S44 since 16:49 UTC and #11061 behind
#11062 since 16:50 UTC, so that no three entries side by side have more than
nine commits (HOME-2654).

S70 is built: one commit, head `e1d77213d0`, hosted tests 4 of 4. The
delivery owner read each file and looked at each picture at 390 px and
1360 px. A memory is one row that opens in its place, with its day, its whole
text at the normal weight, its channel and its kind. On a phone the field and
the line of the list stay in view, 82 px high. Kind and Channel are selects.
Each list shows its own loading, failure and age, and a new try reads only
that list. The kit tool agrees with the block, the script file and the ten
mark files. The page script writes text only and keeps nothing in the storage
of the browser. New tests hold that the policy refuses nothing, the keys of
the tabs, the focus after more rows, each move, and that the root page asks
for two files only. The look found four points for later entries: the words
of the field on Days and Names (S73), the place of the day in a row with no
day (S72), and the head of a view under its tab and the width of a day tag
(S77).

S71 is built: one commit, head `7277950611`, hosted tests 4 of 4. It changes
the page script and its test only. The address has the tab, the channel, the
kind, the day and the id of a name. The entry of the history has the words
of a search and the text of a name. A question is in neither, and the field
now keeps a question apart from a search. Back and Forward show the same
rows, open rows and place with no request, and the focus goes to the row
that the reader came from. The page sends a day only in the form of a
document id, and the id of a name only when the loaded names have it. The
delivery owner read the whole change and each test. Limits that stay: a
copied link of a name works for the first 100 names, and nothing moves at
the row after Back, because the kit has no such move.

S72, S73 and S74 are built: three commits on the same branch, head
`0c0873d798`, hosted tests 4 of 4. A row of Days or Names is a link with an
address of its own, and a press with a modifier key belongs to the browser.
A row of Days says when, where and how many, and shows no id of a document.
A memory saved on request has the words "Saved on request" in the tag place.
A row of Names also says when the name was last seen. "Try a question" is
the last tab, with `view=question` in the address. It has a field of its
own, a line on its scope and rows with their place in the answer. Only Run
and Enter send a question, and both are off for the seconds of the limit.
Back and Forward show the field and the last answer from the memory of the
page, and a reload shows none. No address and no entry of the history has a
question. An empty search can go to the tool as a question, and no request
goes then. The field of each list says what it finds, and Escape clears it.
The admin line on the scope says only what the tool reads and what a turn in
an open channel reads. The words "the best first" are not on the page,
because no file proves the order of an answer. The root page is a list in
the frame of a server page: it asks for two files, and its rows have no
mark. The row of the viewer in the Drift table of `docs/visuals.md` now
names only the fonts. The delivery owner read each commit and each test, and
looked at the pictures at 320, 390 and 1360 px. No assertion went: the page
test has 65 cases, up from 46. Decisions of the builder that hold: a row of
an answer opens Memories with no older filter; the tabs of a narrow page
wrap to a second line; the sheet mark goes under 360 px; the answer has no
heading. Limits that stay: long facts break over two lines in the column of
the kit (the root page, a day from the channel history, a row of an
answer), which is for S77; a row of the root page has no mark before S76.

S75 is built: one commit on the branch `t3/viewer-channel-store`, on the head
of the console branch, hosted tests pass. A Channel choice asks the store for
one channel, so the line has the count of that channel and "Show 50 more"
reads its next rows. "Look further" stays only for a name without an id. When
the names of the channels did not load, the page sends no channel and says
so. The delivery owner read the commit and each test. It goes into the
pull request of the console as its sixth commit, so that one security review
and one pass of the merge queue cover the viewer. If the review finds a fault
in it, the first five commits land without it.

#11062 and #11061 merged at 20:04 UTC on 2026-12-26. The chart commit of
`main` came at 20:42 UTC, and the viewer runs on Bosun chart 0.228.0 since
20:48 UTC: its pod started and listens, and the host sends a reader with no
sign-in to the sign-in. A person must look at the live pages. The console is
#11068: the six commits on `main`, opened at 20:05 UTC. Its check passed, and
an independent security review said that all six commits can land. Its three
notes about the page script are for a later change (HOME-2776), and one
finding is the subject of a private ticket. Two sentences of the commit
messages say too much, and HOME-2776 names them. #11068 stands in the merge
queue since 20:45 UTC. HOME-2776 is built: one commit on
`t3/viewer-review-notes` with the three repairs of the page script. Its pull
request opens when #11068 is on `main`.

| Entry | Work | Size |
| --- | --- | --- |
| S66 | Token block, 14 px floor, visible focus, a test page with invented answers | Small |
| S67 | Plain words, the true channel filter, the bars go, the last change on the root page | Small |
| S68 | Reasons for a failure, "Try again", the ended sign-in, the `noscript` sentence | Small |
| S69 | The block tool gives a page with a strict policy its marks and the script of kit pieces as files (HOME-2760). A new kit piece only if the console finds a gap in the living kit | Small |
| S70 | The server page as a console: head, tabs, tools that stay, rows that open (HOME-2762) | Medium |
| S71 | The address and Back (HOME-2765). The words of a search and the text of a name live in the history entry of the tab. A question is in neither | Medium |
| S72 | Days and Names as rows (HOME-2766) | Small |
| S73 | "Try a question" as a tool (HOME-2767). The field of each other tab says what it finds | Small |
| S74 | The root page as a list (HOME-2768). The row of the viewer leaves the Drift table of `docs/visuals.md`. A row has no mark before S76 | Small |
| S75 | The store filters one channel of the scope (HOME-2770). Security review | Small |
| S76 | Survey fonts, and a mark for the root page, by exact paths at the edge. Only after a look at the live page. Security review | Small |
| S77 | The kit gets the forms that the console proved, and the viewer names them in its block (HOME-2763): the four of ruling 2, a view under a tab with no second heading, a day as the tag of a row, tabs that wrap on a narrow page, a line with its state and no heading, and room for long facts. Each form is a new piece file, or it joins a piece that only the viewer reads, so the block of each other reader stays byte-equal. After #11068. Step 1 is in work since 21:15 UTC on 2026-12-26: a mapping of each rule of the viewer to its place, with no change in the repository. A form whose home is a piece that another reader holds waits for S78 | Small |
| S78 | The letter of a sheet as a value of the markup (the React part sets it by script today, so a first HTML says "Sheet A"). The `page` grammar changes, so each block with `page` is written again: the broker login page, the join page, the runbooks, the React package and the viewer. It also takes each form of the console whose home is such a piece. No ticket yet | Small |

**What no entry changes:** which servers exist, who reads which server, the
admin paths, what a member sees, the rule "no list of open channels, no page",
no names for a member, the paths at the edge (before S76), the policy and the
other headers, that the viewer only reads, the limit of questions, the size
limits, no search words in a log, and that a row is text and never HTML. The
text of a memory stands only on the server page. No view joins two servers,
exports, or keeps a memory in the storage of the browser.

**For Joe, with no need to answer:** members can try a question today, and
each run costs a model call from a shared limit. The fit keeps that. The page
tells a member nothing about how to correct a memory, because the viewer
cannot change one.

**Not verified:** the live pages and real data, the order of the lists of the
store, the meaning of two kinds, and what the edge answers to the script
after the sign-in ends. S68 confirms the last one after its rollout.
