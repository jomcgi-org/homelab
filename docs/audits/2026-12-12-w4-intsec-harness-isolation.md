# INTSEC harness execution and finding integrity

Source review at `368dd20570d5830e3776023ab16ff28082aaef4b`. References below are relative to `projects/factory/`. Python module names refer to `intsec-harness/intsec_harness/`. The chart describes intended deployment. Live isolation and incident frequency were not verified.

## How a weekly pass becomes a tracker update

```mermaid
flowchart LR
    A["audit.sh"] -->|starts| B["weekly.main"]
    B -->|selects scopes| C["pipeline.run"]
    C -->|deduplicates candidates for| D["verify"]
    D -->|checks verdict with| E["rerun_test"]
    E -->|qualifies records for| F["result_line"]
    F -->|supplies envelope to| G["ParseResult"]
```

The wrapper checks for Python and Go, primes the Go cache from the image and reports version or cache drift in the envelope. Weekly resolves the head and base, rejects divergent history and runs changed roots before the rotating subsystem. Diff passes retain 300 files and count the rest. The rotation compares the root commit to head, so a file identical at those two revisions falls outside that pass. Known and newly verified fingerprints carry forward between passes. (`intsec-harness/audit.sh:39-90`, `weekly.py:56-108,172-239`, `pipeline.py:90-153`.)

The finder reads a Git archive of the selected commit. Each grader gets a fresh archive. The verifier rejects absolute, parent-relative and already occupied test paths. It runs the same command twice with separate temporary homes and archives, requiring success with the test and failure without it. A timeout on either run rejects the finding. The evidence establishes dependence on the supplied file. Assessing the substance of that file still depends on the grader. (`pipeline.py:156-165,273-352,369-396`, `intsec-harness/tests/pipeline_test.py:220-272,453-499`.)

## Execution and secret boundaries

The chart requires a dedicated namespace and pinned image, assigns a single gVisor worker and disables its service account token. The actor uses a broker relay with an actor-bound audience. The job separately mounts tracker and invocation credentials read-only. Worker network restrictions depend on Cilium being enabled, and the optional Workers AI secret reader binds the provider account. These are deployment prerequisites for relying on the chart's isolation. (`chart/templates/intsec-audit.yaml:43-74,93-152,197-251,284-328,465-492`.)

Locally, permission mode follows an environment flag. The agent receives selected model, proxy, home and toolchain variables. The rerun receives a narrower environment with a new home and Go networking disabled. The two snapshots separate file state between trials, but the Python launcher creates no per-trial OS sandbox. For weekly runs the chart supplies the outer sandbox and disables Git credential helpers. The wrapper omits plugins, while the standalone CLI can load plugins from a commit-checked cache. (`agent.py:30-77,136-142,166-188`, `pipeline.py:35-46,239-269,285-303`, `chart/templates/intsec-audit.yaml:163-195`, `intsec-harness/audit.sh:75-90`, `cli.py:61-75`, `skills.py:32-69`.)

## Validation, failure and recovery

Missing finding tags, malformed JSON and a non-array result raise an agent error. Individual invalid candidates instead produce a log and are skipped. Validation checks scope, class, severity, confidence and a truthy title, coerces the line to an integer and fills absent narrative fields with empty strings. Fingerprints normalize the function name and exclude the line. The first candidate for each unknown fingerprint wins. A missing verdict aborts the pass, while a rejected verdict or failed verification omits that candidate. (`pipeline.py:168-236,323-352,383-396`, `cli.py:80-99`.)

A failed pass returns before weekly emits a result. On success it clips narrative fields, drops lower-severity records first and emits a SHA-256 and byte count over the copied line. The connector checks copy integrity, envelope version, scope, base, toolchain consistency and record fields before filing. It reads active and archived fingerprints and writes the cursor after filing, so a partial filing failure can resume without intentionally duplicating completed filings. The cursor can advance with skipped files, dropped records or stale tools. (`weekly.py:35-64,111-143,232-256`, `connector/intsecaudit/audit.go:303-366,430-445`, `connector/intsecaudit/run.go:91-119,144-181`, `intsec-harness/tests/weekly_test.py:198-253`.)

The CronJob forbids overlap and has zero job retries. Its deadline includes 30 minutes beyond the session budget. The connector manages session cleanup and a conditional format reminder. Subprocess timeout handling differs by role: reruns kill their process group after 600 seconds, whereas the model client limits turns, terminates on the first result and waits for process exit. The latter wait and its preceding stream read have no local wall-clock deadline. (`chart/templates/intsec-audit.yaml:72-74,405-427`, `connector/intsecaudit/run.go:257-281,307-401`, `agent.py:158-185,201-251`, `pipeline.py:35-46,252-270`.)

## What operators can distinguish

The pipeline logs candidate and verification outcomes to stderr. Weekly emits structured counts for skipped files and dropped records. The connector logs verified, filed and skipped counts on success and attempts a failure comment under a fresh one-minute context on error. These counts describe records and coverage. They cannot distinguish an all-invalid candidate batch from an empty finder response after the per-candidate logs are lost. The checksum measures transport integrity only. (`pipeline.py:64-66,219-236,329-337,383-394`, `weekly.py:126-143,240-256`, `connector/intsecaudit/run.go:119-144,169-181`.)

## Ranked follow-ups

Rank reflects potential impact on confidentiality, audit coverage and completion. Effort estimates describe the proposed change.

| Rank | Impact / effort | Finding and proposed acceptance check |
| --- | --- | --- |
| 1 | High / medium | Agent stderr is copied wholesale, failed reruns log output tails, and the wrapper replays stderr before extracting a failure reason. Optional transcripts persist stream messages. Replace free-text failure propagation with stage and reason codes, restrict transcript permissions and test with synthetic sensitive markers across stderr, failure reasons and transcripts. (`agent.py:80-85,192-201,223-248`, `pipeline.py:332-336`, `intsec-harness/audit.sh:85-106`, `intsec-harness/tests/audit_sh_test.py:45-67`.) |
| 2 | High / medium | Individual schema failures disappear from the envelope. Require positive source lines, typed narrative fields and an exact allowed verdict, and carry invalid counts through to cursor policy. Exercise malformed-only, mixed and valid-empty arrays at both producer and consumer. (`pipeline.py:194-236,323-331`, `weekly.py:240-256`, `connector/intsecaudit/audit.go:322-366,430-445`.) |
| 3 | Medium / medium | Agent streams and test output accumulate in memory before selection or clipping. Bound retained output while draining pipes, apply a per-role wall-clock budget and reap child processes on cancellation. Test a silent child and a large benign output stream under a short budget. (`agent.py:199-240`, `pipeline.py:252-270`, `intsec-harness/tests/pipeline_test.py:481-499`.) |
| 4 | Medium / small | Weekly selects a diff root only for Git exit status 1. A command error can therefore omit a pass while rotation proceeds. Distinguish zero, one and error explicitly, and verify a simulated Git error emits no success envelope. (`weekly.py:91-108,201-215,232-256`, `intsec-harness/tests/weekly_test.py:198-220`.) |
