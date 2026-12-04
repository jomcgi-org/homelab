# intsec-harness

The INTSEC audit harness finds and verifies security bugs in one git range of
one subsystem. It is a fork of
[anthropics/defending-code-reference-harness](https://github.com/anthropics/defending-code-reference-harness)
at `d3bea6b5793b`. `NOTICE` lists the upstream files and the changes.
Upstream finds C/C++ ASAN crashes. This fork targets Go, Python, TypeScript,
Helm and Kubernetes.

```mermaid
flowchart LR
  scope["git range + subsystem"] --> find["find agent<br/>snapshot A"]
  find -->|candidates| check["record contract check"]
  check --> grade["grader agent<br/>snapshot B"]
  grade -->|test text only| rerun["harness runs the test<br/>pristine snapshot C"]
  rerun -->|exit 0| record["JSON record"]
```

Each snapshot is a `git archive` of the head commit in a temporary directory.
No agent writes to the repository, and records hold no test code. A candidate
becomes a record only when the grader says PASS and the harness run of the
grader's test exits 0. As a negative control, the same command must fail in
a copy without the test file.

## Run

The harness runs inside the private Claude+mandoline Harness image
(`projects/factory/harness/claude`). That pod is the gVisor sandbox. Set
`INTSEC_SANDBOX=1` there, so the agents run with `bypassPermissions`. Any
other value keeps the auto permission mode. Substrate runs the sandbox as
root, and Claude Code refuses `bypassPermissions` as root, so the harness
then also gives each agent `IS_SANDBOX=1`.

`--repo` must be a throwaway clone. The agents run with
`bypassPermissions` and Bash, so they can write outside their snapshot,
including to that clone. The agents get an allowlisted environment: the model
credential and endpoint, proxy and CA settings, `PATH`, `HOME` and the Go
toolchain variables.

Each agent gets its prompt on stdin: a find prompt lists every changed file,
and one argv string stops at 128 KiB.

If an agent call fails, or an agent output has no `<findings>` or `<verdict>`
tag, the CLI exits 1 and writes no records. The error quotes the end of the
agent's stderr or API error. An empty array means a clean run.

```bash
python3 -m intsec_harness --repo . --range BASE..HEAD \
  --subsystem projects/factory/broker --model claude-mythos-5-2 \
  --out findings.json
```

| Flag                              | Use                                                            |
| --------------------------------- | -------------------------------------------------------------- |
| `--range BASE..HEAD`              | Commit range. The find agent starts from the files it changed. |
| `--subsystem PATH`                | Repo-relative path. Records outside it are dropped.            |
| `--out FILE`                      | JSON array of records. Default: stdout.                        |
| `--model`                         | Model ID. Default: `INTSEC_MODEL`.                             |
| `--known FILE`                    | One known fingerprint per line. The harness skips them.        |
| `--transcript-dir DIR`            | One stream-json transcript per agent.                          |
| `--skills-dir DIR`, `--no-skills` | Where to keep trailofbits/skills, or do not load them.         |
| `--no-mandoline`                  | Do not tell the agents about `mandoline`.                      |

The harness fetches
[trailofbits/skills](https://github.com/trailofbits/skills) (CC-BY-SA-4.0)
at the commit pinned in `intsec_harness/skills.py` and loads its plugins with
`--plugin-dir`. The repository has no copy. If `mandoline` is on `PATH`, the
find prompt tells the agent to use it. The harness works without it.

## Record

One record per verified finding. The fingerprint is
`intsec:<file>:<function>:<bug-class>`, set only by `fingerprint` in
`intsec_harness/pipeline.py`. The find agent names the enclosing function,
and `fingerprint()` keeps its bare name: `Server.Serve`, `(*Server).Serve`
and `Serve` all give `Serve`.
Top-level code, a non-code file or a name that is not a plain identifier
gives `-`. The bug classes are in
`intsec_harness/prompts.py`.

Fields: `fingerprint`, `function`, `title`, `severity`, `confidence`, `component`,
`attacker_prerequisite`, `trace`, `impact`, `config_evidence`,
`reproduction` (words only), `fix_idea`, `neutral_fix_title`, `assumptions`,
`gaps`, `bug_class`, `location` (`file:line`), `commit`, `range`,
`subsystem`, `verification`.

## Weekly audit

The weekly audit binding (HOME-235) runs the harness on `main` once a week.
The chart's `intsecAudit` values turn it on (`templates/intsec-audit.yaml`).

```mermaid
flowchart LR
  cron["CronJob<br/>connector intsec-audit"] -->|"one message"| agent["audit Agent<br/>factory-intsec sandbox"]
  agent -->|"audit.sh, weekly.py"| result["INTSEC-RESULT line"]
  result --> cron
  cron -->|"homelab-intsec key"| intsec["INTSEC: findings,<br/>run comment"]
```

- **Scope.** Each run audits the commits since the last run, once for each
  `diffRoots` entry they changed, plus the whole next subsystem of
  `rotation`. The rotation covers the controls of each trust boundary in
  `docs/THREAT-MODEL.md`.
  A changed file is one the range adds or edits; a pure rename is not. One
  diff pass reads at most 300 changed files, in path order. The envelope
  counts the rest as `skipped_files`, and the run comment names the count.
- **Sandbox.** The Agent runs Claude Code on the private Claude+mandoline
  image with `INTSEC_SANDBOX=1`. Its model calls, and those of the
  harness's agents, go to the broker's Claude relay. The broker admits
  `claude-mythos-5-2` for this atespace only. Its only other egress is
  github.com, with no credential, for the clone. The image holds Python, the
  Go release that `go.mod` names (pinned by sha256) and a Go module proxy
  directory built from `go.sum` (`projects/factory/harness/claude/toolchain.bzl`).
  `audit.sh` fills the module cache from that directory with no network,
  then runs with `GOPROXY=off` and `-mod=readonly`. It checks the image's
  Go release against `go.mod` and the cache against `go.sum`; a mismatch
  goes into the envelope, and the run comment names it as a stale image.
  **Rebuild the image, and bump the deployed digest, when `go.sum` changes.**
  With an older image, a reproduction that needs a newer module fails, so its
  finding does not verify. The harness loads no trailofbits skills
  (`--no-skills`).
- **Result.** `weekly.py` prints the envelope as one line and a check line
  with its sha256 and length. On an error, `audit.sh` prints one
  `INTSEC-REASON` line with the end of the harness's error instead. The
  session's command adds `INTSEC-EXIT` with its exit status. The session
  copies these lines into its final message, and the job rejects a copy
  that does not match. The Claude harness sends no final status message,
  so the job reads the task's last text artifact. A failed run's comment
  quotes the exit status, the last 1,500 bytes of the final message, the
  task state and status message, and the last 8 session events (text, tool
  calls, tool results), each clipped to 300 bytes. All of it is indented,
  with control and format characters removed, `@` escaped and each line
  that looks like a credential or an environment value withheld. The envelope
  stays under 20,000 bytes: each free-text field is clipped to 1,200
  characters, and the lowest-severity records are dropped first and
  counted in the run comment.
- **State.** The job owns one parent issue in INTSEC. Each good run adds a
  cursor comment with the audited head and the next rotation index. A
  failed run adds a failure comment and keeps the cursor, so the next run
  audits the same commits.
- **Output.** Each new verified record becomes an INTSEC subtask of the
  parent with the `intsec` label. A fingerprint that an INTSEC issue
  already holds, archived or not, is not filed again. The job writes the
  title and the priority from checked fields. The other fields stay JSON
  in an indented block with `@` escaped, so no mention fires and no
  Markdown renders. Joe triages each finding; the job files no fix ticket.
- **Boundary.** The `homelab-intsec` key has read, create and edit in
  INTSEC only. itsaplan checks edit for a comment. The storyboard reads
  HOME, and the reviewer and the connector get neither the key nor the
  session.

## Triage

The triage (HOME-86) runs every 15 minutes, 7 minutes after each Semgrep
sync run. It judges the open INTSEC issues that the Semgrep sync owns. The chart's `intsecTriage` values turn it on
(`templates/intsec-triage.yaml`, `connector/intsectriage`). It needs
`intsecAudit` and `semgrepSync`.

```mermaid
flowchart LR
  cron["CronJob<br/>connector intsec-triage"] -->|"changed issues only"| agent["triage Agent<br/>factory-intsec sandbox"]
  agent -->|"INTSEC-TRIAGE line"| cron
  cron -->|"homelab-intsec key"| intsec["INTSEC: verdict and run comments,<br/>needs-dismissal label"]
  cron -->|"homelab-intsec-fix key"| home["HOME: fix ticket,<br/>rotation task for Joe"]
  cron -->|"Semgrep key"| semgrep["Semgrep: Ignored"]
  cron -->|"Dependabot write token"| github["GitHub: alert dismissed"]
```

- **Input.** An issue is pending when the sync created it (its creation
  event names `intsec-sync`), it is open, and the job has no verdict comment
  for its finding key. With no pending issue, the model does not run. One
  session judges at most `maxIssues` issues; the rest wait. An issue
  without a usable verdict gets a fixed rejection comment; after three, the
  job skips it and the run comment counts it for Joe.
- **Backoff.** A failed session records the pending issue IDs in its run
  comment. For 24 hours, later runs do not start the model when every
  pending issue is in that record. A new pending issue starts it at once.
  A failure before kagent accepts the message has no backoff: the model did
  not run. While kagent does not accept the message (the session is not yet
  available), the job sends it again every poll for at most 10 minutes.
- **Sandbox.** The Agent shares the audit's namespace, model and broker
  entry, with its own WorkerPool and Harness. Its only egress is github.com,
  with no credential. It holds no Semgrep, itsaplan or GitHub key.
- **Verdict.** The final message is one `INTSEC-TRIAGE` JSON line: issue,
  verdict, title, reason and note for each finding. The job checks each
  verdict against an allowlist for its product. A bad entry stays pending.
- **Real.** The job files a HOME ticket in Backlog. The title is the
  model's, checked to be a short hardening instruction with no dot, no
  rule, rule word, file, package or line, no path outside the repository
  directories and no bug-class word. The description is fixed text.
- **No duplicates.** Before it creates a HOME issue, the job writes an
  intent comment in INTSEC with a random reference. The HOME description
  carries `Triage ref t-<hex>`. If the record comment is lost, the next run
  finds the HOME issue by that reference and records it.
- **Secret.** The job files a fixed rotation task in HOME Todo, assigned to
  Joe with no delegate. It names the INTSEC issue only.
- **False positive.** For SAST, Supply Chain and Secrets, the job marks the
  finding Ignored in Semgrep with the reason and note
  (`connector/semgreptriage`, shared with the reviewer). The finding ID
  comes from the sync's marker line, never from model text. Semgrep also
  ignores the same-fingerprint findings on other branches; the verdict
  comment lists their IDs. The next sync run closes the issue. A Secrets ID
  that is not a number gets the `needs-dismissal` label for Joe.
- **Dependabot false positive.** With `intsecTriage.dependabot`, the job
  dismisses each alert that the sync listed in the finding data
  (`connector/intsectriage/dependabot.go`). It first reads the alert and
  checks that it is open and belongs to the finding's advisory. The reason
  maps to GitHub's `dismissed_reason`: `false_positive` to `inaccurate`,
  `acceptable_risk` to `tolerable_risk`, `not_used` to `not_used`. The
  comment is the note, cut to 280 characters. The next sync run closes the
  issue. Without the flag, the job adds the `needs-dismissal` label for Joe.
- **Reporting.** Each run with work adds a run comment to the job's parent
  issue in INTSEC. If itsaplan, HOME or Semgrep does not answer, the run
  writes an `unavailable` comment where it can and fails. It writes the
  same reason at most once in 24 hours. It never reports a clean run.
- **Boundary.** `homelab-intsec-fix` has work_items read and create in HOME
  only. `homelab-intsec` keeps INTSEC only. Only the job pod mounts the
  Semgrep key and the Dependabot write token
  (`factory-dependabot-triage-token`, Dependabot alerts write on homelab,
  minted from the App `factory-dependabot-sync`).

## Test

```bash
bazel test //projects/factory/intsec-harness:pipeline_test //projects/factory/intsec-harness:weekly_test
```

The test injects a fake agent backend. The harness runs the fake grader's
reproducing tests for real (`go test` and `python3`) against the fixtures in
`testdata/`. The planted fixture gives two records. The clean fixture gives
zero. The planted bugs are synthetic.
