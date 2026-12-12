# Which INTSEC signals survive triage?

The weekly audit remembers a finding across runs by fingerprint. The scanner sync mirrors upstream state by product and finding ID. These identities answer different questions. The recommendations below rank consequences visible in code. Production frequency and false-positive rates remain unmeasured.

```mermaid
flowchart LR
  Harness[Audit agent] -->|returns records| Audit[Audit job]
  Audit -->|files new fingerprints| Tracker[INTSEC]
  Sources[Semgrep and Dependabot] -->|supply findings| Sync[Scanner sync]
  Sync -->|reconciles owned issues| Tracker
  Tracker -->|supplies pending scanner findings| Triage[Triage job]
  Triage -->|applies supported dismissals| Sources
  Triage -->|files neutral fix tasks| Fix[Fix project]
```

The audit starts a fresh session. Triage uses its own worker pool. The job holds the credentials for tracker writes and scanner actions. The agent supplies a verdict. The chart requires scanner sync for triage and checks the fix project during rendering. [Audit template](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/templates/intsec-audit.yaml#L1-L37) · [Triage template](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/templates/intsec-triage.yaml#L1-L45) · [Job credentials](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/templates/intsec-triage.yaml#L335-L367)

## High priority: distinguish advisory overlap from actionable coverage

For the configured repository on main, `snapshot` collects Supply Chain advisory tuples before testing status or reachability. It admits open reachable Supply Chain findings, high or critical Code findings, and open Secrets findings. Fixed or ignored rows can close an issue. Intermediate states preserve it. [Selection and evidence](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L137-L242)

`dependabot` compares normalized ecosystem, package and advisory identifiers, including aliases. The match spans manifests. A matching Supply Chain row can therefore suppress a high Dependabot alert even when neither source produces an open issue. Uncovered high or critical alerts share one issue per GHSA. Its description lists qualifying alert numbers in order. [Grouping](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L245-L315) · [Cross-manifest fixture](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/semgrep_sync_test.py#L635-L674)

Keep an explicit upstream ignore as a suppression decision. For a fixed row, require evidence that it covers the affected manifest before suppressing an open alert. This can create another ticket when sources disagree about paths. Extend the cross-manifest fixture with a fixed row and an open high alert in another manifest. Require one Dependabot issue across two polls.

## High priority: carry evidence from a fix ticket to closure

`FixDescription` asks the implementer for a live invariant and the test proving it. A rotation ticket instead asks for credential rotation. The closure runbook requires merged enforcement, verification on the deployed object, then closure of both tickets. The sync can independently move a scanner issue to completed when the upstream record disappears. Board state alone supplies no deployment evidence. [Ticket text](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsectriage/triage.go#L618-L637) · [Closure sequence](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/docs/runbooks/threat-model-maintenance.md#L28-L36) · [Missing findings](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L453-L483)

For example, HOME-392-1 binds the sync identity's creation route to two mechanisms and an integration test. The checker validates registry rows and source markers. A valid citation identifies the proof to inspect. [Registry row](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/INVARIANTS.yaml#L158-L164) · [Integration test](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/tests/itsaplan/deferred.test.ts#L427-L455) · [Registry checks](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/bazel/tools/format/invariants/check_invariants.py#L42-L124)

Record the invariant ID, tested revision and deployed check on the private fix record before closing it. This adds a manual check per fix. Review one completed fix by locating its mechanism and running its named test against both the fix and its parent. Confirm the test fails for the intended reason on the parent. Check the deployed revision separately.

## Medium priority: preserve audit findings beyond the filing cap

`parseEnvelope` checks the subsystem, base, commit format and toolchain fields. `Record.check` binds each record to the envelope head and validates its severity and fingerprint. The connector accepts the harness fingerprint as an opaque token. These checks establish record consistency. They do not independently confirm the underlying defect. [Envelope validation](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsecaudit/audit.go#L322-L365) · [Record validation](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsecaudit/audit.go#L430-L475)

`Job.Run` reads active and archived descriptions for known fingerprints. It deduplicates again within the batch, sorts by severity and files up to the cap. A failed create preserves the cursor for replay. A successful capped batch advances the cursor and records the skipped count. An archived fingerprint also suppresses a later occurrence with the same identity. [History and session](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsecaudit/run.go#L93-L127) · [Filing and cursor](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsecaudit/run.go#L146-L181)

Persist accepted overflow fingerprints and records privately until filed. This retains lower-severity findings but adds state and cleanup work. Test a batch one record above the cap. Restart after filing the first batch and require each fingerprint to appear exactly once across both runs.

## Medium priority: distinguish a quiet poll from a skipped poll

`sync` attempts Dependabot only with a GitHub client and at least one Supply Chain advisory tuple. An empty advisory set avoids duplicate issues during an incomplete poll. A consistently empty set also delays independent Dependabot findings. A failed GitHub fetch still allows Semgrep reconciliation. Only a successful Dependabot fetch marks that product complete, even with zero alerts. [Fetch and completion](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L506-L550) · [Empty snapshot fixture](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/semgrep_sync_test.py#L781-L801)

Expose the skip reason and last successful poll time per source. This adds telemetry without relaxing the completeness guard. Exercise disabled, empty-advisory, failed-fetch and successful-empty cases. Require only the last case to advance Dependabot freshness and close missing Dependabot issues.

## Low priority: distinguish scanner action from a request for dismissal

`reconcile` requires the sync label, finding marker and creation history attributable to the sync identity. It includes archived issues and rejects duplicate owned keys. It restores a qualifying archived issue and defers linked-issue conflicts. Empty Semgrep products cannot bulk-close their issues. A nonempty product can close owned keys missing from its snapshot. [Ownership](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L366-L405) · [Reconciliation](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/chart/files/semgrep_sync.py#L406-L483)

For a false-positive verdict, triage requires confirmation of a Semgrep ignore and records additional IDs returned. For Dependabot it uses alert numbers from the finding and records dismissal after processing the group. The fallback adds a dismissal label. That label records a request for action. It supplies no upstream confirmation. [Job.apply](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/intsectriage/run.go#L526-L563)

Report confirmed ignores, confirmed dismissals and requests separately. This preserves the meaning of each count at the cost of another reporting dimension. Exercise a confirmed ignore, a partially failed alert group and a label-only outcome. Require the partial failure to leave the verdict pending and the label-only outcome to count solely as a request.
