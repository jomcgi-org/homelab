# Page checks

This library opens one HTML page in headless Chromium and measures it. It
returns the faults and, when asked, one screenshot for each state. The tests of
the kit and the
[page check of jomcgi.dev](../../../jomcgi-site/README.md#house-page-check-home-2653)
call it, and the [render gate](../../../factory/discord/gate/README.md) puts it
behind HTTP. Its own test runs in PR CI.

```mermaid
flowchart LR
  caller[Test or command] -->|HTML and policy header| server[Loopback server]
  server -->|page and policy header| page[Page in Chromium]
  page -->|libraries under /_lib/| lib[Local folder]
  page -->|each other HTTP or WebSocket request| refused[Refused and reported]
  page -->|WebRTC peer connection| inert[Inert object, reported]
  page -->|prefetch or preconnect| proxy[Proxy address where nothing listens]
  page -->|measurements| report[Faults and PNG files]
```

There are four states: 390 by 844 px (a phone with touch) and 1360 by 900 px,
each in light and dark. The device scale is 1. Reduced motion is on. The library
measures the end state: it finishes each CSS and web animation first, and it
cancels one that has no end.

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
- `screens` is a number. The result then has `screens`: the page of each state,
  cut into pictures of one window from the top, at most this many. Each has
  `width`, `theme`, `index`, `of` (the windows of the page) and `png`.
- `timeout` is the limit for each state in milliseconds. The default is 30,000.
  A page that passes it makes `checkPage` reject.
- `now` is the time that the page reads, as a `Date`, a number or a text such as
  `2026-12-22T09:08Z`. Its timers run as usual. Without it the page reads the
  clock of the machine.
- `browser` is a browser from `launchBrowser` in `browser.mjs`. Give it to check
  more than one page. Without it, each call starts and stops its own browser.
- `artifactPolicy` in `policy.mjs` reads the policy from the text of the edge
  values file.

When a state fails, the error has its `state`, and a `result` with the states
before it. When the page is the reason, `check` names it: `time-limit`,
`navigation` (the page left its address or loaded again) or `crash`. The `name`
of the error is `TimeoutError` after a time limit.

A page cannot fill the result with its texts. `BOUNDS` in `check.mjs` has the
numbers:

- Each text in a fault has at most 500 characters.
- A state keeps 50 different console messages, 50 policy violations and 50
  refused addresses. One more fault of that check has the count of the rest.
- A result has at most 200 faults. One more fault, `too-many-faults`, has the
  count of the rest.
- A picture has the width of the window and at most 30,000 px of the height.

A Bazel test adds `//projects/shared/design-system/check` to its `data`.

### The picture of the phone

Chromium draws a picture that is higher than its window without the touch
screen, so `hover: none` and `pointer: coarse` do not match in it. So on the
phone, the window gets the height of the page for one picture, and then its own
height again. The screenshots, the `screens` and `dead-space` use that picture.

These pages keep a picture without the touch styles:

- A page that changes its height with the window, such as one with `vh`. The
  window grows once, and the library does not follow the page.
- In `checkPage`, a page that is wider than the window or higher than 30,000 px.
  Its window does not grow.

`checkPage` first takes the picture without the touch styles and collects the
faults of the checks from `console` on. So an image or an error that only the
higher window brings is no fault.

### A page with files of its own

`checkPage` takes one HTML text and refuses each file that is not a library.
`checkUrl` measures a page that needs more: a built site with its own scripts,
fonts and data. The caller runs a server, and the headers of that server have
the policy.

```js
import { checkUrl } from "./check.mjs";

const { faults, screenshots } = await checkUrl("http://127.0.0.1:8080/blog", {
  answer: (url) => (url === BEACON ? { status: 200, body: "" } : null),
  ready: (page) => page.locator(".post").first().waitFor(),
  maxFaults: 5_000,
  screenshots: true,
});
```

The checks, the states, the result and the options `fonts`, `tick`,
`screenshots`, `screens`, `timeout`, `now` and `browser` are those of
`checkPage`. These parts differ:

- The server answers each request to its own origin. A file that it does not
  have is a `console` fault with the address.
- `answer` gets the address of each other GET request. It returns `status`,
  `headers` and `body`, or `null`. After `null` the request is refused and
  reported.
- `ready` gets the Playwright page after the load event. The library measures
  when it resolves, so a page can load its data first. The time limit of the
  state includes it.
- `maxFaults` replaces the bound of 200 faults.
- The checks from `console` on also have the faults that the higher window of
  [the picture of the phone](#the-picture-of-the-phone) brings.
- The window of a page over 30,000 px grows to the height of its picture.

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
by place in the page. The checks from `console` on sort by text.

`broken-word` gives one fault for each element. Its `value` is the first broken
token, and its `count` is the number of broken tokens.

## The checks

| Check | Measures | Limit |
| --- | --- | --- |
| `overflow` | The width of the root, and the sides of each visible element. A box that scrolls or hides its overflow holds its content. A box that is partly outside is a fault | The width of the window |
| `type-floor` | The size of HTML text, SVG text, `::before` and `::after`, after CSS `zoom`, transforms and the scale of a `viewBox`. `<sub>` and `<sup>` have 13.3 px in 16 px text by default and fail, so the kit must set their size | 14 px. A tick label: 12 px |
| `touch` | Each control, at 390 px only. A label counts for its checkbox, radio button or file input. A smaller box passes when a hit test finds the control on all four sides of a 44 px target around its centre, so the area of a `::before` or `::after` counts, and the part that a neighbour covers does not. A link with `display: inline` and other words in its block is no control. An `inline-block` link in a sentence is a control | 44 by 44 px |
| `input-size` | The text size of each text input, select and text area | 16 px |
| `contrast` | Text against the colour that the page shows behind it. Each background colour and each opacity from the element to the root counts, so a translucent layer and a box that fades with its text count too. In a drawing, each filled shape under the centre of the text counts too, also for HTML in a `foreignObject` | 4.5:1. From 24 px, or 18.66 px bold: 3:1 |
| `dead-space` | The tallest band of rows with one flat colour in the full page, at 390 px only | 211 px |
| `clipped` | Text that a box hides, and SVG text past the edge of its drawing | No part cut |
| `broken-word` | HTML text with a line break inside a number, or between two letters or digits of a word. A number has separators, a sign or a unit sign, such as "18,402" or "−4.5%". Digits that only signs join are one number too, such as the date 2026-12-25, the range 15–21 or the part 22/30. In a word, a break after a hyphen or a slash, at a soft hyphen, at a `wbr` element or at a hyphen that the browser adds is no fault. In a number, only a soft hyphen, a zero-width space or a `wbr` element makes a place for a break | A number: no break. A word of 20 characters or fewer: no break. A longer word, such as a URL, can break |
| `fonts` | Each family that the caller names has a loaded face | Loaded |
| `console` | Script errors and console errors | None |
| `csp` | Violations of the policy | None |
| `network` | Requests that the library did not serve, and WebRTC peer connections | None |
| `popup` | Windows that the page opens. The library closes each one | None |
| `page-height` | The height of the page. A higher page has no `dead-space` check | 30,000 px |

These parts of a page are exempt:

| Check | Exempt | Reason |
| --- | --- | --- |
| `contrast` | Text in a control that is `:disabled` or `aria-disabled="true"` | WCAG exempts an inactive control |
| `contrast` | HTML and generated text with no letter and no digit | It is decoration, such as a separator |
| `broken-word` | Text in an SVG | It does not wrap |
| `broken-word` | A break between two signs of Chinese, Japanese, Korean, Thai, Lao, Khmer or Burmese | A line can break there |
| `overflow`, `touch`, `broken-word` | A box wholly left of the page or above it, and a fixed box wholly outside the window | No scroll can show it: a skip link or a closed drawer |
| `dead-space` | A page that is at most 16 px taller than the window | No reader scrolls past a gap. The 16 px are the default margins of the body |
| All but `fonts` and the checks from `console` on | A box of 1 px or less, and what is in it | It is for a screen reader or in a closed fold |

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
  placeholders. It gives no result for transparent text on a background that
  `background-clip: text` cuts to the letters, such as gradient text.
- `touch` does not measure the space between two controls.
- `clipped` does not see `clip-path` and masks. It ignores the room above the
  capitals and below the descenders of a line.
- `broken-word` reads one text node at a time. It does not see a break inside a
  word that has an element in it, in a form field or in generated text. It does
  not see a break beside another sign, such as after the dot of `kit.css`, or a
  break in text that a transform turns by 90 degrees.
- A browser breaks the date 2026-12-25 after a hyphen. `white-space: nowrap`, or
  a word joiner (U+2060) after each hyphen, keeps it on one line.
- The browser has no hyphenation dictionary. A word that `hyphens: auto` divides
  for a reader can break without a hyphen here, and then it is a fault.
- Chromium does not break a path after a slash by itself. A `wbr` element after
  the slash lets it break there.
- An animation that a script draws frame by frame has no end that the library
  can find. The library measures it where it is.

## Tests

`ci test -- //projects/shared/design-system/check/...` runs the browser test on
BuildBuddy. The test takes the policy from the edge values file. It checks one
page with no fault, and one page for each planted fault and each good page in
`fixture.mjs`. A new check needs a planted fault. Each value in `LIMITS` has a
case on both sides.

## Relation to the site check

`browser.mjs` and the request and error handling in `check.mjs` are adapted
copies from `projects/jomcgi-site/check/browser.mjs`. That module reads site
data, so an import would bring the site into this package. The site can move to
this library in phase 3 of the design system work.
