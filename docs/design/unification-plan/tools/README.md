# Colour and gate toolkit

Run from `docs/design/unification-plan/` with Node 26 (system Node may be older). No packages to install.

```sh
node tools/selftest.mjs   # checks the colour maths and that each gate catches a bad value
node tools/solve.mjs      # seed-tokens.json -> tokens/tokens.json
node tools/gates.mjs      # tokens.json -> tokens/gate-report.{json,md}; exit 1 on a hard failure
node tools/emit.mjs       # tokens.json -> tokens/css, tokens/out, tokens/token-tables.md
```

The "before" report: `node tools/gates.mjs --baseline showcase-src/seed-tokens.json tokens/gate-report.seed.md`. It always exits 0.

```mermaid
flowchart LR
  seed[seed-tokens.json] -->|solve.mjs moves failing values| tokens[tokens.json]
  tokens -->|gates.mjs measures| report[gate-report]
  tokens -->|emit.mjs maps names| css[css, adapters, tables]
  guide[docs/visuals.md] -->|house.mjs checks claims| report
```

| File | Job |
| --- | --- |
| `colour.mjs` | Colour spaces, WCAG contrast, OKLab distance, Machado simulation, gamut fit, mix. |
| `checks.mjs` | The gates as data. Change a floor here only. |
| `search.mjs` | Nearest colour that a rule accepts; text colour for a plane. |
| `solve.mjs` | Repairs the seeds. |
| `gates.mjs`, `house.mjs` | The report, and the check of the published house claims. |
| `emit.mjs` | Showcase CSS, surface adapters, token tables. |

## How the solver chooses

1. It starts from the seed every time, so a run is repeatable. `revision` goes up only when the content changes.
2. It never moves a value of `ink` or `plate`, except plane text (`on*`) in `plate`. Those hues are owner-approved.
3. `manual` takes the listed Peach values.
4. For any other failure it takes the move that changes the fewest values, then the shortest OKLab distance: lightness first, then chroma, then hue within 6 degrees.
5. Plane text keeps the seed if it reaches 4.5:1. If not, it takes the direction's ink or paper, and pure black or white only when neither reaches 4.5:1.

To change a colour, edit the seed file and run the four commands. Do not edit `tokens/` by hand.

## Colourways

A direction can list `colourways` in the seed: each one replaces the data hues. Plate has no hues of its own, so its views are its four colourways. A direction that also sets `colourwaysWhen` keeps its own hues as the base view. Its stylesheet applies a colourway only where the root also matches that selector. Survey uses `[data-colours="project"]`.
