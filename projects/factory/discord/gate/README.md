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
  file. Another page has no such check.
- `GET /healthz` is 503 until both runs of the [start check](#start-check) ended
  well, and 200 after that. It never waits for a child.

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
| `memory-limit` | The check has more memory than its [measure](#memory) allows. The limit in the text is always 768 MiB | This one fault and no screens |
| `crash`, value "the check ended" | The child ended with no complete answer | This one fault and no screens |
| `not-measured`, limit "a report" or "24 MiB" | The answer has a wrong shape or is too long | This one fault and no screens |
| `page-height` | The page is higher than 30,000 px | The full report. The screens are the first windows |

The parent reads the answer of a child as data of a page. It reads at most
24 MiB: the pictures, the faults and a margin. The pictures of a kit page have
3 MiB. The parent takes the known fields only, and each must have its type and
its bound. The library cuts each text of a page to 500 characters and gives 200
faults at most. Its README has the numbers.

The program exits with code 1 in two cases: the start check fails, or a process
that the parent knows is still there 3 seconds after the end of its check. The
library gives one start of a browser 30 seconds. At SIGTERM the program takes no
new call, ends the child that runs and exits with 0.

### Memory

The parent reads the memory from `/proc` four times each second. It has two
measures, and chooses one for each child at the first look that finds resident
memory.

| Measure | When | What it counts | Limit |
| --- | --- | --- | --- |
| `processes` | The system tells the shared part of a process, as Linux does | The resident memory of the child and each process below it, without the shared part | 768 MiB |
| `system` | The shared part is 0 for each process of the check and for the parent, as under gVisor | The memory in use (`MemTotal` minus `MemFree`) now, minus that at the start of the child | 1,536 MiB |

By `processes`, a page of the kit has 250 to 370 MiB, and one of 29,000 px has
470 MiB. Under gVisor the resident memory of a process is the size of its mapped
ranges, so a sum of it says nothing about the use. `/proc/meminfo` there is the
use of this one pod, and the gate runs one check at a time, so the growth belongs
to that check. On Linux `/proc/meminfo` is the use of the node, so no check is
judged by it.

When a look cannot read the numbers that its measure needs, the log says
`no memory watch` once and the gate goes on. When `/proc` has no list of
processes, the parent ends only the group of a child.

### Start check

At its start the parent checks a small page of its own two times. The two runs
take 86 seconds at most, with the end of their processes.

```mermaid
stateDiagram-v2
  state "Run 1: 60 s, no memory limit, unpacks the browser" as one
  state "Run 2: 20 s, the limits of a call" as two
  state "Ready, with the watch" as ready
  state "Ready, no child ends for its memory" as open
  state "Exit with code 1" as failed
  [*] --> one
  one --> two: no fault
  one --> failed: a fault or no screen
  two --> ready: no fault
  two --> open: only memory-limit
  two --> failed: another fault or no screen
```

The page is the gate's own, so a stop for memory in run 2 shows a wrong measure.
An exit for it would repeat at each start and hold each rollout of Bosun. The
memory limit of the pod stays in force.

## Known gaps

- A page that takes memory faster than the watch reads it can end the pod. The
  kubelet starts it again.
- The measure `processes` does not count shared memory. An honest page of
  29,000 px has 500 MiB of it. The memory limit of the pod has room for this.
- No test runs under gVisor. The tests of the measure `system` use a made-up
  `/proc`, so the first start in the cluster is the proof. The log lines of the
  start check have its numbers.
- gVisor frees the memory of a check a short time after its processes end. A check
  that starts in that time has a start value that is too high, so it can take that
  much more before the watch ends it.
- Neither measure has the files that a page makes the browser write to `/tmp` and
  not map. Only the size limit of `/tmp` bounds them.
- The parent finds the group of the child, each process below it, and each process
  that one of its looks found before. A process that leaves the group and loses its
  parent between two looks stays. A page needs a fault of the browser to start
  one.
- The log has the exit code of a child only when the start check fails, and the
  number of bytes on its stderr. Their text can hold words of a page, so it is
  dropped.

## What the image holds

- `lib/`: each file of [`libs.bzl`](../libs/libs.bzl), with the frozen
  `house-3.css` and `house-3.js`, and the live `kit.css` and `kit.js` of the
  [kit](../../../shared/design-system/kit/README.md).
- `policy.txt`: `artifacts.contentSecurityPolicy` of the
  [edge values](../../../home-cluster/platform/edge/chart/values.yaml). The build
  writes it, and a test compares the two.

## The log

Each line is JSON with fixed words and numbers. No line has a word of a page. The
memory is in MiB, rounded up.

| Line | Fields |
| --- | --- |
| Each call to `/check` | `bytes` of the page, `faults`, `result`, `stderr` (bytes that the child wrote there), `memory` (the largest value of the check by its measure) and `ms`. A call with no check has only some of them |
| Each run of the start check | `run` (1 or 2), `ms`, `measure` (`processes`, `system`, or `none` when no look found memory), `memory`, `resident` (the largest sum of resident memory, with the shared part) and `processes` (the largest count) |
| `"event": "no memory watch"`, once | `memory` and `limit` when run 2 passed its memory limit. No other field when a number cannot be read |

A `memory` of 0 says that no look measured the check. A 499 is a caller that left
before its check started. A caller that leaves while its check runs changes
nothing: the check runs to its end, and the log has the normal result.

## The browser file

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
- A memory limit of 3 GiB (3,072 MiB). `image_test` runs with this number. If the
  pod reaches it first, the kernel can end the service and not only the tab. The
  worst case of the measure `system` is 2,396 MiB: 640 MiB for the parent,
  220 MiB for the files that run 1 leaves in `/tmp`, and 1,536 MiB for one check
  at its limit. `child_test` holds the parent under its number with the largest
  answer that passes. The other 676 MiB are for gVisor itself and for what a page
  takes between two looks. They do not hold a page that also fills `/tmp`: with
  its full 1 GiB the sum is 3,200 MiB, which is over the limit of the pod.
- A CPU limit and a process limit. `image_test` runs with 512 processes, and
  threads count.
- `/healthz` for startup, readiness and liveness. The startup probe needs more
  than 86 seconds, and the chart gives 180. The liveness probe needs a timeout of 5 seconds, because the parent
  can hold its loop for half a second while it reads a large answer.
- An alert on restarts.

## Tests

`ci test -- //projects/factory/discord/gate/...` runs the tests on BuildBuddy.

- `child_test` runs the parent with a made-up child and no browser: wrong
  answers, limits, the queue, the stop and, with a made-up `/proc`, the two
  measures of the memory.
- `gate_test` starts the program with a real browser. A clean page follows each
  hostile page. It also posts each page that the tool `template` gives and wants no
  fault. With one wrong character in the hash of a house file, the page has a
  fault.
- `image_test` starts the image in Docker with no network and a read-only root.
  Ten checks run there, three of them of a hostile page. No process and no file is
  left after them.
