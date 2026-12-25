# Page checks

This library opens one HTML page in headless Chromium and measures it. It
returns the faults and, when asked, one screenshot for each state. No page
build and no service calls it yet. Its own test runs in PR CI.

```mermaid
flowchart LR
  caller[Test or command] -->|HTML and policy header| server[Loopback server]
  server -->|page and policy header| page[Page in Chromium]
  page -->|libraries under /_lib/| lib[Local folder]
  page -->|each other request| refused[Refused and reported]
  page -->|measurements| report[Faults and PNG files]
```

There are four states: 390 by 844 px (a phone with touch) and 1360 by 900 px,
each in light and dark. The device scale is 1. Reduced motion is on.

## Check a page by hand

The command needs Node 24 and the two packages of `package.json`. Run
it from this folder:

```bash
pnpm install
node cli.mjs page.html out --lib libs --font "Inter Variable"
```

It writes `390-light.png`, `390-dark.png`, `1360-light.png`, `1360-dark.png` and
`report.json` to `out`, and it prints one line for each fault.

| Option | Meaning | Default |
| --- | --- | --- |
| `--lib <folder>` | The files that answer `https://artifact.jomcgi.dev/_lib/` | No file |
| `--font <family>` | A font family that must load. Repeat it for more | None |
| `--tick <selector>` | The axis tick labels | `.tick` |
| `--policy <file>` | A file with the policy header | `artifacts.contentSecurityPolicy` of the [edge values](../../../home-cluster/platform/edge/chart/values.yaml) |

| Exit code | Meaning |
| --- | --- |
| 0 | The page has no fault |
| 1 | The page has a fault |
| 2 | The page was not measured: a bad argument, a missing file or a time limit |

`PAGE_CHECK_BROWSER` is the path of a browser to use. Without it, the browser
from the npm archive of `@sparticuz/chromium` runs. Nothing downloads a browser.

## Call the library

```js
import { checkPage, faultLine } from "./check.mjs";

const { faults, screenshots } = await checkPage(html, {
  policy, // the Content-Security-Policy header value; required
  libDir: "libs",
  fonts: ["Inter Variable"],
  screenshots: true,
});
for (const fault of faults) console.log(faultLine(fault));
```

- `tick` has the same meaning as the option of the command.
- `timeout` is the limit for each state in milliseconds. The default is 30,000.
  A page that passes it makes `checkPage` reject.
- `browser` is a browser from `launchBrowser` in `browser.mjs`. Give it to check
  more than one page. Without it, each call starts and stops its own browser.
- `artifactPolicy` in `policy.mjs` reads the policy from the text of the edge
  values file.

A Bazel test adds `//projects/shared/design-system/check` to its `data`.

A fault has these fields:

```json
{
  "check": "type-floor",
  "state": { "width": 390, "theme": "light" },
  "element": "p.note \"First words of the note\"",
  "value": "13 px",
  "limit": "14 px",
  "count": 3
}
```

`count` is the number of elements with the same tag, classes and value.
`element` names the first of them. A fault with no element of its own, such as a
script error, names `html`. The order is stable: by state, then by check, then
by place in the page. The last three checks sort by text.

## The checks

| Check | Measures | Limit |
| --- | --- | --- |
| `overflow` | The width of the root, and the sides of each visible element. A box that scrolls or hides its overflow holds its content | The width of the window |
| `type-floor` | The size of HTML text, SVG text, `::before` and `::after`, after transforms and the scale of a `viewBox` | 14 px. A tick label: 12 px |
| `touch` | Each control, at 390 px only. A label counts for its checkbox, radio button or file input. An inline link with other words in its block is no control | 44 by 44 px |
| `input-size` | The text size of each text input, select and text area | 16 px |
| `contrast` | Text against the colour that the page shows behind it. Each background colour and each opacity from the element to the root counts, so a translucent layer and a box that fades with its text count too. In a drawing, an opaque shape under the centre of the text is the ground | 4.5:1. From 24 px, or 18.66 px bold: 3:1 |
| `dead-space` | The tallest band of rows with one flat colour in the full page, at 390 px only | 211 px |
| `clipped` | Text that a box hides, and SVG text past the edge of its drawing | No part cut |
| `fonts` | Each family that the caller names has a loaded face | Loaded |
| `console` | Script errors and console errors | None |
| `csp` | Violations of the policy | None |
| `network` | Requests that the library did not serve | None |

## What it does not measure

- It has no screen reader test. It does not check names, roles, reading order or
  keys.
- It runs only in headless Chromium. Safari, Firefox and a real phone can differ.
- It measures the page as it opens, after the load event, the fonts and two
  frames. It opens no menu, tab or `details` element, and it scrolls nothing.
- It does not look into frames, shadow roots, canvas drawings or images.
- `contrast` does not see a gradient, a background image, a blend mode or a
  filter. It uses the background colours behind them. It does not see an HTML
  element that lies behind the text only by position. It does not measure
  placeholders.
- `touch` does not measure the space between two controls.
- `clipped` does not see `clip-path` and masks. It ignores the room above the
  capitals and below the descenders of a line.
- `dead-space` ignores the rest of the window under a page that is shorter than
  the window.
- Text in a box of 1 px or less is for a screen reader or in a closed fold, so
  no check measures it.

## Tests

`ci test -- //projects/shared/design-system/check/...` runs the browser test on
BuildBuddy. The test takes the policy from the edge values file. It checks one
page with no fault and one page for each planted fault in `fixture.mjs`. A new
check needs a planted fault.

## Relation to the site check

`browser.mjs` and the request and error handling in `check.mjs` are adapted
copies from `projects/jomcgi-site/check/browser.mjs`. That module reads site
data, so an import would bring the site into this package. The site can move to
this library in phase 3 of the design system work.
