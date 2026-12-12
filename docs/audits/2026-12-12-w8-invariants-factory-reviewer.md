# Factory reviewer invariant and approval audit

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. The inventory separates the registry contract, its marker locations and the scope of the cited test evidence. Test references identify source coverage only.

### FACT-10

An error, a timeout or an unparseable answer gives no pass, no enqueue and no token. [projects/factory/INVARIANTS.yaml:98](../../projects/factory/INVARIANTS.yaml#L98)

Markers: [projects/factory/reviewer/review/engine.go:3](../../projects/factory/reviewer/review/engine.go#L3), [projects/factory/reviewer/review/verdict.go:2](../../projects/factory/reviewer/review/verdict.go#L2).

Related coverage: `GateRevalidationErrorsCannotPropagateAnOldPass` in [projects/factory/reviewer/review/engine_test.go:4523](../../projects/factory/reviewer/review/engine_test.go#L4523).

### FACT-11

A pass and an approval count only for the head commit they name. [projects/factory/INVARIANTS.yaml:117](../../projects/factory/INVARIANTS.yaml#L117)

Markers: [projects/factory/reviewer/review/gate.go:1](../../projects/factory/reviewer/review/gate.go#L1).

Related coverage: `HumanGateByPathHoldsUntilApprovalOnTheHead` in [projects/factory/reviewer/review/engine_test.go:2897](../../projects/factory/reviewer/review/engine_test.go#L2897).

### FACT-18

After a definitive refusal of the first goal send, the next poll prepares a fresh session. [projects/factory/INVARIANTS.yaml:193](../../projects/factory/INVARIANTS.yaml#L193)

Markers: [projects/factory/reviewer/review/goal.go:1185](../../projects/factory/reviewer/review/goal.go#L1185).

Related coverage: `RefusedGoalUsesFreshSessionOnNextPoll` in [projects/factory/reviewer/review/provenance_test.go:658](../../projects/factory/reviewer/review/provenance_test.go#L658).

### FACT-20

After restart, the reviewer cancels a recently closed PR's persisted review root once a check completion succeeds. [projects/factory/INVARIANTS.yaml:249](../../projects/factory/INVARIANTS.yaml#L249)

Markers: [projects/factory/reviewer/review/engine.go:4](../../projects/factory/reviewer/review/engine.go#L4).

Related coverage: `RestartAfterCloseEndsPausedRootOnce` in [projects/factory/reviewer/review/quota_test.go:792](../../projects/factory/reviewer/review/quota_test.go#L792).

### FACT-302

The goal reasons API serves only the reply the published check selected, for the reviewed head and its current issue evidence digest. [projects/factory/INVARIANTS.yaml:165](../../projects/factory/INVARIANTS.yaml#L165)

Markers: [projects/factory/reviewer/review/engine.go:1459](../../projects/factory/reviewer/review/engine.go#L1459), [projects/factory/reviewer/review/goalapi.go:49](../../projects/factory/reviewer/review/goalapi.go#L49), [projects/factory/reviewer/review/goalapi_test.go:15](../../projects/factory/reviewer/review/goalapi_test.go#L15), [projects/factory/reviewer/review/goalapi_test.go:149](../../projects/factory/reviewer/review/goalapi_test.go#L149).

Related coverage: `GoalReasonsAPIServesTheSelectedReplyForAHead` in [projects/factory/reviewer/review/goalapi_test.go:19](../../projects/factory/reviewer/review/goalapi_test.go#L19).

### FACT-406

Within a native issue priority and an author priority, the reviewer starts the longest eligible head wait across polls and forks. A shared-head hold resets that wait. [projects/factory/INVARIANTS.yaml:92](../../projects/factory/INVARIANTS.yaml#L92)

Markers: [projects/factory/reviewer/review/engine.go:1328](../../projects/factory/reviewer/review/engine.go#L1328).

Related coverage: `PrioritizeUsesHeadWaitWithinAuthorPriority` in [projects/factory/reviewer/review/engine_test.go:979](../../projects/factory/reviewer/review/engine_test.go#L979).

### FACT-633

The goal check can justify only listed exposure IDs under a trusted accepted issue, with a service-written note. [projects/factory/INVARIANTS.yaml:236](../../projects/factory/INVARIANTS.yaml#L236)

Markers: [projects/factory/reviewer/review/goal.go:1](../../projects/factory/reviewer/review/goal.go#L1), [projects/factory/reviewer/review/goal_test.go:1](../../projects/factory/reviewer/review/goal_test.go#L1), [projects/factory/reviewer/review/report.go:1](../../projects/factory/reviewer/review/report.go#L1).

Related coverage: `ExposureAcknowledgment` in [projects/factory/reviewer/review/goal_test.go:1063](../../projects/factory/reviewer/review/goal_test.go#L1063).

### FACT-9

The reviewer reads rules and context documents from the base commit. Initial review and reconciliation read invariant policy at the PR merge base. [projects/factory/INVARIANTS.yaml:65](../../projects/factory/INVARIANTS.yaml#L65)

Markers: [projects/factory/reviewer/review/engine.go:2](../../projects/factory/reviewer/review/engine.go#L2), [projects/factory/reviewer/review/rules.go:1](../../projects/factory/reviewer/review/rules.go#L1), [projects/factory/reviewer/review/rules_test.go:1](../../projects/factory/reviewer/review/rules_test.go#L1), [projects/factory/reviewer/review/verdict.go:1](../../projects/factory/reviewer/review/verdict.go#L1).

Related coverage: `CompletedPassRechecksChangedInvariantBase` in [projects/factory/reviewer/review/engine_test.go:3040](../../projects/factory/reviewer/review/engine_test.go#L3040).

### FACT-REVIEW-1

A comparison produces no lowering scope if any file lacks a filename or status, or a renamed file lacks its previous filename. [projects/factory/reviewer/INVARIANTS.yaml:2](../../projects/factory/reviewer/INVARIANTS.yaml#L2)

Markers: [projects/factory/reviewer/review/report.go:954](../../projects/factory/reviewer/review/report.go#L954).

Related coverage: `LaterScopeRejectsMalformedFiles` in [projects/factory/reviewer/review/report_test.go:1297](../../projects/factory/reviewer/review/report_test.go#L1297).

### FACT-REVIEW-2

Process-reported comparisons, including legacy receipts, can produce only an advisory. [projects/factory/reviewer/INVARIANTS.yaml:8](../../projects/factory/reviewer/INVARIANTS.yaml#L8)

Markers: [projects/factory/reviewer/review/regression.go:122](../../projects/factory/reviewer/review/regression.go#L122).

Related coverage: `RegressionComparisonVerdict` in [projects/factory/reviewer/review/simulation_test.go:94](../../projects/factory/reviewer/review/simulation_test.go#L94).

### FACT-REVIEW-3

The job holding the comparison publisher credential never checks out or runs pull request source. [projects/factory/reviewer/INVARIANTS.yaml:14](../../projects/factory/reviewer/INVARIANTS.yaml#L14)

Markers: [projects/factory/reviewer/regression-comparison.workflow.yml:32](../../projects/factory/reviewer/regression-comparison.workflow.yml#L32).

The publisher test checks for checkout and shell steps in the privileged job. [projects/factory/reviewer/regression_publish.test.mjs:16](../../projects/factory/reviewer/regression_publish.test.mjs#L16)

### HOME-1519-1

The reviewer gives each blocking finding on a later reviewed head of a PR exactly one round class. [projects/factory/INVARIANTS.yaml:501](../../projects/factory/INVARIANTS.yaml#L501)

Markers: [projects/factory/reviewer/review/rounds.go:98](../../projects/factory/reviewer/review/rounds.go#L98), [projects/factory/reviewer/specs/BUILD:12](../../projects/factory/reviewer/specs/BUILD#L12).

Related coverage: `RoundClassReplaysTheModel` in [projects/factory/reviewer/review/rounds_test.go:42](../../projects/factory/reviewer/review/rounds_test.go#L42).

### HOME-1519-2

A finding is classed late only when its anchor did not change since the first reviewed head and no rebase or merge of the base branch came after that head. [projects/factory/INVARIANTS.yaml:508](../../projects/factory/INVARIANTS.yaml#L508)

Markers: [projects/factory/reviewer/review/rounds.go:99](../../projects/factory/reviewer/review/rounds.go#L99), [projects/factory/reviewer/specs/BUILD:13](../../projects/factory/reviewer/specs/BUILD#L13).

Related coverage: `RoundClassReplaysTheModel` in [projects/factory/reviewer/review/rounds_test.go:42](../../projects/factory/reviewer/review/rounds_test.go#L42).

### HOME-1519-3

A re-review of one head never records a second class for a finding of that head. [projects/factory/INVARIANTS.yaml:515](../../projects/factory/INVARIANTS.yaml#L515)

Markers: [projects/factory/reviewer/review/rounds.go:161](../../projects/factory/reviewer/review/rounds.go#L161), [projects/factory/reviewer/specs/BUILD:14](../../projects/factory/reviewer/specs/BUILD#L14).

Related coverage: `RoundRecordKeepsTheHeadsRecordOnAReReview` in [projects/factory/reviewer/review/rounds_test.go:84](../../projects/factory/reviewer/review/rounds_test.go#L84).

### HOME-1519-4

In the delivery-metrics snapshot, an unknown class or a later head without a record enters no rate numerator or denominator. [projects/factory/INVARIANTS.yaml:523](../../projects/factory/INVARIANTS.yaml#L523)

Markers: [projects/factory/reviewer/specs/BUILD:15](../../projects/factory/reviewer/specs/BUILD#L15).

The model target is registered in [projects/factory/reviewer/specs/BUILD:12](../../projects/factory/reviewer/specs/BUILD#L12). Its delivery-metrics implementation is outside reviewer scope. [projects/factory/INVARIANTS.yaml:523](../../projects/factory/INVARIANTS.yaml#L523)

### HOME-1519-5

The delivery-metrics snapshot counts a CI failure as a flake only when a pass followed on the identical git tree. [projects/factory/INVARIANTS.yaml:530](../../projects/factory/INVARIANTS.yaml#L530)

Markers: [projects/factory/reviewer/specs/BUILD:16](../../projects/factory/reviewer/specs/BUILD#L16).

The model target is registered in [projects/factory/reviewer/specs/BUILD:12](../../projects/factory/reviewer/specs/BUILD#L12). Its delivery-metrics implementation is outside reviewer scope. [projects/factory/INVARIANTS.yaml:530](../../projects/factory/INVARIANTS.yaml#L530)

### HOME-1520-4

The reviewer eval refuses a second case for one escaped defect and an escape case without an answer. [projects/factory/INVARIANTS.yaml:562](../../projects/factory/INVARIANTS.yaml#L562)

Markers: [projects/factory/reviewer/eval/score.py:23](../../projects/factory/reviewer/eval/score.py#L23).

Related coverage: `escape_cases_need_an_answer_and_one_case_each` in [projects/factory/reviewer/eval/score_test.py:52](../../projects/factory/reviewer/eval/score_test.py#L52).

### HOME-171-1

Reviewer evaluation credits check recall only when an answer-matched agent finding blocks the replay. [projects/factory/INVARIANTS.yaml:288](../../projects/factory/INVARIANTS.yaml#L288)

Markers: [projects/factory/reviewer/eval/score.py:104](../../projects/factory/reviewer/eval/score.py#L104).

Related coverage: `unrelated_block_does_not_earn_check_credit` in [projects/factory/reviewer/eval/score_test.py:9](../../projects/factory/reviewer/eval/score_test.py#L9).

### HOME-1728-1

A head that has waited StarveAfter for a review starts before every fresher head, oldest wait first, whatever their issue priorities, so no priority holds a head back for ever. [projects/factory/INVARIANTS.yaml:583](../../projects/factory/INVARIANTS.yaml#L583)

Markers: [projects/factory/reviewer/review/engine.go:1329](../../projects/factory/reviewer/review/engine.go#L1329), [projects/factory/reviewer/specs/BUILD:81](../../projects/factory/reviewer/specs/BUILD#L81).

Related coverage: `StarvedHeadStartsBeforePriority` in [projects/factory/reviewer/review/starve_test.go:16](../../projects/factory/reviewer/review/starve_test.go#L16).

### HOME-175-1

A finding decision binds to the prompt comment's body hash and updated_at until a review reports the finding fixed. [projects/factory/INVARIANTS.yaml:281](../../projects/factory/INVARIANTS.yaml#L281)

Markers: [projects/factory/reviewer/review/engine.go:1](../../projects/factory/reviewer/review/engine.go#L1), [projects/factory/reviewer/review/report.go:2](../../projects/factory/reviewer/review/report.go#L2).

Related coverage: `EditedVersionedDecisionNeedsNewComment` in [projects/factory/reviewer/review/report_test.go:1602](../../projects/factory/reviewer/review/report_test.go#L1602).

### HOME-193-1

A new human approver comment naming a blocking finding on a failed review triggers one review of that head. [projects/factory/INVARIANTS.yaml:111](../../projects/factory/INVARIANTS.yaml#L111)

Markers: [projects/factory/reviewer/review/engine.go:915](../../projects/factory/reviewer/review/engine.go#L915).

Related coverage: `MediumDecisionOnTheSameHead` in [projects/factory/reviewer/review/engine_test.go:2529](../../projects/factory/reviewer/review/engine_test.go#L2529).

### HOME-237-1

Each new unverified goal verdict has a labelled explanation in the private review reply. [projects/factory/INVARIANTS.yaml:146](../../projects/factory/INVARIANTS.yaml#L146)

Markers: [projects/factory/reviewer/review/goal.go:499](../../projects/factory/reviewer/review/goal.go#L499).

Related coverage: `RoleVerdictsFormatsAndReasons` in [projects/factory/reviewer/review/goal_test.go:1379](../../projects/factory/reviewer/review/goal_test.go#L1379).

### HOME-278-1

The default human gate covers the files that configure its lists, determine its verdict or define its required check. [projects/factory/INVARIANTS.yaml:243](../../projects/factory/INVARIANTS.yaml#L243)

Markers: [projects/factory/reviewer/config/config.go:1](../../projects/factory/reviewer/config/config.go#L1), [projects/factory/reviewer/config/config_test.go:1](../../projects/factory/reviewer/config/config_test.go#L1).

Related coverage: `ParseAppliesDefaults` in [projects/factory/reviewer/config/config_test.go:30](../../projects/factory/reviewer/config/config_test.go#L30).

### HOME-423-1

A failed prior review state read defers review until a later poll and preserves the saved check state. [projects/factory/INVARIANTS.yaml:365](../../projects/factory/INVARIANTS.yaml#L365)

Markers: [projects/factory/reviewer/review/engine.go:463](../../projects/factory/reviewer/review/engine.go#L463).

Related coverage: `PriorStateReplayRetriesRateLimit` in [projects/factory/reviewer/review/engine_test.go:5757](../../projects/factory/reviewer/review/engine_test.go#L5757).

### HOME-574-1

A reviewer waits for unrecorded turns in its prior review session to end before dispatching another review. [projects/factory/INVARIANTS.yaml:85](../../projects/factory/INVARIANTS.yaml#L85)

Markers: [projects/factory/reviewer/review/engine.go:2472](../../projects/factory/reviewer/review/engine.go#L2472), [projects/factory/reviewer/review/session.go:129](../../projects/factory/reviewer/review/session.go#L129), [projects/factory/reviewer/review/session_test.go:667](../../projects/factory/reviewer/review/session_test.go#L667).

Related coverage: `UnrecordedRunningTurnIsCancelled` in [projects/factory/reviewer/review/session_test.go:668](../../projects/factory/reviewer/review/session_test.go#L668).

### HOME-640-1

Each deferred finding ID on a merged reviewed head files one undelegated Backlog issue per pull request. [projects/factory/INVARIANTS.yaml:341](../../projects/factory/INVARIANTS.yaml#L341)

Markers: [projects/factory/reviewer/review/report.go:1526](../../projects/factory/reviewer/review/report.go#L1526).

Related coverage: `DeferredDetailsFitPassingState` in [projects/factory/reviewer/review/report_test.go:1625](../../projects/factory/reviewer/review/report_test.go#L1625).

### HOME-650-1

A traced review keeps one root across restarts, including when tracing starts mid-review or later pushes supersede its head. [projects/factory/INVARIANTS.yaml:35](../../projects/factory/INVARIANTS.yaml#L35)

Markers: [projects/factory/reviewer/review/engine.go:2829](../../projects/factory/reviewer/review/engine.go#L2829).

Related coverage: `RestartedReviewKeepsOneRoot` in [projects/factory/reviewer/review/quota_test.go:408](../../projects/factory/reviewer/review/quota_test.go#L408).

### HOME-756-1

The reviewer defers a factory PR's medium findings at the review cap only when the cap marker is in a PR body the factory App wrote last. [projects/factory/INVARIANTS.yaml:306](../../projects/factory/INVARIANTS.yaml#L306)

Markers: [projects/factory/reviewer/review/engine.go:179](../../projects/factory/reviewer/review/engine.go#L179).

Related coverage: `ReviewCapDefersMedium` in [projects/factory/reviewer/review/engine_test.go:5641](../../projects/factory/reviewer/review/engine_test.go#L5641).

### HOME-756-2

A medium finding deferred at the review cap stays in the review state until a later head accounts for it. [projects/factory/INVARIANTS.yaml:313](../../projects/factory/INVARIANTS.yaml#L313)

Markers: [projects/factory/reviewer/review/report.go:890](../../projects/factory/reviewer/review/report.go#L890).

Related coverage: `ReviewCapKeepsAccountingHolds` in [projects/factory/reviewer/review/engine_test.go:5692](../../projects/factory/reviewer/review/engine_test.go#L5692).

## Approval and waiver decisions

- A path, label or weakened invariant can require human review. [projects/factory/reviewer/review/gate.go:641](../../projects/factory/reviewer/review/gate.go#L641) · [projects/factory/reviewer/review/engine_test.go:2980](../../projects/factory/reviewer/review/engine_test.go#L2980)
- Only the latest decisive review by a configured approver can clear the hold. It must name the current head and satisfy the hold snapshot or acknowledgement check. [projects/factory/reviewer/review/gate.go:681](../../projects/factory/reviewer/review/gate.go#L681) · [projects/factory/reviewer/review/report_test.go:783](../../projects/factory/reviewer/review/report_test.go#L783)
- The authorship waiver checks maintenance provenance and walks ref events back to branch creation with a continuous SHA chain and allowed actors. [projects/factory/reviewer/review/gate.go:184](../../projects/factory/reviewer/review/gate.go#L184) · [projects/factory/reviewer/review/engine_test.go:146](../../projects/factory/reviewer/review/engine_test.go#L146)
- Skipping model review additionally requires the binding opt-in, an eligible head, no configured Semgrep check and a clear recovered gate. [projects/factory/reviewer/review/authorapproved.go:26](../../projects/factory/reviewer/review/authorapproved.go#L26) · [projects/factory/reviewer/review/authorapproved_test.go:8](../../projects/factory/reviewer/review/authorapproved_test.go#L8)
- Reconciliation refreshes approvals after publication. Read failures must prevent a stale pass from reaching delivery. [projects/factory/reviewer/review/verdict.go:548](../../projects/factory/reviewer/review/verdict.go#L548) · [projects/factory/reviewer/review/engine_test.go:4523](../../projects/factory/reviewer/review/engine_test.go#L4523)
- A reused review still needs approval for the new head. [projects/factory/reviewer/review/reuse.go:1](../../projects/factory/reviewer/review/reuse.go#L1) · [projects/factory/reviewer/review/reuse_test.go:352](../../projects/factory/reviewer/review/reuse_test.go#L352)
- A shared head can require recovery before success propagates to the merge group. [projects/factory/reviewer/review/verdict.go:93](../../projects/factory/reviewer/review/verdict.go#L93) · [projects/factory/reviewer/review/verdict_boundary_test.go:25](../../projects/factory/reviewer/review/verdict_boundary_test.go#L25)
- A human finding decision is scoped to the recorded comment version. [projects/factory/reviewer/review/verdict.go:253](../../projects/factory/reviewer/review/verdict.go#L253) · [projects/factory/reviewer/review/report_test.go:1602](../../projects/factory/reviewer/review/report_test.go#L1602)
- Coordinator rulings can move named open criteria. The model cannot designate criteria as ruled. [projects/factory/reviewer/review/hold_ruling.go:59](../../projects/factory/reviewer/review/hold_ruling.go#L59) · [projects/factory/reviewer/review/hold_ruling_test.go:149](../../projects/factory/reviewer/review/hold_ruling_test.go#L149)
- Security rows are excluded from arbiter judgment. Suspension affects the effective decision. [projects/factory/reviewer/review/arbiter.go:249](../../projects/factory/reviewer/review/arbiter.go#L249) · [projects/factory/reviewer/review/arbiter_test.go:1077](../../projects/factory/reviewer/review/arbiter_test.go#L1077)
- A changed scan can block a previously passing assessment. [projects/factory/reviewer/review/semgrep.go:152](../../projects/factory/reviewer/review/semgrep.go#L152) · [projects/factory/reviewer/review/semgrep_test.go:159](../../projects/factory/reviewer/review/semgrep_test.go#L159)
- Goal class changes which criteria advise or block. [projects/factory/reviewer/review/goal.go:1](../../projects/factory/reviewer/review/goal.go#L1) · [projects/factory/reviewer/review/goal_class_test.go:140](../../projects/factory/reviewer/review/goal_class_test.go#L140)
- Issue evidence uses the project membership mapping and revalidates the evidence digest on completed checks. [projects/factory/reviewer/review/issues.go:274](../../projects/factory/reviewer/review/issues.go#L274) · [projects/factory/reviewer/review/issues.go:633](../../projects/factory/reviewer/review/issues.go#L633) · [projects/factory/reviewer/review/issues_test.go:424](../../projects/factory/reviewer/review/issues_test.go#L424)
- Enqueue separately requires a passing verdict, an allowlisted author and green checks. The final queue read checks draft, base, head and labels. The mutation supplies the expected SHA. [projects/factory/reviewer/review/engine.go:4044](../../projects/factory/reviewer/review/engine.go#L4044) · [projects/factory/reviewer/review/engine.go:4063](../../projects/factory/reviewer/review/engine.go#L4063) · [projects/factory/reviewer/review/engine_test.go:4523](../../projects/factory/reviewer/review/engine_test.go#L4523)

## Formal verification scope

- [projects/factory/reviewer/specs/goal_verdict/goal_verdict.cfg:7](../../projects/factory/reviewer/specs/goal_verdict/goal_verdict.cfg#L7) checks `INVARIANTS TypeOK NoFalseDefectOnPassingPR ValidReplyNotCorrupted RealBlockerNeverPasses RetriesBounded`.
- [projects/factory/reviewer/specs/goal_verdict/goal_verdict_bug_concat_artifacts.cfg:9](../../projects/factory/reviewer/specs/goal_verdict/goal_verdict_bug_concat_artifacts.cfg#L9) checks `INVARIANTS TypeOK ValidReplyNotCorrupted`.
- [projects/factory/reviewer/specs/goal_verdict/goal_verdict_bug_parse_as_defect.cfg:9](../../projects/factory/reviewer/specs/goal_verdict/goal_verdict_bug_parse_as_defect.cfg#L9) checks `INVARIANTS TypeOK NoFalseDefectOnPassingPR`.
- [projects/factory/reviewer/specs/goal_verdict/goal_verdict_witness.cfg:8](../../projects/factory/reviewer/specs/goal_verdict/goal_verdict_witness.cfg#L8) checks `INVARIANTS TypeOK NoPunctuatedPass`.
- [projects/factory/reviewer/specs/review_rounds.cfg:9](../../projects/factory/reviewer/specs/review_rounds.cfg#L9) checks `INVARIANTS TypeOK OneClass LateSound NoDoubleCount UnknownOutsideRates FlakeSameTree`.
- [projects/factory/reviewer/specs/review_rounds_bug_flake_any_tree.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_flake_any_tree.cfg#L9) checks `INVARIANTS TypeOK FlakeSameTree`.
- [projects/factory/reviewer/specs/review_rounds_bug_late_on_rebase.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_late_on_rebase.cfg#L9) checks `INVARIANTS TypeOK LateSound`.
- [projects/factory/reviewer/specs/review_rounds_bug_late_since_previous.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_late_since_previous.cfg#L9) checks `INVARIANTS TypeOK LateSound`.
- [projects/factory/reviewer/specs/review_rounds_bug_no_missed.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_no_missed.cfg#L9) checks `INVARIANTS TypeOK OneClass`.
- [projects/factory/reviewer/specs/review_rounds_bug_rereview_append.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_rereview_append.cfg#L9) checks `INVARIANTS TypeOK NoDoubleCount`.
- [projects/factory/reviewer/specs/review_rounds_bug_unknown_in_rate.cfg:9](../../projects/factory/reviewer/specs/review_rounds_bug_unknown_in_rate.cfg#L9) checks `INVARIANTS TypeOK UnknownOutsideRates`.
- [projects/factory/reviewer/specs/review_rounds_witness_flake.cfg:9](../../projects/factory/reviewer/specs/review_rounds_witness_flake.cfg#L9) checks `INVARIANTS TypeOK NoFlakeMeasured`.
- [projects/factory/reviewer/specs/review_rounds_witness_late.cfg:9](../../projects/factory/reviewer/specs/review_rounds_witness_late.cfg#L9) checks `INVARIANTS TypeOK NoLateRecorded`.
- [projects/factory/reviewer/specs/review_session.cfg:4](../../projects/factory/reviewer/specs/review_session.cfg#L4) checks `INVARIANTS LookupOwner SweepCoverage`.
- [projects/factory/reviewer/specs/review_session_bug_inspect.cfg:4](../../projects/factory/reviewer/specs/review_session_bug_inspect.cfg#L4) checks `INVARIANTS LookupOwner`.
- [projects/factory/reviewer/specs/review_session_bug_replay.cfg:4](../../projects/factory/reviewer/specs/review_session_bug_replay.cfg#L4) checks `INVARIANTS LookupOwner`.
- [projects/factory/reviewer/specs/review_session_bug_sweep.cfg:4](../../projects/factory/reviewer/specs/review_session_bug_sweep.cfg#L4) checks `INVARIANTS SweepCoverage`.
- [projects/factory/reviewer/specs/review_session_witness.cfg:4](../../projects/factory/reviewer/specs/review_session_witness.cfg#L4) checks `INVARIANTS NoMixedLookup`.
- [projects/factory/reviewer/specs/review_start.cfg:8](../../projects/factory/reviewer/specs/review_start.cfg#L8) checks `INVARIANTS TypeOK StarvedPrefix StarvedBounded`.
- [projects/factory/reviewer/specs/review_start_bug_no_aging.cfg:9](../../projects/factory/reviewer/specs/review_start_bug_no_aging.cfg#L9) checks `INVARIANTS TypeOK StarvedPrefix StarvedBounded`.
- [projects/factory/reviewer/specs/review_start_witness.cfg:8](../../projects/factory/reviewer/specs/review_start_witness.cfg#L8) checks `INVARIANTS TypeOK StarvedPrefix NoPromotion`.

## Prioritized remediation

1. **High — establish end-to-end failure and head binding.** Both cross-service records are explicitly unproven. Exercise timeout, malformed reply and superseded head through reviewer and dispatch together. Require zero enqueues and token grants for each input before promoting either record. [projects/factory/INVARIANTS.yaml:98](../../projects/factory/INVARIANTS.yaml#L98) · [projects/factory/INVARIANTS.yaml:117](../../projects/factory/INVARIANTS.yaml#L117)
2. **Medium — constrain publisher steps structurally.** The current negative assertion recognizes checkout and shell steps. Add a parsed step allowlist and a negative fixture with an unexpected action. Require the fixture to fail and the shipped publisher to pass. [projects/factory/reviewer/regression_publish.test.mjs:16](../../projects/factory/reviewer/regression_publish.test.mjs#L16) · [projects/factory/reviewer/regression-comparison.workflow.yml:33](../../projects/factory/reviewer/regression-comparison.workflow.yml#L33)
3. **Medium — separate skip policy from historical attribution.** The implementation comment attributes the skip to a dated decision. Independent authorization for that historical claim was not verified. Link a reviewable policy decision or describe just the configured behavior. Verify the skip still requires opt-in and recomputes authorship after ref changes. [projects/factory/reviewer/review/authorapproved.go:17](../../projects/factory/reviewer/review/authorapproved.go#L17) · [projects/factory/reviewer/review/authorapproved_test.go:95](../../projects/factory/reviewer/review/authorapproved_test.go#L95)
