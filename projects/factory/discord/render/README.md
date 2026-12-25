# factory-discord-render

POST a raw Vega-Lite JSON document to `/vega-lite`, UTF-8 Mermaid source to
`/mermaid`, an SVG document to `/svg` or a table to `/table` on port 8080. A successful request
returns `image/png`. Requests over 65,536 bytes receive HTTP 413. External
inputs, unsupported specs and outputs over 4096 pixels on either side receive
HTTP 422. A conversion killed at the five-second deadline receives HTTP 504.

```mermaid
flowchart LR
  M[Mermaid source] -->|mmdr, house theme| S[SVG]
  V[Vega-Lite spec] -->|vl-convert vl2svg, house config| S
  U[SVG from the agent] --> S
  T[Table JSON] -->|src/table.rs| S
  S -->|vl-convert svg2png| P[PNG]
```

A table is `{"columns": [...], "align": ["left"|"center"|"right", ...],
"rows": [[...], ...]}` with 1 to 12 columns, at most 100 rows and 1000
characters a cell. The renderer draws it itself: one line under each row,
cells that wrap at 300 px, and escaped text, so the drawing refers to
nothing outside it. The bridge sends each Markdown table in an answer here,
because Discord shows no Markdown tables. A table it cannot draw, or one
past the four-image limit, becomes an aligned monospace table in a code
block. Memory keeps the table as Markdown.

The drawing step has 3 seconds and the raster step has 2 seconds. A table
or an agent's SVG has no drawing step, so its raster step has 5 seconds.

Discord fits an image into a box about 550 CSS pixels wide on desktop, and
about 390 points wide (3 device pixels a point) on a phone. A PNG needs about
1,200 to 2,000 pixels of width to stay sharp there and in the full-size view.
So the raster scale is 2048 divided by the drawing's width, at least 2 and at
most 8, and neither side of the PNG passes 4096 pixels. The two-bar chart
`goldens/bar.png` is 912 by 2264 pixels; at 2x it would be 228 by 566. An
agent's SVG with no viewBox and not both a width and a height
keeps the 2x scale, because resvg sizes it to its content.

The house theme keeps chart text at 14 pixels or larger. Bosun's prompt
(`systemPrompt` in `projects/bosun/chart/values.yaml`) asks for drawings about
600 pixels wide and top-to-bottom Mermaid chains, because a 1,800-pixel-wide
flowchart shrinks to a third of its size in Discord.

## House theme

The renderer applies one theme to every image. The agent cannot replace it.
Chart storytelling and diagram restraint follow `docs/visuals.md`; this
renderer enforces the fixed opaque-white ground for Discord's light and dark
themes.

- The colours, fonts and shapes are those of Survey. `src/theme.rs` embeds
  three files that the token source
  ([`projects/shared/design-system/`](../../../shared/design-system/README.md))
  generates, so a change starts there. No colour stands in `src/`.
- `mermaid.json` is the mmdr config. Mermaid source cannot carry its own
  theme: the renderer refuses `%%{` directives and front matter.
- `vega-lite.json` is merged over the chart's own `config`. House keys win;
  other keys of the chart stay. The renderer removes a top-level `background`.
- `tokens.flat.json` has the colours of tables and of marked nodes, in their
  light values.
- A chart has three hues and grey: red for the first series, blue for the
  second, green for the third and grey for each later one. Vega-Lite sorts the
  series by name, so a chart sets `"sort": null` on its color encoding to keep
  the order of its data.
- A Mermaid node takes the class `focal` (red) or `compare` (blue), for
  example `A:::focal`. The renderer adds the two `classDef` lines to a
  flowchart, state diagram or requirement diagram that names one of them.
- Every image has an opaque white background, so it reads on Discord's dark
  and light themes.

mmdr 0.3.1 has no setting for the corner radius of a node. It also picks its
own colours for a gantt chart. A pie has the colours of a chart: the fourth
slice and each later one are grey.

| Font | Version | Use |
| --- | --- | --- |
| Source Sans 3, weights 400, 500 and 600 | 3.052 | Text, labels and tables |
| Source Serif 4, weight 600 | 4.005 | Chart titles |
| Noto Color Emoji | 2.051 | Emoji |
| DejaVu | 2.37 | Fallback for other glyphs |

Both engines read `fonts.conf`, which the image has at `/etc/fonts/fonts.conf`.
It names the three font folders in the order of the fallback, so an emoji comes
from Noto before DejaVu. Source Sans 3 draws a glyph that it has itself, in the
colour of the text: that includes U+2714, U+2611, U+2764, U+2615, U+1F512,
U+1F4A9 and U+1F916.

The engines remove the quotes from a font list, and usvg then refuses the name
`Source Sans 3`, because of the digit. So `src/theme.rs` gives them the generic
names `cursive` and `fantasy`, and `fonts.conf` maps these to the two house
fonts. `fidelity_test` compares that map with the theme.

## Engine choice

On 2026-11-27 mmdr 0.3.1 was compared with mermaid-cli 12.2.0 (headless
Chrome, ELK layout) on a 15-node flowchart with two decisions and loop-backs,
a sequence diagram and a small flowchart. ELK gave no clearly better layout:
it also routed the long loop-back around the whole chart and added stair-step
edges. Per diagram, mermaid-cli took about 1.1 s and 130 MB against mmdr's
0.4 s and 17 MB, and it needs a browser in the image. The renderer keeps
mmdr. The PR that added the house theme shows the comparison images.

Known mmdr limit: a chained edge after a labelled edge
(`B -- no --> D[Render] --> C`) prints `D[Render]` as text. Write one edge
per line.

## Fidelity suite

`fidelity_test` unpacks the image and starts its server on a free loopback
port, with the engines, the C library and the fonts of the image. It posts
every `goldens/*.mmd` and `goldens/*.json` and compares the result byte for
byte with the PNG of the same name. A failure names each PNG that differs. It
also fails for a hex colour in `src/` outside the unit tests, and for a theme
font that the image does not ship. Run it hosted:

```bash
ci test -- //projects/factory/discord/render/...
```

To take new goldens, run this from the repository root. The hosted run takes
your uncommitted changes with it. It writes each PNG that differs, or that a
new case does not have yet, into `goldens/`:

```bash
source bazel/tools/ci/runner-resources.env
log="$(mktemp)"
bb remote --os=linux --arch=amd64 --container_image="$CI_RUNNER_IMAGE" --script='./bazel/sync/sync-all.sh
bazel test //projects/factory/discord/render:fidelity_test --config=ci \
  --remote_download_regex=".*/test.outputs/.*" || true
cd bazel-testlogs/projects/factory/discord/render/fidelity_test/test.outputs
echo PNG-BEGIN; tar -cz --mode=0644 *.png | base64; echo PNG-END
' | tee "$log"
sed '1,/PNG-BEGIN$/d; /^PNG-END/,$d' "$log" | base64 -d |
  tar -xz -C projects/factory/discord/render/goldens
```

When no PNG differs, the run has no `test.outputs` folder, and the last command
fails without a change. Look at each new PNG before you commit it.

`python3 fidelity.py http://localhost:8080` runs the same cases against a
running service.

Six Mermaid fixtures come from mermaid-rs-renderer's basic conformance cases;
`busy.mmd` is a 15-node flowchart with an emoji label, `marked.mmd` has one node
of each class, and `six-slices.mmd` is a pie with three grey slices.
`five-series.json` and `titled-bar.json` show the series colours and the title
face. `capabilities.table.json` (posted to `/table`) is a
capability matrix with emoji, and `symbols.table.json` pins the order of the font
folders. Review the images when you change the engines, fonts or theme.

The Bazel target `//projects/factory/discord/render:image` packages the Rust
server, native engines, fonts and theme. The published factory chart pins
its digest and deploys the service with the bridge, in the bridge namespace.
A Cilium deny rule also covers the cluster's baseline DNS allowance.
