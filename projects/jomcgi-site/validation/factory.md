# Factory acceptance evidence

Local checks for HOME-224, PR #8197, on 2026-11-17 use Node 22.23.5,
pnpm 10.34.5 and locked dependencies. Remote Bazel checks run in PR CI.

## The storyboard is part of the site

The [registry](../web/src/pages.tsx) and [Vite entries](../web/vite.config.ts) build
a shell for each kind of address. [serving.test.tsx](../web/src/factory/serving.test.tsx)
checks each shell in Vite and in both file and Cloudflare order for
[_redirects](../web/public/_redirects). Unknown paths return 404.
[App.test.tsx](../web/src/factory/App.test.tsx)
hydrates each shell at an address of its kind, with no recoverable hydration errors.

| Route                          | Content                                                                                                              | Tests                                                                      |
| ------------------------------ | -------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| `/factory`                     | `StoryPage` in [Overview.tsx](../web/src/factory/Overview.tsx): claim, unit plot, way of an issue, pace, two lists  | [overview.test.tsx](../web/src/factory/overview.test.tsx)                  |
| `/factory`, a held square      | `useThread` in [thread.ts](../web/src/factory/thread.ts): the keys that an issue names, from its own record         | [thread.test.tsx](../web/src/factory/thread.test.tsx)                      |
| `/factory/work`                | `WorkPage` in [Work.tsx](../web/src/factory/Work.tsx): search, state, project and order in the address              | `views.test.tsx`, [work.test.tsx](../web/src/factory/work.test.tsx)        |
| `/factory/metrics`             | `MetricsPage`: three chapters with seven charts, and the shipped and merged definition                              | `measures.test.tsx`, `views.test.tsx`                                      |
| `/factory/experiments`         | `ExperimentsPage` in [Experiments.tsx](../web/src/factory/Experiments.tsx): key numbers, and a list with the target and the outcome in the address | [experiment-pages.test.tsx](../web/src/factory/experiment-pages.test.tsx), [experiments.test.tsx](../web/src/factory/experiments.test.tsx) |
| `/factory/experiments/HOME-900001-abc1` | `RunPage`: the pull request or the reason of the stop, the score of each metric, and each trial with the gate that dropped it | `experiment-pages.test.tsx`, [experiment-plots.test.tsx](../web/src/components/experiment-plots.test.tsx) |
| `/factory/goals/reading-list`  | `GoalPage`: claim, meter, scope chart and a count for each state                                                    | `overview.test.tsx`                                                        |
| `/factory/issues/DEMO-104`     | `IssuePage` in [Issue.tsx](../web/src/factory/Issue.tsx): standing, brief, history, context panel                   | `views.test.tsx`, [App.test.tsx](../web/src/factory/App.test.tsx)          |
| `/factory/sessions/demo-build` | `SessionPage` in [Session.tsx](../web/src/factory/Session.tsx): transcript, folded tools, inline diffs, turn index  | `views.test.tsx`, `App.test.tsx`                                           |

The table states the pages after the 2026-12-02 rebuild (HOME-1376). The
criteria below are the HOME-224 record; some test names in it have changed.

The [reader](../web/src/factory/data.ts) validates HOME-68 schema and hashes,
fetches `/data/factory/` on this origin and polls the manifest every 60 seconds.

## Criterion 1: fixture and contract tests

| Required case                            | Checkable assertion                                                                                                                                                                                                                                             |
| ---------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Every page renders from fixtures         | `App.test.tsx`, `hydrates the site's pre-rendered Factory shell from fixtures at %s`, checks all four headings and document titles. [schema.test.tsx](../web/src/factory/schema.test.tsx) checks every fixture, hash and cross-link.                            |
| Unknown stat placeholder                 | [data.test.tsx](../web/src/factory/data.test.tsx), `fills repeated, zero and fractional stats and uses a dash for unknown keys`, checks exact output.                                                                                                           |
| Malformed object preserves other content | `App.test.tsx`, `shows a malformed issue inline and keeps sibling issues visible`, requires `Issue DEMO-101 not available.` and the valid DEMO-104 link together.                                                                                               |
| Script-looking fixture text stays text   | `App.test.tsx`, `renders withheld turns, folded tool calls and inline diffs as text`, requires the literal `<script>alert("fixture")</script>` and no script element.                                                                                           |
| Axe on each page                         | [contracts.test.tsx](../web/src/factory/contracts.test.tsx) checks the four fixture routes in both themes, with chart tables and tool details open.                                                                                                             |
| CSP and palette                          | `contracts.test.tsx` rejects inline style elements and attributes and checks `style-src 'self'`. [contrast.test.tsx](../web/src/contrast.test.tsx) scans nested CSS and TypeScript, restricts colours to `palette.css`, and checks both themes' token contrast. |

[`web:test`](../web/BUILD) includes these tests and fixture inputs. Axe disables
`color-contrast` in happy-dom; token contrast has separate assertions.

## Criterion 2: the built Factory entry is within budget

Supplied HOME-224 criterion:

> `:budget_test` passes with the `/factory` entry inside the 150 KiB initial-JS budget.

From `projects/jomcgi-site/web`, `pnpm build` then `pnpm budget` exited 0
at `4585c387a275156fb4ca74958ac9dccb3c8a3160`.
Factory measured **110,848 bytes (108.3 KiB)** against **153,600 bytes (150 KiB)**.
[`web:budget_test`](../web/BUILD) and `pnpm budget` both pass `factory/index.html`
to [budget.mjs](../web/budget.mjs): missing, empty or oversized entries fail.
[budget.test.tsx](../web/src/budget.test.tsx) exercises these CLI failures and a pass.
The budget counts initial scripts and preloads; all 12 built entries passed.

GitHub reports [`pr-checks` successful at `c6ba6873d`](https://github.com/jomcgi-org/homelab/commit/c6ba6873d8d08e86babec65da63a158bc03606b7/status-details?popover=true)
([BuildBuddy run](https://jomcgi.buildbuddy.io/invocation/1548fbbd-ee34-4783-abe5-bee79401764b)). Its web source and tests match `4585c387a`.
The run log was unavailable here (`ENOTFOUND`); this records GitHub's reported status.

The [CI selector](../../../bazel/tools/ci/affected-targets.sh) returns `//...` because this PR changes BUILD files.
That includes `//projects/jomcgi-site/web:test` and
`//projects/jomcgi-site/web:budget_test`.

At `4585c387a`, `pnpm test` passed **258 tests in 15 files**; `pnpm typecheck` passed.
The three Factory artifact tests, `prerendered.mjs`, `marketplace.test.mjs` and seven Scotland artifact tests also passed.

## Scope and rollout

Against merge base `3539b94077e00547fad230e769fcf768d2b142cc`, `edge/routes.json`,
`chart/`, `deploy/` and `web/src/sections.ts` have no diff (criterion 3).
Factory remains `live: false`; HOME-213 supplies data and HOME-225 activates routes.
The goal and criterion 4 remain pending: after dev rollout, the delivery owner checks
`https://next.jomcgi.dev/factory` and `https://next.jomcgi.dev/factory/goals/x`
for HTTP 200 and the rendered shell: each section heading, with a quiet
placeholder while the snapshot loads and "not available" after a failure.
