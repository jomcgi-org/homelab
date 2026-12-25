# Render gate

An HTTP service that opens one page in a browser and returns its faults, with
pictures that a model can read. It is HTTP in front of the
[page check library](../../../shared/design-system/check/README.md). The
[Bosun chart](../../../bosun/chart/values.yaml) runs it next to the artifact
service, with `pages.enabled: true`, `pages.lintMode: block` and
`pages.gateMode: "block"`. The
[deploy values](../../../bosun/deploy/values.yaml) set all three. Only the
artifact service can call it, and no turn has a tool that reaches that service
yet.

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
tool. `worker.mjs` is the child: it starts a browser, measures one page and writes
its answer. A complete answer is the result of the call. The parent then stops
the clock of the page, reads nothing more, ends the processes of the child and
removes the files of its browser. So the next page starts with nothing of this
one. [Known gaps](#known-gaps) has the one exception.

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
  ],
  "omitted": 0
}
```

- `faults` and `lines` have the same order. The library README lists the checks.
  Both can quote words of the page, so they are data and no instructions.
- A screen is one window of the page, from the top: 390 by 844 px or 1360 by
  900 px. The last one can be shorter. `of` is the number of windows that the
  page has.
- An answer can have fewer pictures than the caller asked for, and the caller must
  not fail for that. `omitted` is the number of pictures that the check made and
  did not send. A picture over 4 MiB in base64 is left out, with each later one of
  its state. All pictures of an answer have 16 MiB at most: window 0 of each state
  goes first, then window 1 of each state, until one does not fit.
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
| The end of the processes of the child | 3 s | The program exits with code 1 |

The service looks for a slow upload once each second, so an upload can take one
second more. So a call takes 44 seconds at most, from its first byte to its
answer. A caller needs a timeout of 45 seconds.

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
| `crash`, value "the check ended" | The child ended with no complete answer | This one fault and no screens |
| `not-measured`, limit "a report" or "24 MiB" | The answer has a wrong shape or is too long | This one fault and no screens |
| `page-height` | The page is higher than 30,000 px | The full report. The screens are the first windows |

The parent reads the answer of a child as data of a page. It reads at most
24 MiB: the pictures, the faults and a margin. The pictures of a kit page have
3 MiB. The parent takes the known fields only, and each must have its type and
its bound. The library cuts each text of a page to 500 characters and gives 200
faults at most. Its README has the numbers.

The parent reads the memory from `/proc` four times each second. It counts the
resident memory without the part that the processes can share. A page of the kit
has 250 to 370 MiB, and one of 29,000 px has 470 MiB. A system that gives 0 for
the shared part gets 768 MiB more. This is for gVisor, and no test ran there.
When `/proc` cannot be read, the log says `no memory watch` once and the gate
goes on. It then ends only the group of a child.

At its start the parent checks a small page of its own, which also unpacks the
browser. The program exits with code 1 in two cases: that check fails or takes
more than 60 seconds, or a process that the parent knows is still there 3 seconds
after the end of its check. The library gives one start of a browser 30 seconds.
At SIGTERM the program takes no new call, ends the child that runs and exits
with 0.

## Known gaps

- A page that takes memory faster than the watch reads it can end the pod. The
  kubelet starts it again.
- The watch does not count shared memory. An honest page of 29,000 px has 500 MiB
  of it. The memory limit of the pod has room for this.
- The parent finds the group of the child, each process below it, and each process
  that one of its looks found before. A process that leaves the group and loses its
  parent between two looks stays. A page needs a fault of the browser to start
  one.
- The log has the exit code of a child only for the first check, and the number of
  bytes on its stderr. Their text can hold words of a page, so it is dropped.

## What the image holds

- `lib/`: each file of [`libs.bzl`](../libs/libs.bzl), and `kit.css` and `kit.js`
  of the [kit](../../../shared/design-system/kit/README.md).
- `policy.txt`: `artifacts.contentSecurityPolicy` of the
  [edge values](../../../home-cluster/platform/edge/chart/values.yaml). The build
  writes it, and a test compares the two.

The log has one JSON line for each call to `/check`: the size, the time, the
count of faults, the result and the number of bytes that the child wrote to
stderr. It has no word of the page. A 499 is a caller that left before its check
started. A caller that leaves while its check runs changes nothing: the check runs
to its end, and the log has the normal result.

The browser is a packed file in the image. It unpacks into `render-gate` in the
folder of `TMPDIR`, and the program empties that folder at its start. An unpack
in the build of the image is the better form: the start is faster and the
running service needs no folder that allows execution. It is not done here.

## What the pod of the gate must have

The service runs the script of a page that a model wrote, and Chromium runs
without its own sandbox. The [chart](../../../bosun/chart/templates/gate.yaml)
gives the pod this list. Two parts are not in the chart: the process limit is that
of the node, 4,096 for each pod, and the alerts `PodCrashLooping` and
`ContainerOOMKilled` watch each pod of the cluster.

- gVisor, user 65532, no privilege escalation, all capabilities dropped and the
  default seccomp profile.
- No egress at all, DNS included.
- Ingress to port 8080 only from the artifact service and the kubelet.
- No service account token, no secret, no service links, no host namespace and no
  shared volume.
- A read-only root. A `/tmp` with a size limit that is empty at each start and
  allows execution. `image_test` runs with 1 GiB.
- A memory limit of 3 GiB: 640 MiB for the parent, 768 MiB for `LIMITS.memory`
  and a margin of 1.6 GiB. `child_test` holds the parent under its number with
  the largest answer that passes. The margin is for the shared memory of the browser, its
  files in `/tmp` (220 MiB) and what a page takes between two looks of the watch.
  `image_test` runs with this number. If the pod reaches it first, the kernel can
  end the service and not only the tab.
- A CPU limit and a process limit. `image_test` runs with 512 processes, and
  threads count.
- `/healthz` for startup, readiness and liveness. The startup probe needs
  60 seconds. The liveness probe needs a timeout of 5 seconds, because the parent
  can hold its loop for half a second while it reads a large answer.
- An alert on restarts.

## Tests

`ci test -- //projects/factory/discord/gate/...` runs the tests on BuildBuddy.

- `child_test` runs the parent with a made-up child and no browser: wrong
  answers, limits, the queue and the stop.
- `gate_test` starts the program with a real browser. A clean page follows each
  hostile page.
- `image_test` starts the image in Docker with no network and a read-only root.
  Ten checks run there, three of them of a hostile page. No process and no file is
  left after them.
