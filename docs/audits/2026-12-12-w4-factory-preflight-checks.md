# Factory preflight reliability audit

Reviewed revision `2eea10b850e38c35ec6b30f9c82e0fdec6de2feb`. Source references below are relative to `projects/factory/preflight/` unless a repository path is given. The conclusions describe checkout behavior. Operational frequency and live rollout state were not measured.

## Which result controls the exit status?

`surface_scan` ranks candidates and `preload_protocol` assembles evidence about a selected path. Both return zero after writing their report. Fidelity compares two trees and can turn a deterministic finding into exit 1. The reviewer has a separate Go implementation of the fidelity contract. The weekly Fable workflow documents the first two commands, and the deployment values enable Fable and Workers AI over disabled chart defaults. See `surface_scan.py:358-404`, `preload_protocol.py:405-464`, `fidelity_audit.py:748-786`, `README.md:5-17`, `projects/factory/reviewer/review/fidelity.go:16-27`, `projects/factory/chart/values.yaml:2113-2124` and `projects/factory/deploy/values.yaml:1173-1179`.

**Only the deterministic fidelity result can trigger the enforcement exit.**

```mermaid
flowchart LR
    S[SnapshotDiff or GitDiff] -->|compares revisions| D[deterministic]
    D -->|supplies anchored paths| T[triage]
    D -->|records findings| R[audit report]
    T -->|adds hunk labels| R
    R -->|enforces deterministic findings| E[Exit 1]
    R -->|otherwise completes| Z[Exit 0]
```

The diagram follows a successful report build. Git errors and subprocess timeouts during the audit take the separate stderr and exit 2 path. Each Git invocation gets 120 seconds. Multiple invocations can exceed that duration in aggregate. See `fidelity_audit.py:100-136,652-684,704-745,764-786`.

## Evidence collection and degradation

| Stage | What the consumer can infer |
| --- | --- |
| Surface discovery | A Bazel query has a 300-second timeout. An explicit file list is another input. Live mechanisms and manifest anchors exclude covered paths, including descendants. The strict invariant parser rejects unsupported rows. A failed query exits 2. See `surface_scan.py:105-139,195-227,358-404`, `invariants.py:62-151,154-174`, `invariants_test.py:12-38,90-110` and `surface_scan_test.py:262-285,306-313`. |
| Ranking | Read failures and oversized files enter the unreadable list. An unchanged digest skips scoring. A zero score counts as unmarked. Model votes reorder the top set only after every candidate there gets an answer. Unanswered and overflow candidates lose their cache entries for the next run. Interpret an empty ranking alongside the excluded, unchanged, unreadable and unmarked fields. See `surface_scan.py:258-355` and `surface_scan_test.py:174-221,251-261,314-336`. |
| Target context | The preload combines markers, package sentinels, matching packs, documentation and one-hop edges. Absent, partial and unrecognized graph inputs have distinct representations. Filtering records dropped symbols and falls back to a name denylist when an answer is unavailable. See `preload_protocol.py:120-190,266-304,321-403,405-430` and `preload_protocol_test.py:157-224,281-337`. |
| Fidelity | Config comparisons cover invariants, properties, constraints and bounds. Module comparisons follow referenced operators. BUILD comparisons inspect TLC targets and report unreadable declarations. Optional drift input contributes deterministic findings. The model processes changed anchored hunks separately. See `fidelity_audit.py:183-232,410-436,455-585,652-684,704-745` and `fidelity_audit_test.py:156-268,366-381,782-800`. |

## Time limits, cancellation and visibility

The shared client uses a 20-second default transport timeout. Offline state and cumulative request and byte caps short-circuit before transport. A permitted attempt consumes budget even on failure. There is one transport invocation per attempt. Timeouts, HTTP failures and malformed responses produce unavailable results. The report exposes model status and per-run usage alongside deterministic evidence. A client with zero requests can report OK when online, so consult the request count before interpreting that label. See `workers_ai.py:36-44,93-109,117-204`, `workers_ai_test.py:158-225,239-266`, `surface_scan.py:339-355`, `preload_protocol.py:419-430` and `fidelity_audit.py:729-745`.

These CLI paths write the final JSON after collection. They expose neither a run-wide deadline nor a cancellation checkpoint that emits partial JSON. An interrupted process can therefore leave the caller without a usable report. A surface run can also replace its cache before stdout delivery, so a retry may classify the previous candidates as unchanged. Consumers should check process completion and parse the whole report. See `surface_scan.py:246-256,334-355,393-404`, `preload_protocol.py:446-464` and `fidelity_audit.py:779-786`.

## Ranked follow-ups

Impact estimates reflect the consequence for the consuming command. Effort estimates reflect the proposed implementation and regression fixture.

| Rank | Impact / effort | Failure and evidence | Remediation and acceptance test |
| --- | --- | --- | --- |
| 1 | High / low | Directory-mode traversal uses `os.walk` without an error callback. A missing base can look empty, and checks requiring a before-image then skip comparisons. Directory loading also precedes the CLI error handler. See `fidelity_audit.py:80-94,665-682,764-783`. | Require two readable directories, propagate traversal errors and load both inside the tool-error boundary. Assert exit 2 for a missing base and preserve exit 0 for two valid empty trees. |
| 2 | High / low | An explicitly supplied JSON null drift report becomes the same Python value as omitted input. Schema validation only runs for a non-null value. Revision fields are type-checked without matching them to the comparison. See `fidelity_audit.py:586-602,652-665,772-786` and the existing invalid-input cases in `fidelity_audit_test.py:232-268`. | Track presence separately, validate every supplied document and compare revision IDs in Git mode. Require an enforceable invalid-input finding for null or stale evidence. |
| 3 | Medium / low | Malformed lock JSON is skipped while collecting anchors. If neither revision supplies a readable anchor for a changed source file, its hunks can disappear from triage without a diagnostic. See `fidelity_audit.py:627-649,652-669,704-729`. | Return path and side for unreadable locks alongside recovered anchors. Verify a damaged lock is visible and independent valid anchors still produce triage. |
| 4 | Medium / low | The sentinel collector silently skips unreadable package members and long lines. The target can still have a successful preload report. See `preload_protocol.py:208-231,413-430,459-464`. | Report unreadable members and skipped-line counts. Test that losing a sibling during the scan yields partial coverage and retains readable entries. |
| 5 | Medium / moderate | Cache writers share a temporary pathname. Concurrent scans can interfere before replacement, and replacing the cache before report delivery can suppress evidence on retry. See `surface_scan.py:229-256,285-295,334-355,399-404`. | Use unique temporary files, define single-writer ownership or lock updates, and checkpoint after successful output. Exercise overlapping writers and an interrupted output stream. |
