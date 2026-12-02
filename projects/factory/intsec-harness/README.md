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
other value keeps the auto permission mode.

`--repo` must be a throwaway clone. The agents run with
`bypassPermissions` and Bash, so they can write outside their snapshot,
including to that clone. The agents get an allowlisted environment: the model
credential and endpoint, proxy and CA settings, `PATH`, `HOME` and the Go
toolchain variables.

If an agent call fails, or an agent output has no `<findings>` or `<verdict>`
tag, the CLI exits 1 and writes no records. An empty array means a clean run.

```bash
python3 -m intsec_harness --repo . --range BASE..HEAD \
  --subsystem projects/factory/broker --model claude-mythos-5-2 \
  --out findings.json
```

| Flag | Use |
|------|-----|
| `--range BASE..HEAD` | Commit range. The find agent starts from the files it changed. |
| `--subsystem PATH` | Repo-relative path. Records outside it are dropped. |
| `--out FILE` | JSON array of records. Default: stdout. |
| `--model` | Model ID. Default: `INTSEC_MODEL`. |
| `--known FILE` | One known fingerprint per line. The harness skips them. |
| `--transcript-dir DIR` | One stream-json transcript per agent. |
| `--skills-dir DIR`, `--no-skills` | Where to keep trailofbits/skills, or do not load them. |
| `--no-mandoline` | Do not tell the agents about `mandoline`. |

The harness fetches
[trailofbits/skills](https://github.com/trailofbits/skills) (CC-BY-SA-4.0)
at the commit pinned in `intsec_harness/skills.py` and loads its plugins with
`--plugin-dir`. The repository has no copy. If `mandoline` is on `PATH`, the
find prompt tells the agent to use it. The harness works without it.

## Record

One record per verified finding. The fingerprint is
`intsec:<file>:<bug-class>`. The bug classes are in
`intsec_harness/prompts.py`.

Fields: `fingerprint`, `title`, `severity`, `confidence`, `component`,
`attacker_prerequisite`, `trace`, `impact`, `config_evidence`,
`reproduction` (words only), `fix_idea`, `neutral_fix_title`, `assumptions`,
`gaps`, `bug_class`, `location` (`file:line`), `commit`, `range`,
`subsystem`, `verification`.

## Test

```bash
bazel test //projects/factory/intsec-harness:pipeline_test
```

The test injects a fake agent backend. The harness runs the fake grader's
reproducing tests for real (`go test` and `python3`) against the fixtures in
`testdata/`. The planted fixture gives two records. The clean fixture gives
zero. The planted bugs are synthetic.
