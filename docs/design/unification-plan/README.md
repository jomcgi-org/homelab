# Design system unification plan

An assessment for one decision: which look and which architecture make all
agent-made content build from the same pieces. Drafted 2026-12-22 on branch
`t3/design-system-unification-plan`. It changes no production file.

The creative lead recommends direction 04, Manual. The
[reasons](02-aesthetic-directions.md#recommendation) and the
[open decisions](03-unified-architecture-plan.md#12-decisions-for-joe) are in
the two plan files.

## Read in this order

| File | Answers |
| --- | --- |
| [showcase.html](showcase.html) | What the ten directions look like, on four real pages, in light and dark, on a phone and a desktop |
| [02-aesthetic-directions.md](02-aesthetic-directions.md) | What each direction is, what it costs and which one to pick |
| [03-unified-architecture-plan.md](03-unified-architecture-plan.md) | How one token source, one piece kit and one block contract reach every surface, and what Joe must decide |
| [01-inventory-and-ux-audit.md](01-inventory-and-ux-audit.md) | What exists today, where it drifts and where it fails a reader |

`showcase.html` is one file of 1.8 MB. It loads nothing from the network. Open
it in a browser, or on a phone.

## Use the showcase

1. Open **View** and select **Ten directions**. You see the same page in each
   direction.
2. Select a direction, then go through the four pages: Report, Explainer,
   Decision and Console.
3. Change the theme, and set **Connection** to **Offline** on the Decision or
   Console page.
4. Mark each direction **Keep** or **Drop**. **Copy my picks** puts the list
   on the clipboard.

The address keeps the direction, page, theme and view, so a link opens the
same state.

## Supporting files

| Path | Holds |
| --- | --- |
| `tokens/` | The gated token file, the gate report, the per-direction stylesheets and the generated surface adapters |
| `tools/` | The colour maths, the gates, the solver and the generators ([README](tools/README.md)) |
| `showcase-src/` | The showcase source: pieces, the four content pages, one grammar file for each direction, the build and the checks. [SPEC.md](showcase-src/SPEC.md) is the brief. [HOOKS.md](showcase-src/HOOKS.md) is the contract between the pieces and a direction |
| `evidence/` | Screenshots of today's surfaces for the audit, and contact sheets of the showcase |
| `_research/` | The Roam, Chord and Rex research note, and the audit's raw notes |

The lineage of four directions comes from the
[design catalog](../README.md) in this folder's parent.

## Rebuild and check

Use Node 22 or later. `tools/` needs no packages.

```sh
node tools/selftest.mjs          # colour maths and gates catch known bad values
node tools/solve.mjs             # seed-tokens.json to tokens/tokens.json
node tools/gates.mjs             # gate report; exit 1 on a hard failure
node tools/emit.mjs              # stylesheets, adapters, token tables
node tools/doc-tables.mjs        # token tables inside 02-aesthetic-directions.md
node showcase-src/build.mjs      # showcase.html
node showcase-src/verify.mjs     # renders every direction, theme and width, and measures
```

`verify.mjs` needs a headless Chromium. `showcase-src/HOOKS.md` says where it
finds one.

`build.mjs` also writes `showcase-src/dist/showcase-artifact.html`. Publish
that file to a host that frames the page at a fixed size. It is the same
explorer, and it fills the screen that the host gives it.

To change a colour, edit `showcase-src/seed-tokens.json` and run the commands
in order. Never edit `tokens/` by hand.

## What the checks cover

| Check | Last result |
| --- | --- |
| Token gates: contrast of text, lines and fills, separation of the data hues, the hue rule, constancy across themes ([report](tokens/gate-report.md)) | 1,368 measurements, 0 hard failures, 0 warnings, 0 hue exceptions |
| Self-test of the colour maths and the gates | 259 of 259 checks pass |
| `verify.mjs`: overflow, 44 px targets, text size, contrast, dead space, fonts, the live block, reduced motion, same content | 178 states, 0 failures: 160 page states and 18 explorer states |
| Relative links and anchors in this folder | 45 checked, 0 bad |
| Mermaid diagrams | 7 of 7 parse and render |

What the checks do not cover:

- **Browsers.** Each render ran in headless Chromium. No run used Safari or
  Firefox, and no run used a real phone. The stylesheets use CSS nesting,
  `light-dark()` and `:has()`, so the showcase needs iOS 17.5 or later.
- **The repository formatter.** These files did not go through `ci lint`.
  `showcase.html` and `tokens/out/` are generated, so a PR must exempt them
  from the formatter or format the sources.
- **The live host.** The live block runs on a simulated host. No test used a
  real Roam session.

## Status of these files

These files are not a listed document type in
[docs/writing.md](../../writing.md). They support one decision. After Joe
decides, the lasting rules move to [docs/visuals.md](../../visuals.md), the
surface guides and HOME issues. This folder then leaves the branch, or stays as
a record if Joe wants one.
