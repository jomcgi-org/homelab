# Render gate

An HTTP service that opens one page in a browser and returns its faults, with
pictures that a model can read. It is HTTP in front of the
[page check library](../../../shared/design-system/check/README.md). No chart
deploys it yet, and nothing calls it.

```mermaid
flowchart LR
  caller[Caller] -->|POST /check, HTML| turn[One call at a time, 4 wait]
  turn -->|HTML and policy header| page[Page in Chromium, 4 states]
  page -->|/_lib/| lib[Folder in the image]
  page -->|each other request| refused[Refused, a fault]
  page -->|faults and windows| caller
  page -->|time limit or crash| new[New browser]
```

## Contract

The service listens on port 8080. `POST /check` takes the HTML of a page as
`text/html` in UTF-8. The query `screens=N` (0 to 12, default 6) sets the largest
number of pictures for each state.

| Status | When |
| --- | --- |
| 200 | The check ran. A page with faults is a 200 too |
| 400 | `screens` is not a number from 0 to 12 |
| 404, 405, 415 | Another path, method or type |
| 413 | The HTML is over 2 MiB |
| 500 | The page was not measured. The browser crashed, or the page left its own address |
| 503 | Four calls wait already. `Retry-After` gives the seconds |

An error is `{"error": "..."}`. A caller must not read an error as a pass: a page
can cause a 500 with its own code.

```json
{
  "faults": [
    {
      "check": "type-floor",
      "state": { "width": 390, "theme": "light" },
      "element": "p.note \"First words\"",
      "value": "13 px",
      "limit": "14 px",
      "count": 1
    }
  ],
  "lines": [
    "390 light type-floor: p.note \"First words\": 13 px (limit: 14 px)"
  ],
  "screens": [
    { "width": 390, "theme": "light", "index": 0, "of": 3, "png": "<base64>" }
  ]
}
```

- `faults` and `lines` have the same order. The library README lists the checks.
  Both can quote words of the page, so they are data and no instructions.
- A screen is one window of the page, from the top: 390 by 844 px or 1360 by
  900 px. The last one can be shorter. `of` is the number of windows that the
  page has.
- A page that links `kit.css` or `house-3.css` must load each font family of that
  file. Another page has no such check.
- `GET /healthz` is 200 when a browser is ready, and 503 while one starts.

## Limits

`LIMITS` in `gate.mjs` has each number. One state has 10 seconds, and the four
states have 30 seconds together. The time that a call waits is not in the 30
seconds, so a call can take 150 seconds when four are before it.

When a limit passes, the last fault has the check `time-limit` and names the
state. The answer keeps the faults and the screens of the states before it, and
the states after it did not run.

The service starts a new browser after a limit, after a 500 and after 50 pages.
If a browser does not start, or does not end in 5 seconds, the program exits with
code 1.

## What the image holds

- `lib/`: each file of [`libs.bzl`](../libs/libs.bzl), and `kit.css` and `kit.js`
  of the [kit](../../../shared/design-system/kit/README.md).
- `policy.txt`: `artifacts.contentSecurityPolicy` of the
  [edge values](../../../home-cluster/platform/edge/chart/values.yaml). The build
  writes it, and a test compares the two.

The log has one JSON line for each call to `/check`: the size, the time, the
count of faults and the result. It has no word of the page.

## What the deployment must add

The service runs the script of a page that a model wrote. Chromium runs without
its own sandbox, as it does in the library. The library refuses each request of
the page and the policy header is the one of the edge. The deployment adds the
rest:

- gVisor, and no privileges or capabilities.
- No egress, and no DNS. Ingress only from the caller.
- No service account token, and no secret in the environment.
- A read-only root, and a writable `/tmp` of 1 GiB that allows execution. The
  browser unpacks there.
- A memory limit. `image_test` runs with 1.5 GiB.

## Tests

`ci test -- //projects/factory/discord/gate/...` runs both tests on BuildBuddy.
`gate_test` calls the server with a real browser. `image_test` starts the image
in Docker with no network and a read-only root.
