# Python tooling safety audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-python-tooling-safety-audit.md)._

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Line numbers in each section are relative to its named repository directory. Verification criteria below describe proposed tests.

## `projects/factory/preflight`

| File and inspected lines | Boundary or evidence |
| --- | --- |
| [BUILD:1–105](../../projects/factory/preflight/BUILD#L1) | The library and three CLI entry points share five pytest targets. |
| [README.md:1–200](../../projects/factory/preflight/README.md#L1) | Operator guide for scan, preload and fidelity reports. |
| [__init__.py:1–1](../../projects/factory/preflight/__init__.py#L1) | Package initializer. |
| [fidelity_audit.py:1–790](../../projects/factory/preflight/fidelity_audit.py#L1) | Git uses argument vectors, checked status and a 120-second timeout. Tree reads buffer complete blobs. Directory mode walks and reads both trees before the CLI error handler (80–141, 765–786). |
| [fidelity_audit_test.py:1–800](../../projects/factory/preflight/fidelity_audit_test.py#L1) | Tests cover deterministic findings, unavailable triage, enforcement and real Git snapshots. The fixture invokes Git with explicit arguments (337–380, 382–470). |
| [invariants.py:1–187](../../projects/factory/preflight/invariants.py#L1) | Strict in-process catalogue parser and repository discovery. Parse failures propagate to callers (40–153, 154–187). |
| [invariants_test.py:1–110](../../projects/factory/preflight/invariants_test.py#L1) | Real catalogue comparison, unsupported shapes and temporary repository discovery (12–63, 90–110). |
| [preload_protocol.py:1–468](../../projects/factory/preflight/preload_protocol.py#L1) | Reads analyzer JSON from disk. Sentinel reads skip OS errors, while top-level input errors produce stderr and exit 2 (208–226, 433–465). |
| [preload_protocol_test.py:1–391](../../projects/factory/preflight/preload_protocol_test.py#L1) | Temporary repository fixtures exercise inventory changes, CLI JSON and unavailable model responses (118–132, 204–241, 325–391). |
| [surface_scan.py:1–408](../../projects/factory/preflight/surface_scan.py#L1) | Bazel receives an argv list, checked status and a timeout. Failed source reads are counted. Cache writes replace a sibling file (109–139, 229–255, 275–286, 399–404). |
| [surface_scan_test.py:1–368](../../projects/factory/preflight/surface_scan_test.py#L1) | Tests inject the query runner and verify caching, CLI failure and retained deterministic results (221–285, 286–368). |
| [workers_ai.py:1–316](../../projects/factory/preflight/workers_ai.py#L1) | HTTP transport uses a deadline, refuses redirects and bounds response reads. Transport, status and malformed payload failures become structured results (93–108, 170–198). |
| [workers_ai_test.py:1–284](../../projects/factory/preflight/workers_ai_test.py#L1) | Tests cover absent authorization, model allowlist, offline behavior, failure labels and budgets (66–165, 204–284). |

## `projects/factory/t3_usage`

| File and inspected lines | Boundary or evidence |
| --- | --- |
| [BUILD:1–35](../../projects/factory/t3_usage/BUILD#L1) | Registers reader and comparison libraries and tests. |
| [README.md:1–29](../../projects/factory/t3_usage/README.md#L1) | Private local exports require operator-managed files. Shell redirection creates the outputs and revert leaves them in place (3–16, 21–29). |
| [compare.py:1–124](../../projects/factory/t3_usage/compare.py#L1) | Reads whole local JSON documents and prints the comparison without child processes or temporary files. Invalid windows raise ValueError. JSON and schema errors reach the CLI unhandled (14–15, 77–124). |
| [compare_test.py:1–61](../../projects/factory/t3_usage/compare_test.py#L1) | Tests verify unknown totals and mismatched windows at function level (39–61). |
| [export.sql:1–16](../../projects/factory/t3_usage/export.sql#L1) | SQL export supplies the aggregate input to compare. |
| [reader.py:1–57](../../projects/factory/t3_usage/reader.py#L1) | Streams stdin, counts malformed rows, restricts labels and marks invalid counts unknown. Groups accumulate in memory until the final stdout write (15–57). |
| [reader_test.py:1–31](../../projects/factory/t3_usage/reader_test.py#L1) | Checks invalid bytes, label suppression and malformed versus unknown counts (15–31). |

## `projects/factory/browser-comparison`

| File and inspected lines | Boundary or evidence |
| --- | --- |
| [BUILD:1–19](../../projects/factory/browser-comparison/BUILD#L1) | Registers supervisor and trial tests. Neither target includes capture.py as test data (3–19). |
| [README.md:1–22](../../projects/factory/browser-comparison/README.md#L1) | Linux, procfs, Chromium, Python and Node prerequisites, installation and trial contract (3–22). |
| [capture.py:1–77](../../projects/factory/browser-comparison/capture.py#L1) | Checks initial URL scheme and host, creates a temporary profile, runs CLI and Node with argv under a 60-second alarm, validates before copying and calls cleanup in finally (24–35, 49–73). |
| [cleanup_test.py:1–54](../../projects/factory/browser-comparison/cleanup_test.py#L1) | Uses a fixed shell command solely to create a detached test child. Simulates an empty procfs read and verifies kill and reap on interrupt and alarm (13–54). |
| [compare.py:1–202](../../projects/factory/browser-comparison/compare.py#L1) | CLI and MCP use argv. MCP checks response IDs, tool errors and early EOF. Each trial creates a private directory, arms a deadline and calls cleanup before reporting zero children. Version discovery precedes trial supervision (26–82, 85–101, 112–161, 164–188). |
| [example-run.json:1–48](../../projects/factory/browser-comparison/example-run.json#L1) | Recorded six-trial report, a fixture for inspection. |
| [fixture.html:1–11](../../projects/factory/browser-comparison/fixture.html#L1) | Static browser input used for snapshot and screenshot checks. |
| [package-lock.json:1–83](../../projects/factory/browser-comparison/package-lock.json#L1) | Resolved npm dependency inventory. |
| [package.json:1–9](../../projects/factory/browser-comparison/package.json#L1) | Declares browser driver and PNG dependencies. |
| [trial_test.py:1–46](../../projects/factory/browser-comparison/trial_test.py#L1) | FACT-BROWSER-1 test substitutes command execution and child enumeration. It verifies distinct workspaces and refusal to report success past the cleanup deadline (19–46). |
| [validate.cjs:1–9](../../projects/factory/browser-comparison/validate.cjs#L1) | Decodes the PNG and checks viewport dimensions and the fixture pixel (4–9). |

The catalogue names fresh sessions and verified cleanup as the two requirements of FACT-BROWSER-1. The trial test covers both with substitutes. The cleanup test independently exercises a real detached process under two signals. [Catalogue lines 5–10](../../projects/factory/INVARIANTS.yaml#L5) · [trial_test.py:19–46](../../projects/factory/browser-comparison/trial_test.py#L19) · [cleanup_test.py:13–54](../../projects/factory/browser-comparison/cleanup_test.py#L13)

## Prioritized remediation and acceptance tests

1. **Isolate concurrent cache writes.** The fixed sibling name allows two writers to open the same staging file before either replaces the destination. Use an exclusively created temporary sibling and clean it on failure. Synchronize two writers and require both to finish with one complete, parseable cache. Inject a replace failure and verify the prior cache survives with no staging residue. [surface_scan.py:246–255](../../projects/factory/preflight/surface_scan.py#L246) · [surface_scan_test.py:221–261](../../projects/factory/preflight/surface_scan_test.py#L221)
2. **Distinguish missing input from an empty audit.** Directory snapshots use os.walk without an error callback. A missing root can yield an empty snapshot, while an unreadable file can raise before the CLI handler. Require a missing tree and a simulated file read failure to produce exit 2, a path on stderr and no success report. For preload, simulate an unreadable sibling and require its path in the report so consumers can distinguish incomplete sentinel coverage. [fidelity_audit.py:80–94](../../projects/factory/preflight/fidelity_audit.py#L80) · [fidelity_audit.py:765–786](../../projects/factory/preflight/fidelity_audit.py#L765) · [preload_protocol.py:221–226](../../projects/factory/preflight/preload_protocol.py#L221)
3. **Cover browser startup and shutdown failures.** Version discovery has no timeout. The comparison driver handles SIGINT and SIGALRM, whereas capture also handles SIGTERM. Normal MCP shutdown waits without checking its return code. Use a stub version command that stalls, terminate a running trial and simulate a nonzero MCP exit. Require bounded failure, no surviving descendants and no successful trial record in each case. [compare.py:125–161](../../projects/factory/browser-comparison/compare.py#L125) · [compare.py:164–177](../../projects/factory/browser-comparison/compare.py#L164) · [capture.py:27–32](../../projects/factory/browser-comparison/capture.py#L27)
4. **Publish captures atomically.** The final copy opens the requested destination directly. A write failure can damage a previous valid capture. Stage beside the destination and replace after validation and successful cleanup. With an existing PNG, inject copy and cleanup failures separately and require a nonzero exit, identical prior bytes and no temporary sibling. Also test missing CLI discovery for an actionable diagnostic. [capture.py:24–34](../../projects/factory/browser-comparison/capture.py#L24) · [capture.py:57–73](../../projects/factory/browser-comparison/capture.py#L57)
5. **Give usage comparison failures a CLI contract.** Exercise missing files, invalid JSON and missing required fields through the executable. Require nonzero status, empty stdout and a concise diagnostic identifying the input without printing its contents. Retain the reader’s separate malformed-record accounting. [compare.py:14–15](../../projects/factory/t3_usage/compare.py#L14) · [compare.py:99–124](../../projects/factory/t3_usage/compare.py#L99) · [reader_test.py:21–31](../../projects/factory/t3_usage/reader_test.py#L21)
6. **Constrain repository input paths.** Both the file-list scanner and preload target reader join caller-supplied paths to a root before reading. Verify that resolved targets are within the intended tree, including symlink resolution. Test ordinary nested files and out-of-tree inputs, and assert rejected files are never read or sent to model triage. [surface_scan.py:279–286](../../projects/factory/preflight/surface_scan.py#L279) · [surface_scan.py:383–398](../../projects/factory/preflight/surface_scan.py#L383) · [preload_protocol.py:412–420](../../projects/factory/preflight/preload_protocol.py#L412)
