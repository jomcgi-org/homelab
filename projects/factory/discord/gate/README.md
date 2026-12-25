# Render gate

An HTTP service that opens one page in a browser and returns its faults, with
pictures that a model can read. It is HTTP in front of the
[page check library](../../../shared/design-system/check/README.md). The
[Bosun chart](../../../bosun/chart/values.yaml) can run it next to the artifact
service, with `pages.enabled: true`, `pages.lintMode: block` and
`pages.gateMode: "block"`. It is off, and nothing calls it.

**An empty list of faults is no security result.** The measurements run in the
world of the page, so a page with script of its own can write its own report. The
list is a statement about an honest page. The lint of the artifact service keeps
script of its own out of a kit page, and only a page with no lint fault comes to
the gate.

The gate takes each page as hostile input. One page must not end the service,
fill its memory, slow the next call or put its words in the log.
[Known gaps](#known-gaps) lists the pages that still can.

```mermaid
flowchart LR
  caller[Caller] -->|POST /check, HTML| turn[One call at a time, 4 wait]
  turn -->|HTML and policy header| page[Page in Chromium, 4 states]
  page -->|/_lib/| lib[Folder in the image]
  page -->|each other request| refused[Refused, a fault]
  page -->|faults and windows| caller
  page -->|a limit, a crash or a navigation| new[A named fault, and a new browser]
```

## Contract

The service listens on port 8080. `POST /check` takes the HTML of a page as
`text/html` in UTF-8. The query `screens=N` (0 to 12, default 6) sets the largest
number of pictures for each state.

| Status | When |
| --- | --- |
| 200 | The check ran. A page with faults is a 200 too, also when a fault stopped the check |
| 400 | `screens` is not a number from 0 to 12 |
| 404, 405, 415 | Another path, method or type |
| 408 | The upload took more than 10 seconds. This answer has no JSON body |
| 413 | The HTML is over 2 MiB |
| 500 | The service itself failed |
| 503 | Four calls wait already, or this call waited more than 10 seconds. `Retry-After` is 5 seconds |

An error is `{"error": "..."}`, but for the 408. A caller must not read an error
as a pass.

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
  file. Another page has no such check. `house-3.css` is not in the image yet. A
  later pull request adds it.
- `GET /healthz` is 200 when a browser is ready, and 503 while one starts.

## Limits

`LIMITS` in `gate.mjs` has each number.

| Part of a call | Longest time | After it |
| --- | --- | --- |
| Upload | 10 s | 408 |
| Wait for its turn, with the start of a new browser | 10 s | 503, and the call leaves the queue |
| Measurement of the four states | 20 s, and 10 s for one state | The fault `time-limit` |

So a call takes 40 seconds at most. A caller needs a timeout of 45 seconds.

These faults are failures of the page. All but `page-height` stop the check: the
fault is the last one and names the state, and the answer keeps the faults and
the screens of the states before it. The next call gets a new browser after each
of them.

| Fault | When |
| --- | --- |
| `time-limit` | A state or the page passed its time |
| `memory-limit` | The browser has more than 768 MiB, or the page added more than 256 MiB to the service |
| `navigation` | The page left its address or loaded again |
| `crash` | The tab or the browser ended |
| `not-measured` | The measurement failed. The value is the name of the error |
| `page-height` | The page is higher than 30,000 px. The check runs, and the screens are the first windows |

The library also cuts each text of a page to 500 characters, and it bounds the
number of faults. Its README has the numbers.

The gate reads the memory from `/proc` four times each second. It counts the
resident memory of each process below its own, without the part that the
processes share: a page of the kit has 200 to 300 MiB, and each process counts
the shared part again. A system that gives 0 for the shared part gets 768 MiB
more. This is for gVisor, and no test ran there. When `/proc` cannot be read, the
log says `no memory watch` once and the gate goes on.

The service also starts a new browser after 50 pages. It kills a browser that
does not close in 5 seconds. The program exits with code 1 in two cases: a
browser does not start in 30 seconds, which is the limit of the library, or an
exception that nothing catches.

## Known gaps

The measurement runs in the process of the service. So a value or an event of a
page can reach code that the gate does not own, and these pages end or hold the
service. HOME-2646 moves each check into a process of its own. No chart deploys
the gate before that.

| Page | Effect |
| --- | --- |
| One console call with more than 100,000 arguments | The program exits with code 1, and each call that waits is lost |
| A report value that the page builds from lists that share their items | The service gives no answer for seconds to hours, `/healthz` included |
| A report count that is no number | A 500, or an answer of 100 MB |
| A loop of bad calls to a binding of the browser tool | One log line for each call |

A page that leaves much memory in the browser, but stays under 30,000 px, can
also count against the next page.

## What the image holds

- `lib/`: each file of [`libs.bzl`](../libs/libs.bzl), and `kit.css` and `kit.js`
  of the [kit](../../../shared/design-system/kit/README.md).
- `policy.txt`: `artifacts.contentSecurityPolicy` of the
  [edge values](../../../home-cluster/platform/edge/chart/values.yaml). The build
  writes it, and a test compares the two.

The log has one JSON line for each call to `/check`: the size, the time, the
count of faults and the result. It has no word of the page. A 499 is a caller
that left before its answer. For an error that nothing catches, the log has the
class of the error and not its message.

The browser is a packed file in the image. It unpacks into `render-gate` in the
folder of `TMPDIR`, and the program empties that folder at its start. An unpack
in the build of the image is the better form: the start is faster and the
running service needs no folder that allows execution. It is not done here.

## What the pod of the gate must have

The service runs the script of a page that a model wrote, and Chromium runs
without its own sandbox. The pull request that deploys the gate takes this list:

- gVisor, user 65532, no privilege escalation, all capabilities dropped and the
  default seccomp profile.
- No egress at all, DNS included.
- Ingress to port 8080 only from the artifact service and the kubelet.
- No service account token, no secret, no service links, no host namespace and no
  shared volume.
- A read-only root. A `/tmp` with a size limit that is empty at each start and
  allows execution. `image_test` runs with 1 GiB.
- A memory limit above `LIMITS.memory` plus the browser file, the growth of
  Node (`gate_test` allows 768 MiB) and what a page adds between two looks of
  the watch. If the pod reaches its limit first, the kernel can end the service
  and not only the tab. `image_test` runs with 2 GiB, and `/tmp` counts in it.
- A CPU limit and a process limit.
- `/healthz` for startup and readiness only, never for liveness: it is 503 while
  a new browser starts.
- An alert on restarts.

## Tests

`ci test -- //projects/factory/discord/gate/...` runs both tests on BuildBuddy.
`gate_test` calls the server with a real browser, and a clean page follows each
hostile page. `image_test` starts the image in Docker with no network and a
read-only root, and fills the memory of its browser once.
