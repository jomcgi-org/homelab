# Render gate

An HTTP service that opens one page in a browser and returns its faults, with
pictures that a model can read. It is HTTP in front of the
[page check library](../../../shared/design-system/check/README.md). No chart
deploys it yet, and nothing calls it.

**An empty list of faults is no security result.** The measurements run in the
world of the page, so a page with script of its own can write its own report. The
list is a statement about an honest page. The lint of the artifact service keeps
script of its own out of a kit page, and only a page with no lint fault comes to
the gate.

The gate takes each page as hostile input. One page must not end the service,
fill its memory, slow the next call or put its words in the log.
[Known gaps](#known-gaps) lists what can still happen.

```mermaid
flowchart LR
  caller[Caller] -->|POST /check, HTML| parent["Parent: HTTP, one check at a time, limits, log"]
  parent -->|page and options on stdin| child["Child: one for each check"]
  child --> page[Page in Chromium, 4 states]
  page -->|/_lib/| lib[Folder in the image]
  page -->|each other request| refused[Refused, a fault]
  child -->|states and one answer on stdout| shape{Known shape?}
  shape -->|yes| caller
  shape -->|no| fault[One named fault]
  parent -->|a limit| kill[Each process of the child ends]
  kill --> fault
  fault --> caller
```

`main.mjs` is the parent. It loads no file of the check library or the browser
tool. `worker.mjs` is the child: it starts a browser, measures one page, writes
its answer and ends. The parent then ends each process of the child and removes
the files of its browser, so nothing of one page is there for the next.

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
| 500 | The service itself failed: no child started |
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
- `GET /healthz` is 503 until the first check of the service passed, and 200
  after that. It never waits for a child.

## Limits

`LIMITS` in `gate.mjs` has each number.

| Part of a call | Longest time | After it |
| --- | --- | --- |
| Upload | 10 s | 408 |
| Wait for its turn | 10 s | 503, and the call leaves the queue |
| The child, with the start of its browser | 20 s, and 10 s for one state | The fault `time-limit` |

So a call takes 40 seconds at most, and the end of its processes normally takes less than
a second. A caller needs a timeout of 45 seconds.

These faults are failures of the page. The fault names the state that ran. A page
whose browser did not start yet gets the first state.

| Fault | When | The answer has |
| --- | --- | --- |
| `time-limit`, for one state | A state passed its time | The faults and the screens of the states before it, and this fault last |
| `navigation` | The page left its address or loaded again | The same |
| `crash`, value "the page ended" | The tab or the browser ended | The same |
| `not-measured`, with the name of the error | The measurement failed | The same |
| `time-limit`, for the page | The child passed its time | This one fault and no screens |
| `memory-limit` | The child and the processes below it have more than 768 MiB | This one fault and no screens |
| `crash`, value "the check ended" | The child ended with no answer, or with a code that is not 0 | This one fault and no screens |
| `not-measured`, limit "a report" or "32 MiB" | The answer has a wrong shape or is too long | This one fault and no screens |
| `page-height` | The page is higher than 30,000 px | The full report. The screens are the first windows |

The parent reads the answer of a child as data of a page. It reads at most
32 MiB. The largest answer of a kit page has 3 MiB, and a page of 48 windows with
a colour gradient has 13 MiB. One picture has at most 4 MiB in base64. A page
whose pictures are larger, such as one full of photos, gets `not-measured`. The
parent then takes the known fields only, and each must have its type and its
bound. The library cuts each text of a page to 500 characters and gives 200
faults at most. Its README has the numbers.

The parent reads the memory from `/proc` four times each second. It counts the
resident memory without the part that the processes can share. A page of the kit
has 250 to 370 MiB, and one of 29,000 px has 470 MiB. A system that gives 0 for
the shared part gets 768 MiB more. This is for gVisor, and no test ran there.
When `/proc` cannot be read, the log says `no memory watch` once and the gate
goes on.

At its start the parent checks a small page of its own, which also unpacks the
browser. The program exits with code 1 in two cases: that check fails or takes
more than 60 seconds, or a process of a child is still there 5 seconds after its
kill. The library gives one start of a browser 30 seconds. At SIGTERM the
program takes no new call, ends the child that runs and exits with 0.

## Known gaps

- A page that takes memory faster than the watch reads it can end the pod. The
  kubelet starts it again.
- The watch does not count shared memory. An honest page of 29,000 px has 500 MiB
  of it. The memory limit of the pod has room for this.
- When a child fails, the log has its exit code only at the start, and the number
  of bytes on its stderr. Their text can hold words of a page, so it is dropped.

## What the image holds

- `lib/`: each file of [`libs.bzl`](../libs/libs.bzl), and `kit.css` and `kit.js`
  of the [kit](../../../shared/design-system/kit/README.md).
- `policy.txt`: `artifacts.contentSecurityPolicy` of the
  [edge values](../../../home-cluster/platform/edge/chart/values.yaml). The build
  writes it, and a test compares the two.

The log has one JSON line for each call to `/check`: the size, the time, the
count of faults, the result and the number of bytes that the child wrote to
stderr. It has no word of the page. A 499 is a caller that left before its
answer.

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
- A memory limit of 3 GiB: 256 MiB for the parent, 768 MiB for `LIMITS.memory`
  and a margin of 2 GiB. The margin is for the shared memory of the browser, its
  files in `/tmp` (220 MiB) and what a page takes between two looks of the watch.
  `image_test` runs with this number. If the pod reaches it first, the kernel can
  end the service and not only the tab.
- A CPU limit and a process limit. `image_test` runs with 512 processes, and
  threads count.
- `/healthz` for startup, readiness and liveness. The startup probe needs
  60 seconds.
- An alert on restarts.

## Tests

`ci test -- //projects/factory/discord/gate/...` runs the tests on BuildBuddy.

- `child_test` runs the parent with a made-up child and no browser: wrong
  answers, limits, the queue and the stop.
- `gate_test` starts the program with a real browser. A clean page follows each
  hostile page.
- `image_test` starts the image in Docker with no network and a read-only root.
  Three hostile pages run there.
