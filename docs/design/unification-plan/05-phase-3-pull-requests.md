# Phase 3: the sites, as small pull requests

Read on 2026-12-25 from `origin/main` at `06ead15ac3`. Line numbers are from
that commit. The pull requests of this phase are S01 to S33, and five that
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
- **Hindsight viewer: `house-3` from its own host.** The viewer runs from the
  connector image. That image already holds each library file and font in
  `/usr/share/bosun-libs` (`projects/factory/connector/image/BUILD`, layer
  `libs_layer`). The viewer can serve them under `/_static/`. Its CSP allows only
  its own host (`hindsightview/server.go:24`), so this needs no CSP change.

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

#### S07. Add Compare in React and finish the catalog
- **Problem:** The plan names Compare as a shared component. No page shows all pieces in both bindings.
- **Goal:** One catalog page holds each React piece beside its plain form.
- **Changes:** `Compare` in the package, and a catalog page that the browser test reads.
- **Done when:** the catalog lists each export; an export without an entry fails; Compare reads well at 390 px; the picture comparison passes.
- **Depends on:** S06. **Parallel with:** S08 to S31. **Size:** medium. **Live change:** none. **Gated:** none. No site page needs Compare today, so this can come last in the track.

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

#### S10. Load the Survey type and corners on jomcgi.dev
- **Problem:** The site uses Inter and corners of 3, 6 and 10 px. Its guide states two text floors (`DESIGN.md:21` and `85`).
- **Goal:** Survey type, 2 px corners and one floor of 14 px.
- **Changes:** Put the four font files in `src/assets/fonts/` and test their hashes against `projects/factory/discord/libs/sri_test.py`. Change `palette.css:1-9`, `58-62` and `96-99`, and `DESIGN.md`. Keep `--font-family-diagram` and `--font-family-home`. The title and the section head are Source Serif 4, and each other text is Source Sans 3. The bytes of a font file come only from the address that its repository rule pins. The hardware unit of the home page is a drawing: it keeps its shapes, with radius names of its own if it reads a `--radius-*` name today.
- **Done when:** no page loads Inter; each page stays under its budget; no title breaks inside a word at 390 px; the `text floor` list of S02 is shorter; picture check of all main pages.
- **Depends on:** S09. **Parallel with:** S20 to S30. **Size:** medium. **Gated:** none. The tracker has it as HOME-2694.

#### S11. Show the data states of /factory with the shared part
- **Problem:** `NotAvailable` and `LoadNotice` (`parts.tsx:49-71`) are local forms. Neither gives the age of the data.
- **Goal:** Each part of `/factory` says what is missing, why and what to do.
- **Changes:** Replace both in `Issue.tsx`, `Overview.tsx`, `Pages.tsx` and `Work.tsx`. Delete the local forms.
- **Done when:** a test removes each data file and reads the reason; "Try again" keeps the reader's place; picture check of an empty and a failed page.
- **Depends on:** S06, S10. **Parallel with:** S13 to S19. **Size:** medium. **Gated:** none.

#### S12. Bring the /factory charts to the chart rules
- **Problem:** The charts predate the chart rules of the guide. They need direct labels, a unit and a claim.
- **Goal:** A reader learns the point of each chart without a legend.
- **Changes:** `factory/Charts.tsx`, `factory/BurnUpPlot.tsx`, `DashboardChart.tsx` and `DashboardPlot.tsx`, with the `--data-*` names.
- **Done when:** three hues or fewer in each chart; each has a title with its claim, a unit and a table; tick text is 12 px or more after scaling; picture check.
- **Depends on:** S10. **Parallel with:** S11, S13 to S19. **Size:** medium. **Gated:** none.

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
- **Changes:** Add a three-step ramp from the focal hue to `tools/emit.mjs`. Use it in `stars.css:88-94`. Do not touch the map style.
- **Done when:** the three steps differ in lightness in both themes; each step has its word or number; `stars_browser_test` passes; picture check of `/stars`.
- **Depends on:** S01, S02 and the merge or close of #10824. **Parallel with:** all of track B. **Size:** small. **Gated:** none.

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

#### S19. Raise the small text of the home page
- **Problem:** `home.css` has seven rules under 14 px. The exception for the hardware unit covers its colours, not its text size.
- **Goal:** The home page meets the text floor and keeps its unit.
- **Changes:** `home.css` only.
- **Done when:** no text under 14 px; the `--home-*` lines have no diff; `home_browser_test` passes; picture check of `/`.
- **Depends on:** S10. **Parallel with:** S11 to S18. **Size:** small. **Gated:** none. **Collides with:** unpushed work on "the landing page", if that means this page. The tracker has it as HOME-2695.

#### S34. Redraw the home page as a Survey sheet
- **Problem:** The hardware unit of the home page has its own colours, fonts and shapes, and it no longer fits the other pages. Joe chose a redraw that keeps the interactions (decision 4 of section 6b).
- **Goal:** The home page is the title sheet of the site in the Survey look. It keeps the readout, the press, the clock, the portrait and the scheme switch.
- **Changes:** `home-page.tsx`, `home.css`, `home-data.ts` and their tests. `palette.css` loses the `--home-*` names and gets the times and curves of the kit, with a test that compares them. `docs/visuals.md` loses the exception, and the shared token tools lose its line.
- **Done when:** no `--home-*` name is left; no text under 14 px, and each control takes a tap in 44 px on a phone; the title block answers a row in the frame of the input, with a mouse and with keys; a finger that scrolls shows no ink; picture check of `/` at 320, 390 and 1360 px in both schemes; Joe has judged the page on `next.jomcgi.dev`.
- **Depends on:** S19. **Parallel with:** S11 to S18. **Size:** medium. **Gated:** it lands after the second promotion of `jomcgi.dev`, and `jomcgi.dev` gets it only after Joe's look on `next.jomcgi.dev`. The tracker has it as HOME-2699.

#### S32. Make the issue grid of /factory the unit plot
- **Problem:** The story opens with one square for each of 1,367 issues. On a phone the grid is about 1,000 px high, and it grows with its list. Joe chose a bounded grid that answers a touch (D20).
- **Goal:** The grid has a greatest height. A square answers a press with its issue, and a held issue shows its linked issues.
- **Changes:** A React form of the unit plot of P2-24 in the shared package, and its use in `web/src/factory/`. The four counts become the key of the plot. Delete the square code of the grid in `factory/page.css` and the names `--factory-review` and `--factory-stopped`.
- **Done when:** the grid is 260 px high at most at 390 px, and 130 px at 1360 px; a square is 6 px or more; a list that does not fit scrolls from its newest end; a press holds an answer, and four things release it; the keyboard reaches each square; picture check of `/factory` with 1,367 and with 20,000 issues.
- **Depends on:** S08, S10, P2-24. The thread also needs answer b3. **Parallel with:** S11 to S19. **Size:** large. Ship the bound and the hold first, and the thread second. **Gated:** none. **Collides with:** unpushed work on the public storyboard.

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
- **Problem:** `app.css:2-33` is a hand copy. Two rules remove the focus outline (lines 230 and 720).
- **Goal:** House colours, a visible focus and 14 px text.
- **Changes:** A marked roles block in `static/app.css`, 2 px corners, and the 33 small text rules raised to the floor. No new layout.
- **Done when:** no hex outside the block; no `outline: none`; `hindsightview_test.go` passes; picture check of the index, one server and one search, with invented data.
- **Depends on:** S04. **Parallel with:** S21 to S23, S26 to S30. **Size:** medium. **Gated:** none. **Live change:** `hindsight.jomcgi.dev`. Revert.

#### S25. Use house-3 pieces in the Hindsight viewer
- **Problem:** The viewer has its own cards, chips, bars and notices. A long memory list is hard to scan on a phone.
- **Goal:** The lists and states use the pieces of the kit.
- **Changes:** Serve `house-3.css`, `house-3.js` and the fonts from the library folder of the image under `/_static/`. Use rows, meter and data states in `app.js` and the templates. The script builds parts late, so it must set the states itself. The index route allows members only `/_static/app.css` (`hindsight-route.yaml:85-91`). Open each new static file by its exact path, and no data path.
- **Done when:** a member of one server gets each static file and no data of another server, by test; a missing library folder gives plain, readable pages; loading, empty and failed states show a reason; picture check.
- **Depends on:** S24, P2-19. **Parallel with:** S21 to S23, S26 to S30. **Size:** medium. If the route change needs a long review, ship it first. **Gated:** none, but the edge rules of `projects/home-cluster/platform/REVIEW.md` apply. **Live change:** `hindsight.jomcgi.dev`. Revert.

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

S07 follows S06. S15 needs S01, S02 and the end of #10824. S13 also needs S05.
S32 needs S08, S10 and P2-24. S34 needs S19.

Server pages and Grimoire:

```mermaid
flowchart LR
  S04[S04 blocks] -->|gives style block| SMALL[S21, S23]
  S04 --> S04B[S04b block marks]
  S04B -->|gives a block with no image| S22[S22 join page]
  S04 -->|gives roles| S24[S24 Hindsight tokens]
  S24 --> S25[S25 Hindsight pieces]
  P19[P2-19 house-3] -->|gives files| S25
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
| Maps and the effort ramp of hikes | `web/src/palette.css:104-108`, `stars-map.tsx`, `hikes/` | S15 changes the list only, not the map |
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
   the same roles and pieces from the same source. The Hindsight viewer serves
   `house-3` from its own image.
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
   look is the only change later; once after S08 to S10 and S19; once after
   the other pages. Before each promotion it reads what else
   `next.jomcgi.dev` holds. Work of another session with an open decision of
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
   the exception "Home page hardware unit" and ruling 8 of S10. The second
   promotion happens before S34 is on `main`. The third promotion takes S34
   to `jomcgi.dev` only after Joe has judged the page on `next.jomcgi.dev`.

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
| A site change merges and nobody promotes it, so production falls further behind | Question a7 sets two promotions, each with a picture check |
| The first promotion also carries more than 100 older chart versions | Promote the present stage once before S08, so the look is the only change |
| Survey text is wider or taller than Inter and breaks a title on a phone | S10 checks each page at 390 px for broken words and overflow |
| A kit class name meets an old rule of a page | The adopting pull request deletes the old rule, and a component loads its CSS only where it is used |
| A shared role name has another value in an old file, such as `--ink` in the corpus | S29 replaces the old block in one change and keeps one alias list |
| The runbook page breaks and an operator has no steps in an incident | The style is in the page, with no other host, and tests cover the page without live data |
| A style change opens a data path of the Hindsight viewer to the wrong member | S25 opens exact static paths only, with a test for each group |
| Two Astryx versions render the shared package in different ways | S05 tests the package with both pinned versions |
