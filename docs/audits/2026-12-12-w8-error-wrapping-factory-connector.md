# Error identity and log severity in the factory connector

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Citations below use paths relative to `projects/factory/connector/`. Test citations identify assertions in source. Runtime log volumes were not measured.

## Boundary findings and remediation priorities

1. **High priority — distinguish a deleted create request from other failed preconditions.** The RPC adapter preserves a domain sentinel but formats the original status as text. Recovery then requires both the sentinel and an English substring before adding a second identity. A description change could send a deleted session down the ordinary failure path. Prefer a structured reason when the producer supports one. Verify deleted, unrelated and unknown reasons through the RPC adapter, including a changed human-readable description. The existing positive and negative fixtures construct the formatted errors directly (`kagent/session.go:350-360,463-473`, `kagent/a2a_test.go:569-589`, `dispatch/sessions.go:261-265`).
2. **Medium priority — verify the severity of a lost writer epoch.** The supervisor retries a joined ownership failure and warns once per failed epoch. The test asserts the retry count, digest continuity and propagation of the final error using the default logger. Capture records in that test and require exactly one warning for the lost epoch and none for the terminal configuration error at this layer (`cmd/connector/main.go:319-332`, `cmd/connector/main_test.go:41-65`).
3. **Medium priority — pin severity to the consequence of a skipped merge.** Ordinary skips log at Info. The human-owned and factory-active reasons upgrade to Warn because the issue remains open. Exercise each listed reason plus an ordinary skip with a recording handler. Require the expected level and issue, PR and reason fields (`dispatch/session_merge.go:820-827`, `store/session_merge.go:146-149`).
4. **Lower priority — exercise phase accounting with a wrapped outage.** The phase loop observes one result, except for admissions and outbox. A fatal result exits before the counter and error log. For a nonfatal phase error, verify one span event, counter increment and Error record with phase, then verify continuation. For the fatal case verify early return. The client classifier recognizes both wrapped cooldown and typed HTTP status through Is. Client tests check outage and deadline identity (`dispatch/engine.go:597-621`, `itsaplan/client.go:171-182`, `itsaplan/client_test.go:554-565,678`).
5. **Lower priority — retain wrap-aware HTTP classification across client and delivery.** The GitHub client uses As for credential retry. Delivery separately classifies rejected and unsent writes. Exercise each classifier with an extra context wrapper and require the same retry or reconciliation decision, especially for 408. Existing client assertions inspect status, attempts and the unsent type (`github/client.go:475`, `dispatch/delivery.go:1175-1176`, `github/github_test.go:607,1878`).

## Named sentinel contracts

The columns sample direct symbol references, preferring Is checks. Tests may also exercise a sentinel through its public adapter without naming it. Fixture references alone do not establish a behavioral assertion.

| Identity | Definition | Production reference | Test reference |
| --- | --- | --- | --- |
| `errRecoveryBusy` | `cmd/connector/runbook.go:231` | `cmd/connector/runbook.go:294`, `cmd/connector/runbook.go:299` | No direct reference found |
| `errActivationOwned` | `dispatch/activation.go:32` | `dispatch/activation.go:609`, `dispatch/activation.go:426` | No direct reference found |
| `errActivationUnqueued` | `dispatch/activation.go:33` | `dispatch/activation.go:612`, `dispatch/activation.go:549` | No direct reference found |
| `errActivationPermissions` | `dispatch/activation.go:34` | `dispatch/activation.go:597`, `dispatch/activation.go:302` | No direct reference found |
| `errActivationUnassessed` | `dispatch/activation.go:35` | `dispatch/activation.go:604`, `dispatch/activation.go:469` | No direct reference found |
| `errAdmissionChanged` | `dispatch/admission.go:35` | `dispatch/admission.go:588`, `dispatch/admission_activation.go:59` | No direct reference found |
| `errUnproven` | `dispatch/auto_attest.go:172` | `dispatch/auto_attest.go:117`, `dispatch/auto_attest.go:176` | No direct reference found |
| `errDeleteRequested` | `dispatch/auto_attest.go:176` | `dispatch/auto_attest.go:122`, `dispatch/auto_attest.go:299` | No direct reference found |
| `errDeliverySource` | `dispatch/delivery.go:1179` | `dispatch/delivery.go:254`, `dispatch/delivery.go:273` | No direct reference found |
| `errFenced` | `dispatch/engine.go:493` | `dispatch/engine.go:488` | No direct reference found |
| `ErrNoGoalReasons` | `dispatch/goal_reasons.go:50` | `dispatch/goal_reasons.go:305`, `dispatch/manual_goal_feedback.go:189` | `dispatch/goal_reasons_test.go:190`, `dispatch/goal_reasons_test.go:194` |
| `ErrNoJoeMessage` | `dispatch/joe_decisions.go:93` | `dispatch/joe_decisions.go:332`, `dispatch/joe_archive.go:58` | `dispatch/joe_decisions_test.go:633`, `dispatch/joe_decisions_test.go:645` |
| `ErrManualGoalUnavailable` | `dispatch/manual_goal_feedback.go:28` | `dispatch/manual_goal_feedback.go:278`, `dispatch/manual_goal_feedback.go:330` | `dispatch/manual_goal_feedback_test.go:152` |
| `errTriageRefusal` | `dispatch/planner_runs.go:1821` | `dispatch/planner.go:128`, `dispatch/planner_runs.go:748` | No direct reference found |
| `errLegacyRuntime` | `dispatch/provenance.go:23` | `dispatch/engine.go:2041`, `dispatch/provenance.go:153` | No direct reference found |
| `errRuntimeChanged` | `dispatch/provenance.go:24` | `dispatch/engine.go:2044`, `dispatch/provenance.go:116` | No direct reference found |
| `errWorkBranchMissing` | `dispatch/provenance.go:25` | `dispatch/engine.go:2049`, `dispatch/provenance.go:161` | No direct reference found |
| `errCallerUncertain` | `dispatch/reconciliation.go:19` | `dispatch/planner_runs.go:645`, `dispatch/provenance.go:39` | No direct reference found |
| `ErrGuardCleanupPending` | `dispatch/sessions.go:330` | `cmd/connector/guard_probe.go:44`, `cmd/connector/guard_probe.go:58` | `cmd/connector/guard_probe_test.go:286`, `cmd/connector/guard_probe_test.go:287` |
| `ErrForbidden` | `github/broker_comments.go:171` | `github/broker_comments.go:158` | `github/broker_comments_test.go:195` |
| `ErrNotFound` | `github/client.go:27` | `cmd/connector/guard_probe.go:206`, `cmd/connector/guard_probe.go:298` | `cmd/connector/guard_probe_test.go:725`, `dispatch/engine_test.go:3519` |
| `ErrPRExists` | `github/client.go:30` | `dispatch/delivery.go:1175`, `github/client.go:565` | `github/github_test.go:433`, `dispatch/delivery_test.go:355` |
| `ErrTooLarge` | `github/pulls.go:405` | `github/pulls.go:473` | No direct reference found |
| `ErrTooMany` | `github/pulls.go:852` | `dispatch/session_merge.go:338`, `github/pulls.go:171` | `github/github_test.go:1283`, `github/github_test.go:1424` |
| `ErrCensus` | `internal/reaper/census.go:41` | `internal/reaper/census.go:81`, `internal/reaper/crashed.go:31` | `internal/reaper/census_test.go:94`, `internal/reaper/census_test.go:142` |
| `ErrNotLeader` | `internal/reaper/lease.go:16` | `cmd/connector/reaper.go:158`, `internal/reaper/capacity.go:108` | `internal/reaper/capacity_test.go:79`, `internal/reaper/reaper_test.go:146` |
| `ErrUnavailable` | `intsectriage/run.go:90` | `intsectriage/run.go:125`, `intsectriage/run.go:129` | `intsectriage/run_test.go:392`, `intsectriage/run_test.go:402` |
| `ErrNotFound` | `itsaplan/client.go:25` | `cmd/connector/guard_probe.go:206`, `cmd/connector/guard_probe.go:298` | `cmd/connector/guard_probe_test.go:725`, `dispatch/engine_test.go:3519` |
| `ErrConflict` | `itsaplan/client.go:29` | `dispatch/activation.go:282`, `dispatch/delivery.go:4264` | `dispatch/artifact_transcript_test.go:453`, `itsaplan/client_test.go:119` |
| `ErrWIPLimit` | `itsaplan/client.go:33` | `dispatch/deferred.go:267`, `dispatch/planner.go:497` | `itsaplan/client_test.go:119`, `dispatch/deferred_test.go:200` |
| `ErrBackoff` | `itsaplan/client.go:172` | `dispatch/engine.go:2270`, `dispatch/engine.go:3316` | `itsaplan/client_test.go:560`, `itsaplan/client_test.go:645` |
| `errUnavailable` | `itsaplan/client.go:178` | `itsaplan/client.go:175`, `itsaplan/client.go:172` | No direct reference found |
| `ErrBeforeSend` | `itsaplan/client.go:200` | `dispatch/engine.go:2270`, `dispatch/engine.go:3586` | `itsaplan/client_test.go:522`, `itsaplan/client_test.go:695` |
| `ErrNotMember` | `itsaplan/status.go:58` | `status/status.go:104`, `itsaplan/status.go:75` | `itsaplan/status_test.go:174`, `status/status_test.go:269` |
| `ErrAmbiguous` | `kagent/a2a.go:53` | `kagent/a2a.go:412`, `kagent/a2a.go:415` | `kagent/a2a_test.go:123`, `kagent/a2a_test.go:203` |
| `ErrNotAccepted` | `kagent/a2a.go:58` | `cmd/connector/guard_probe.go:240`, `dispatch/engine.go:2101` | `kagent/a2a_test.go:84`, `kagent/a2a_test.go:100` |
| `ErrPlacementWait` | `kagent/a2a.go:61` | `dispatch/engine.go:2097`, `kagent/a2a.go:374` | `kagent/a2a_test.go:92`, `kagent/a2a_test.go:100` |
| `ErrRejected` | `kagent/a2a.go:65` | `dispatch/engine.go:2122`, `dispatch/hold_arbiter.go:357` | `kagent/a2a_test.go:116`, `dispatch/engine_test.go:1740` |
| `ErrTaskNotFound` | `kagent/a2a.go:69` | `cmd/connector/guard_probe.go:317`, `dispatch/engine.go:830` | `kagent/a2a_test.go:131`, `kagent/a2a_test.go:229` |
| `ErrResponseTooLarge` | `kagent/a2a.go:73` | `dispatch/engine.go:2389`, `dispatch/engine.go:3043` | `dispatch/task_output_test.go:50`, `kagent/a2a_test.go:195` |
| `ErrCallerIdentity` | `kagent/identity.go:16` | `kagent/identity.go:76`, `kagent/identity.go:80` | `kagent/identity_test.go:138`, `kagent/identity_test.go:215` |
| `ErrSessionNotFound` | `kagent/session.go:41` | `cmd/connector/guard_probe.go:103`, `cmd/connector/runbook.go:392` | `cmd/connector/guard_probe_test.go:170`, `cmd/connector/guard_probe_test.go:751` |
| `ErrSessionUnrecoverable` | `kagent/session.go:47` | `cmd/connector/runbook.go:392`, `cmd/connector/runbook.go:451` | `kagent/a2a_test.go:413`, `kagent/a2a_test.go:580` |
| `ErrCreatedRevisionMismatch` | `kagent/session.go:330` | `dispatch/engine.go:2044`, `dispatch/provenance.go:319` | No direct reference found |
| `ErrCreatedSessionDeleted` | `kagent/session.go:334` | `dispatch/engine.go:2045`, `dispatch/provenance.go:319` | `kagent/a2a_test.go:580`, `kagent/a2a_test.go:589` |
| `ErrStreamEnded` | `kagent/stream.go:39` | `kagent/stream.go:189` | `kagent/stream_test.go:152`, `kagent/stream_test.go:182` |
| `ErrStreamIdle` | `kagent/stream.go:44` | `kagent/stream.go:115`, `kagent/stream.go:63` | `kagent/stream_test.go:107`, `kagent/stream_test.go:108` |
| `ErrCoderGrantParity` | `store/admission.go:9` | `dispatch/engine.go:1501`, `dispatch/admission.go:523` | No direct reference found |
| `ErrAdmissionStopped` | `store/admission.go:12` | `dispatch/engine.go:1504`, `dispatch/engine.go:1276` | `store/store_test.go:231` |
| `ErrSuperseded` | `store/admission.go:17` | `dispatch/engine.go:1512`, `dispatch/engine.go:1294` | No direct reference found |
| `ErrNotReview` | `store/delivery.go:462` | `dispatch/delivery.go:396`, `dispatch/delivery.go:1621` | No direct reference found |
| `ErrRecoveryConflict` | `store/recovery.go:15` | `dispatch/recovery.go:211`, `dispatch/recovery.go:131` | `store/recovery_test.go:101`, `store/recovery_test.go:106` |
| `ErrNotWriter` | `store/store.go:28` | `cmd/connector/main.go:323`, `cmd/connector/main.go:568` | `dispatch/activation_test.go:1819`, `dispatch/delivery_test.go:5598` |
| `ErrAttemptChanged` | `store/store.go:1286` | `dispatch/provenance.go:305`, `store/store.go:1380` | `dispatch/engine_test.go:2963`, `dispatch/task_output_test.go:232` |

## Equality at the reader boundary

At the buffered byte reader, EOF while skipping whitespace ends the scan, whereas EOF during a required byte becomes unexpected EOF (`kagent/metadata.go:93-115`). The status reader can itself emit the literal EOF and checks it at token boundaries (`kagent/status.go:112,127,143,165`). These direct comparisons have different semantics from domain classification after wrapping, as illustrated by the joined ownership failure (`cmd/connector/main_test.go:53-63`).

## Per-file evidence index

Numbers are source lines grouped by operation. Named identity includes sentinel references, including test assertions and fixtures. Chain includes wrapping, joining, unwrapping and matching. Text includes diagnostic formatting or inspection and needs caller context before treating it as identity loss. Severity includes explicit log calls and level selection. Entries in tests describe test code, including injected failures. This index records static sites, not observed events.

- `alerts/alerts.go`
  - chain — 177, 193
  - text — 177, 305
  - severity — 100, 191, 327, 347
- `alerts/alerts_test.go`
  - identity — 68
  - severity — 208
- `alerts/prometheus.go`
  - chain — 64, 69, 79, 140
  - text — 64, 69, 72, 79, 82, 130, 136
- `buildbuddy/base_test.go`
  - chain — 81
  - text — 79, 99, 100
- `buildbuddy/buildbuddy.go`
  - identity — 176
  - chain — 117, 122
  - text — 162, 179, 212, 214
- `buildbuddy/buildbuddy_test.go`
  - chain — 218
  - text — 201
  - severity — 52, 127, 284, 292, 297, 304
- `cmd/connector/atedb.go`
  - text — 84
- `cmd/connector/atedb_test.go`
  - text — 149, 170, 191
- `cmd/connector/auto_attest.go`
  - text — 73, 80, 84, 92
- `cmd/connector/decision_test.go`
  - chain — 72
  - text — 55, 118
  - severity — 27, 50, 61, 106
- `cmd/connector/guard_probe.go`
  - identity — 44, 58, 103, 206, 240, 298, 317, 337
  - chain — 44, 58, 103, 153, 175, 200, 206, 221, 240, 298, 317, 337
  - text — 108, 112, 131, 139, 156, 182, 203, 207, 213, 217, 250, 253, 259, 263, 277, 306, 326, 345
  - severity — 55, 61
- `cmd/connector/guard_probe_test.go`
  - identity — 156, 170, 286, 287, 423, 725, 751, 854, 940, 942
  - chain — 287, 448, 725, 940
  - text — 51, 98, 147, 256, 288, 289, 356, 394, 446, 601, 722, 733, 745, 761, 858, 937, 953
- `cmd/connector/heal.go`
  - identity — 161
  - chain — 161, 243
  - text — 266, 273, 293, 308, 320
  - severity — 189, 194, 209, 214, 218, 238, 282, 356
- `cmd/connector/heal_test.go`
  - identity — 77
  - text — 47, 230
- `cmd/connector/intsec_audit.go`
  - chain — 46
  - text — 26, 61
- `cmd/connector/intsec_triage.go`
  - chain — 44
  - text — 30, 60
- `cmd/connector/intsec_writer.go`
  - identity — 76
  - text — 91, 123, 137, 155, 161
- `cmd/connector/intsec_writer_test.go`
  - identity — 68
  - text — 35
- `cmd/connector/main.go`
  - identity — 93, 232, 323, 568, 728, 755, 792, 805, 852, 888, 900, 903, 920, 961
  - chain — 93, 232, 323, 464, 568, 591, 728, 792, 805, 852, 888, 900, 920
  - text — 90, 103, 113, 125, 144, 166, 223, 613
  - severity — 94, 210, 233, 255, 257, 262, 264, 326, 395, 447, 617, 630, 644, 729, 793, 806, 863, 869, 881, 893, 923, 1045
- `cmd/connector/main_test.go`
  - identity — 55
  - chain — 55
  - text — 26, 44, 55, 84
- `cmd/connector/readiness_test.go`
  - identity — 139
  - chain — 139, 257
  - text — 53, 175, 189
- `cmd/connector/reaper.go`
  - identity — 105, 158
  - chain — 105, 158
  - text — 45
  - severity — 106, 148, 151, 154, 163, 193
- `cmd/connector/recovery.go`
  - text — 33, 37, 52
- `cmd/connector/recovery_test.go`
  - chain — 102
  - text — 82
- `cmd/connector/runbook.go`
  - identity — 195, 231, 269, 294, 299, 392, 451
  - chain — 195, 294, 299, 303, 392, 451
  - text — 156, 231, 350, 455, 550, 554
  - severity — 312, 315, 509, 544
- `cmd/connector/runbook_test.go`
  - identity — 73, 297
  - text — 83, 88, 227
  - severity — 122
- `cmd/github-receiver/main.go`
  - chain — 216
  - severity — 328, 336, 349, 355
- `config/config.go`
  - identity — 586
  - chain — 583, 590, 609, 618, 780
  - text — 380, 477, 631, 652, 776, 780, 795, 799, 807, 818, 825, 832, 839, 850, 865, 869, 873, 876, 892
- `config/config_test.go`
  - identity — 280
  - chain — 280
  - text — 40, 47, 65, 540
  - severity — 463
- `dispatch/activation.go`
  - identity — 32, 33, 34, 35, 206, 282, 302, 426, 469, 549, 597, 604, 609, 612, 759
  - chain — 206, 282, 597, 604, 609, 612, 759
  - text — 32, 33, 34, 35, 250, 264, 314, 324, 350, 360, 397, 525, 552, 556, 580, 626, 728, 752
- `dispatch/activation_test.go`
  - identity — 80, 178, 182, 1819
  - chain — 1819
  - text — 69, 108, 126, 592, 673, 756, 810, 957, 998, 1196, 1511
  - severity — 442
- `dispatch/admission.go`
  - identity — 35, 292, 299, 523, 559, 588
  - chain — 68, 99, 109, 123, 559, 588, 600
  - text — 35, 184, 360, 378, 523
  - severity — 539
- `dispatch/admission_activation.go`
  - identity — 59
  - chain — 59
  - text — 116, 148
  - severity — 62
- `dispatch/admission_deadline_test.go`
  - text — 30
- `dispatch/admission_test.go`
  - identity — 364, 1227, 1292
  - chain — 364, 1227, 1292
  - text — 184, 231, 567
- `dispatch/artifact_transcript_test.go`
  - identity — 453
  - chain — 453
  - text — 139
- `dispatch/assessment.go`
  - identity — 74, 287
  - chain — 74, 287
  - text — 113, 145
- `dispatch/auto_attest.go`
  - identity — 117, 122, 172, 176, 179, 249, 292, 299
  - chain — 117, 122, 176, 179, 249, 292, 297, 319, 331
  - text — 172, 293, 319, 322, 338, 345
  - severity — 113, 124, 144
- `dispatch/auto_attest_test.go`
  - text — 77, 130, 147
- `dispatch/bosun_requests.go`
  - chain — 73, 75
  - text — 69, 91, 102, 112
- `dispatch/bosun_requests_test.go`
  - text — 183
- `dispatch/deferred.go`
  - identity — 267
  - chain — 41, 44, 68, 70, 267
  - text — 41, 103, 241, 276, 283
- `dispatch/deferred_test.go`
  - identity — 200, 239, 269, 303, 430, 440, 480, 526
  - chain — 440
  - text — 84, 322, 351, 369, 712, 731
- `dispatch/delivery.go`
  - identity — 254, 273, 285, 330, 396, 429, 567, 815, 869, 937, 1081, 1175, 1179, 1200, 1243, 1621, 1639, 1655, 2515, 2593, 2609, 2794, 2803, 3553, 3676, 4067, 4154, 4264, 4309, 4311, 4395, 4444
  - chain — 201, 204, 254, 273, 285, 330, 396, 429, 567, 774, 815, 869, 896, 909, 937, 1081, 1158, 1175, 1176, 1200, 1243, 1443, 1621, 1639, 1655, 1697, 2515, 2528, 2593, 2609, 2794, 2803, 3188, 3553, 3676, 3789, 4067, 4154, 4264, 4309, 4311, 4313, 4395, 4444, 4472
  - text — 68, 256, 258, 274, 875, 1179, 1200, 1697, 3760, 4121, 4289, 4336, 4365, 4586
  - severity — 454, 703, 754, 778, 1161, 1199, 1446, 1665, 1701, 2234, 2520, 2659, 2668, 2751, 2923, 2927, 2931, 2935, 3190, 3303, 3323, 3799, 3807, 4112, 4291
- `dispatch/delivery_test.go`
  - identity — 355, 370, 425, 458, 472, 511, 538, 605, 626, 637, 1010, 1011, 1255, 1957, 2004, 3957, 4013, 4373, 4731, 5058, 5598, 6377, 6794
  - chain — 1957, 2004, 3957, 4373, 5111, 5598, 6377, 6794
  - text — 381, 605, 620, 623, 651, 821, 1013, 1413, 1439, 3751, 3812, 4005, 4709, 4726, 4848, 5103, 5361, 5428, 6738
  - severity — 3378, 5169, 5196, 5200, 5215, 5226, 5229, 5272, 5473, 6092
- `dispatch/engine.go`
  - identity — 488, 493, 556, 830, 831, 1037, 1062, 1107, 1276, 1294, 1297, 1501, 1504, 1512, 1630, 2041, 2044, 2045, 2046, 2049, 2097, 2101, 2108, 2116, 2122, 2207, 2270, 2285, 2360, 2389, 2509, 2517, 2963, 2965, 3043, 3316, 3369, 3586, 3632, 3746
  - chain — 409, 414, 426, 556, 564, 728, 789, 792, 830, 831, 926, 929, 1037, 1062, 1107, 1175, 1178, 1501, 1504, 1512, 1630, 1887, 2041, 2044, 2045, 2046, 2049, 2097, 2101, 2108, 2116, 2122, 2207, 2270, 2274, 2278, 2282, 2285, 2360, 2389, 2509, 2517, 2872, 2875, 2929, 2963, 2965, 3043, 3182, 3193, 3197, 3299, 3316, 3321, 3340, 3343, 3356, 3369, 3372, 3380, 3586, 3588, 3591, 3632, 3746
  - text — 409, 493, 1276, 1294, 1297, 1400, 1481, 1502, 1510, 1513, 1642, 1662, 1868, 2051, 2125, 2128, 2241, 2396, 3051, 3182, 3319, 3339, 3462, 3545, 3595, 3597, 3615, 3648, 3658, 3701, 3771
  - severity — 383, 613, 641, 759, 859, 888, 1065, 1084, 1534, 1652, 1764, 2077, 2105, 2132, 2721, 2813, 2852, 3015, 3080, 3219, 3223, 3242, 3328, 3458, 3479, 3684, 3687
- `dispatch/engine_test.go`
  - identity — 637, 638, 657, 658, 780, 781, 814, 815, 1447, 1448, 1460, 1461, 1740, 1764, 1770, 1780, 1811, 1842, 2963, 3439, 3456, 3479, 3504, 3519, 3562, 3580
  - chain — 637, 657, 780, 814, 1447, 1460, 2963, 3479, 3519, 3580
  - text — 1074, 3833
- `dispatch/escapes.go`
  - identity — 163
  - chain — 163, 187, 200
  - severity — 105, 188, 205
- `dispatch/escapes_test.go`
  - text — 98, 224, 398, 464, 491
- `dispatch/fakes_test.go`
  - identity — 335, 354, 361, 392, 408, 462, 631, 689, 692, 698, 714, 726, 757, 761, 765, 779, 790, 794, 814, 843, 871, 908, 912, 936, 954, 1005, 1014, 1041
  - chain — 361, 631, 692, 698, 714, 726, 757, 765, 779, 790, 794, 814, 843, 871, 912
  - text — 367, 429, 915, 1018
- `dispatch/fault_simulation_test.go`
  - identity — 97, 168, 172, 223, 352
  - chain — 168, 172, 352
  - text — 139, 172, 223, 342, 352, 354
- `dispatch/fix_verdicts.go`
  - identity — 178, 190
  - chain — 151, 178, 190, 472
- `dispatch/fix_verdicts_test.go`
  - text — 31, 41
- `dispatch/goal_reasons.go`
  - identity — 50, 80, 209, 303
  - chain — 209, 303
  - text — 50, 86, 90
  - severity — 308
- `dispatch/goal_reasons_test.go`
  - identity — 128, 190, 194, 271, 430, 473, 583, 597
  - chain — 190, 194
  - text — 127, 236, 474
- `dispatch/hold_arbiter.go`
  - identity — 96, 269, 357, 438, 614
  - chain — 96, 269, 357, 438, 614
  - severity — 363, 381, 433, 439, 615
- `dispatch/hold_arbiter_test.go`
  - identity — 306, 319
  - text — 525, 571
- `dispatch/human_gate.go`
  - chain — 55, 58, 395, 525
  - text — 55, 222, 325, 357, 372, 484, 572, 579
- `dispatch/human_gate_commit_test.go`
  - identity — 79, 107
  - chain — 107
- `dispatch/human_gate_test.go`
  - identity — 384, 438, 478
  - chain — 384, 438, 478
  - text — 79, 228, 319, 450, 466, 576, 665, 698, 706, 966
- `dispatch/internal/admissionread/read.go`
  - text — 30
- `dispatch/issue_tags.go`
  - text — 32, 132
  - severity — 49, 74, 114, 131, 134
- `dispatch/joe_archive.go`
  - identity — 58, 80, 81
  - chain — 80
  - text — 43
- `dispatch/joe_decisions.go`
  - identity — 93, 232, 332, 439, 506
  - chain — 107, 180, 182, 216, 232, 332, 439, 506
  - text — 93, 106
  - severity — 214
- `dispatch/joe_decisions_test.go`
  - identity — 93, 122, 633, 645
  - chain — 633, 645
  - text — 39, 43, 60, 71, 317
- `dispatch/liveness.go`
  - identity — 148
  - chain — 56, 59, 148, 166, 173, 175, 207
  - text — 175, 207
  - severity — 86, 151, 163, 203, 209, 260
- `dispatch/liveness_test.go`
  - identity — 29, 234, 327
  - chain — 29, 234
  - text — 186, 471, 562, 563, 647
- `dispatch/manual_goal_feedback.go`
  - identity — 28, 91, 95, 137, 145, 156, 164, 171, 189, 190, 198, 205, 218, 232, 249, 253, 278, 330, 385, 396, 400, 412
  - chain — 189, 278, 330, 385
  - text — 28, 324
- `dispatch/manual_goal_feedback_test.go`
  - identity — 152
  - chain — 152, 245
  - text — 276
- `dispatch/planner.go`
  - identity — 61, 128, 148, 318, 497, 498, 675, 687
  - chain — 61, 128, 148, 318, 496, 497, 498, 675, 687
  - text — 265, 343, 373, 410, 414, 473
  - severity — 175, 249, 308
- `dispatch/planner_runs.go`
  - identity — 217, 226, 236, 297, 349, 444, 453, 497, 552, 645, 680, 748, 788, 878, 904, 911, 914, 933, 971, 985, 1086, 1091, 1099, 1118, 1157, 1203, 1305, 1337, 1821, 1836, 1869
  - chain — 115, 129, 132, 152, 172, 217, 226, 236, 297, 299, 349, 371, 374, 444, 453, 490, 497, 499, 502, 552, 567, 667, 680, 748, 788, 838, 878, 904, 911, 914, 933, 971, 985, 1086, 1091, 1099, 1118, 1137, 1203, 1305, 1317, 1337, 1347, 1860
  - text — 129, 152, 707, 841, 927, 1058, 1148, 1171, 1175, 1557, 1573, 1614, 1784, 1821
  - severity — 564, 684, 920, 1119, 1277
- `dispatch/planner_runs_test.go`
  - identity — 1293, 1297, 1362
- `dispatch/planner_test.go`
  - text — 163
- `dispatch/provenance.go`
  - identity — 23, 24, 25, 39, 53, 63, 101, 116, 137, 153, 161, 295, 305, 319
  - chain — 101, 137, 161, 262, 319
  - text — 23, 24, 25, 127, 161, 174, 187, 255, 266, 278, 309
- `dispatch/provenance_test.go`
  - identity — 32, 63, 89, 129, 267, 305, 315, 995
  - chain — 63, 89, 129, 267, 305, 315
  - text — 49, 352, 394, 932
- `dispatch/queue_removal.go`
  - chain — 181
  - text — 181
  - severity — 185
- `dispatch/reconciliation.go`
  - identity — 19, 25, 36, 45, 57, 79, 100, 105, 128, 147
  - chain — 211, 226, 262
  - text — 19, 167, 176, 188, 219, 229, 250, 265, 271, 274
- `dispatch/reconciliation_test.go`
  - identity — 187, 357
  - text — 185, 189, 225, 358, 450
- `dispatch/reconciliation_wire_test.go`
  - text — 62, 139
- `dispatch/recovery.go`
  - identity — 87, 95, 131, 145, 152, 173, 191, 211
  - chain — 152, 211
- `dispatch/recovery_test.go`
  - text — 106, 163, 167
- `dispatch/retrospective.go`
  - identity — 181
  - chain — 181
  - text — 49, 134
- `dispatch/review_queue.go`
  - identity — 31
  - chain — 31
  - text — 43, 67, 103, 148
- `dispatch/reviewing.go`
  - identity — 71, 94
  - chain — 71, 94
  - text — 131
- `dispatch/run_phase_test.go`
  - identity — 47, 48, 89, 90, 162, 163
  - chain — 47, 89, 162
  - text — 112
- `dispatch/session_merge.go`
  - identity — 338, 469, 552, 592
  - chain — 253, 258, 261, 299, 311, 338, 469, 552, 592, 657
  - text — 299, 571, 644, 758, 765, 798, 836, 839
  - severity — 298, 310, 500, 661, 728, 822, 824, 826, 838
- `dispatch/session_merge_test.go`
  - identity — 32
  - text — 43, 337
- `dispatch/sessions.go`
  - identity — 188, 261, 265, 330, 346, 359, 407
  - chain — 61, 104, 124, 136, 171, 188, 189, 195, 261, 265, 272, 359, 407
  - text — 104, 189, 272, 330, 375, 384
  - severity — 193, 275
- `dispatch/sessions_test.go`
  - identity — 40, 299, 325
  - chain — 40
  - text — 126, 360
- `dispatch/task_metadata_test.go`
  - severity — 63
- `dispatch/task_output.go`
  - chain — 35
  - text — 20, 38
- `dispatch/task_output_test.go`
  - identity — 50, 232
  - chain — 50, 232
  - text — 193
- `dispatch/transcript.go`
  - chain — 183
- `dispatch/transitions_test.go`
  - identity — 63, 66, 67, 159
  - chain — 63, 66, 67, 159
- `dispatch/triage_delegate.go`
  - identity — 176
  - chain — 81, 94, 112, 176
  - severity — 110
- `dispatch/triage_delivery.go`
  - identity — 292
  - chain — 67, 84, 292
  - severity — 82
- `dispatch/triage_delivery_test.go`
  - text — 46
- `dispatch/triage_index.go`
  - identity — 385, 439, 753, 823, 878
  - chain — 346, 362, 374, 385, 439, 467, 753, 823, 878
  - severity — 372
- `dispatch/triage_index_test.go`
  - text — 222
- `dispatch/usage_test.go`
  - text — 378
  - severity — 67
- `dispatch/workers.go`
  - severity — 83
- `dispatch/writer_replay_test.go`
  - identity — 178
  - chain — 178, 207
  - text — 96, 113, 210, 246, 363, 372, 393, 399, 422, 463, 472, 478, 495, 503
- `github/broker_comments.go`
  - identity — 154, 158, 171
  - chain — 138, 158, 163
  - text — 146, 156, 163, 171
- `github/broker_comments_test.go`
  - identity — 68, 128, 129, 131, 195
  - chain — 68, 128, 131, 195
  - text — 195
- `github/broker_quota.go`
  - chain — 63, 80, 91
  - text — 71, 80, 91
- `github/broker_runs.go`
  - identity — 41
- `github/client.go`
  - identity — 27, 30, 563, 565, 836, 988, 1168
  - chain — 36, 475, 836, 1168
  - text — 27, 30, 35, 836, 838, 841, 890, 1083, 1095, 1116, 1168
- `github/escapes.go`
  - text — 77, 116, 131, 153
- `github/github_test.go`
  - identity — 433, 434, 436, 437, 740, 1069, 1135, 1283, 1284, 1424, 1677, 2103, 2256
  - chain — 433, 436, 607, 740, 1069, 1135, 1283, 1424, 1700, 1761, 1878, 2103, 2256
  - text — 108, 597, 1752, 1874
  - severity — 296, 877, 1214, 1872
- `github/pulls.go`
  - identity — 171, 221, 230, 405, 459, 471, 473, 531, 790, 852, 888, 939, 1015, 1337, 1510
  - chain — 888, 1015
  - text — 47, 51, 57, 121, 133, 139, 145, 151, 176, 183, 211, 215, 225, 243, 256, 339, 353, 357, 399, 405, 852, 879, 914, 943, 947, 997, 1001, 1007, 1060, 1082, 1091, 1100, 1218, 1237, 1488, 1515, 1533
- `github/rate_limit.go`
  - text — 35
  - severity — 82
- `github/recovery.go`
  - text — 52, 56, 99, 103
- `github/status.go`
  - identity — 129
- `github/status_test.go`
  - identity — 138
- `github/tokens.go`
  - chain — 126, 142
  - text — 134, 142, 145, 148
- `internal/pgtest/pgtest.go`
  - text — 207, 227, 279
- `internal/pgtest/pgtest_test.go`
  - text — 67
- `internal/reaper/capacity.go`
  - identity — 64, 68, 73, 76, 108
  - chain — 48, 68, 73, 108
  - text — 48, 68, 73
  - severity — 112, 115
- `internal/reaper/capacity_test.go`
  - identity — 79, 126
  - chain — 79, 126
- `internal/reaper/census.go`
  - identity — 41, 81
  - chain — 81
  - text — 41, 81, 278
- `internal/reaper/census_test.go`
  - identity — 94, 95, 142, 143
  - chain — 94, 142
  - text — 313
- `internal/reaper/crashed.go`
  - identity — 31, 35, 39, 43, 47
  - chain — 31, 35, 39, 43, 47
- `internal/reaper/crashed_test.go`
  - identity — 27, 28
  - chain — 27
- `internal/reaper/lease.go`
  - identity — 16, 78, 90, 92, 103, 107, 112, 115
  - chain — 78, 92, 107, 112
  - text — 16, 107, 112
- `internal/reaper/lease_test.go`
  - identity — 194
  - chain — 194
- `internal/reaper/protect.go`
  - chain — 30, 48, 52
  - text — 30, 48
- `internal/reaper/reaper.go`
  - identity — 76, 217
  - chain — 76, 217, 239
  - text — 184
- `internal/reaper/reaper_test.go`
  - identity — 146
  - chain — 146
- `internal/reaper/specs/README.md`
  - identity — 76
- `internal/tracing/tracing.go`
  - text — 42
- `intsecaudit/audit.go`
  - identity — 331
  - chain — 81, 329, 357, 360
  - text — 306, 317, 332, 337, 339, 343, 345, 347, 425, 433, 435, 437, 439, 441
- `intsecaudit/audit_test.go`
  - severity — 111, 118, 205, 262, 265, 289, 293
- `intsecaudit/digest_test.go`
  - severity — 63
- `intsecaudit/run.go`
  - identity — 334, 444, 470
  - chain — 67, 78, 82, 93, 97, 167, 172, 218, 228, 247, 334, 444, 470
  - text — 82, 85, 93, 97, 141, 198, 200
  - severity — 124, 139, 175, 177, 335, 338, 357, 362, 372, 420, 430, 445, 448, 451, 460, 474
- `intsecaudit/run_test.go`
  - identity — 133, 507
  - chain — 133
  - text — 55, 67, 70, 320, 641, 658
- `intsectriage/dependabot.go`
  - text — 31, 56, 74
- `intsectriage/run.go`
  - identity — 90, 125, 129, 136, 143
  - chain — 110, 125, 129, 136, 143, 250, 407, 417, 441, 460, 496, 506, 523, 544, 551, 558, 577, 585, 589
  - text — 90, 125, 129, 136, 143, 206, 274, 305, 307, 309, 368, 387, 389, 523, 529, 585, 589
  - severity — 133, 141, 160, 166, 189, 204, 222, 225, 232, 252
- `intsectriage/run_test.go`
  - identity — 204, 392, 402, 617
  - chain — 392, 402, 617
  - text — 49, 82, 94, 106, 128, 139, 163, 412, 472, 705, 760
- `intsectriage/triage.go`
  - chain — 98, 437, 450
  - text — 328, 333, 338, 343, 348, 368, 370, 374, 425, 440, 465
- `itsaplan/client.go`
  - identity — 25, 29, 33, 134, 172, 175, 178, 181, 200, 213, 222, 249, 260, 271, 276, 279, 288, 291, 295, 301, 303, 366
  - chain — 33, 172, 175, 180, 188, 213, 222, 249, 260, 271, 276, 279, 288, 291, 303
  - text — 25, 29, 178, 200, 303
- `itsaplan/client_test.go`
  - identity — 119, 321, 337, 372, 522, 523, 560, 603, 645, 678, 695
  - chain — 119, 321, 337, 372, 522, 560, 603, 645, 678, 695
  - text — 509
- `itsaplan/decision.go`
  - identity — 36, 59, 61, 111, 115, 121, 132, 135, 143, 161, 165, 175, 179, 185
  - chain — 59, 61, 225
  - text — 251, 261, 266, 289
- `itsaplan/decision_test.go`
  - severity — 22, 44, 52, 61
- `itsaplan/intsec.go`
  - text — 23
- `itsaplan/renovate.go`
  - text — 32, 42, 79, 96
- `itsaplan/requests.go`
  - text — 27
- `itsaplan/review.go`
  - identity — 34, 201
  - text — 20, 190, 248
- `itsaplan/review_test.go`
  - identity — 91
  - chain — 91, 214
  - text — 110, 207
  - severity — 45, 53, 160, 199
- `itsaplan/status.go`
  - identity — 58, 75
  - text — 58
- `itsaplan/status_test.go`
  - identity — 174
  - chain — 174
  - severity — 184
- `kagent/a2a.go`
  - identity — 53, 58, 61, 65, 69, 73, 365, 374, 376, 378, 380, 382, 409, 412, 415
  - chain — 61, 199, 218, 365, 369, 374, 376, 378, 380, 382, 409, 412, 415
  - text — 53, 58, 65, 69, 73, 365, 374, 376, 378, 380, 382, 475
- `kagent/a2a_test.go`
  - identity — 84, 92, 100, 108, 116, 123, 131, 195, 203, 206, 229, 413, 414, 569, 570, 580, 581, 589, 590, 598, 599, 607, 608, 617, 618, 644, 645
  - chain — 84, 92, 100, 108, 116, 123, 131, 195, 203, 206, 229, 413, 569, 570, 580, 589, 598, 607, 617
  - text — 644, 645
- `kagent/identity.go`
  - identity — 16, 76, 80, 86, 97, 135, 187
  - chain — 76, 80, 86, 97, 135
  - text — 16
- `kagent/identity_test.go`
  - identity — 138, 215, 236
  - chain — 138, 215, 236
  - text — 218
- `kagent/metadata.go`
  - identity — 63, 96, 111, 112, 119, 254, 321
  - text — 67, 91, 122, 232, 262
- `kagent/metadata_test.go`
  - identity — 46, 50
  - chain — 46, 50
- `kagent/session.go`
  - identity — 41, 47, 330, 334, 353, 354, 364, 377, 469, 471
  - chain — 353, 354, 469, 471
  - text — 41, 47, 323, 330, 334, 353, 367, 371, 379, 469, 471
- `kagent/status.go`
  - identity — 112, 127, 128, 143, 144, 165, 166
- `kagent/stream.go`
  - identity — 39, 44, 63, 115, 116, 173, 188, 189, 199
  - chain — 115, 149, 173, 188, 199
  - text — 39, 44, 154, 199
- `kagent/stream_test.go`
  - identity — 71, 72, 107, 108, 129, 152, 182, 215
  - chain — 85, 107, 129, 152, 182, 215
  - text — 88
- `metrics/pooldemand_test.go`
  - identity — 103
  - text — 65, 94
- `migrations/factory_reader_test.go`
  - text — 145, 547
- `migrations/grants_test.go`
  - chain — 259, 262, 314
  - text — 98, 104, 214
  - severity — 389
- `migrations/migrations.go`
  - chain — 83, 177, 183, 215, 221, 233
  - text — 233
- `notify/client.go`
  - identity — 160
  - text — 54, 60, 65, 70, 73, 81, 88, 92, 102, 118, 150, 153, 156, 175, 225, 237, 246, 251, 255
- `notify/client_test.go`
  - identity — 205
  - text — 121, 256, 301
  - severity — 44, 51, 119, 135, 138
- `notify/delivery.go`
  - text — 30
- `notify/webhook.go`
  - identity — 54
  - text — 29, 33, 37, 49, 58, 62
- `notify/webhook_test.go`
  - text — 62, 85
- `planner/proposals.go`
  - text — 108
- `planner/proposals_test.go`
  - severity — 63, 142, 147
- `planner/schedule.go`
  - text — 192, 201
- `provenance/provenance.go`
  - text — 26, 142, 146, 149, 184
- `runbookadmission/handler.go`
  - text — 26, 33, 37, 42, 45, 48, 52, 66
- `semgreptriage/triage.go`
  - identity — 109
  - text — 75, 101
- `semgreptriage/triage_test.go`
  - identity — 106
  - severity — 66, 69, 113
- `session-control.md`
  - identity — 19, 58, 72
  - text — 58
- `status/status.go`
  - identity — 104, 325
  - chain — 104, 278, 321, 325
  - text — 277
  - severity — 324
- `status/status_test.go`
  - identity — 269, 456, 457, 464, 589
  - chain — 450, 457, 464, 589
  - text — 38, 100, 110, 162, 207, 283, 344, 448, 656
  - severity — 490
- `status/transport.go`
  - identity — 47
  - text — 69, 81
- `store/activation.go`
  - identity — 12, 37
  - chain — 12, 37
- `store/admission.go`
  - identity — 9, 12, 17, 103
  - text — 9, 12, 17
- `store/delivery.go`
  - identity — 105, 462, 525, 569, 603, 697, 725, 753, 785, 832, 847
  - chain — 105, 525, 569, 603, 832, 847
  - text — 462, 611
- `store/delivery_metrics.go`
  - chain — 192, 231, 270, 356
- `store/delivery_metrics_rounds.go`
  - chain — 139, 166, 190
- `store/delivery_metrics_rounds_test.go`
  - severity — 134
- `store/delivery_metrics_test.go`
  - severity — 125
- `store/escapes.go`
  - chain — 69, 165, 181, 223, 259
  - text — 69
- `store/fix_verdicts.go`
  - chain — 43, 172
- `store/fix_verdicts_test.go`
  - text — 143
- `store/human_gate.go`
  - identity — 73
  - chain — 73
- `store/notify.go`
  - text — 16, 21
- `store/planner.go`
  - chain — 35
- `store/poolcapacity.go`
  - identity — 26
  - chain — 26
- `store/recovery.go`
  - identity — 15, 83, 104, 123, 160, 179, 195, 259, 267, 275, 290, 299
  - chain — 179, 195
  - text — 15
- `store/recovery_test.go`
  - identity — 101, 106, 111, 115, 172, 207, 210, 237, 248, 292, 320, 324, 335, 340, 414, 496
  - chain — 101, 106, 111, 115, 172, 207, 210, 237, 248, 292, 320, 324, 335, 340, 414, 480, 496
  - text — 444
  - severity — 476
- `store/reliability_evidence.go`
  - chain — 287, 290, 293, 299, 307
- `store/reliability_evidence_test.go`
  - severity — 108
- `store/renovate_test.go`
  - identity — 71
  - chain — 71, 193
  - text — 187
  - severity — 155
- `store/reviewer_provenance_test.go`
  - identity — 60, 79
  - chain — 60, 79
  - severity — 34
- `store/session_merge.go`
  - identity — 31
  - chain — 31
- `store/status_test.go`
  - identity — 41, 55, 59
  - chain — 41, 55, 59
- `store/store.go`
  - identity — 28, 160, 170, 175, 182, 185, 196, 201, 207, 223, 229, 254, 413, 542, 733, 765, 776, 783, 786, 813, 957, 1093, 1274, 1286, 1380, 1393, 1656
  - chain — 182, 207, 229, 230, 413, 542, 733, 765, 786, 957, 1093, 1274, 1393, 1656
  - text — 28, 182, 207, 563, 692, 1286
- `store/store_test.go`
  - identity — 42, 45, 76, 147, 231, 234, 356, 429, 616, 619, 655
  - chain — 42, 45, 76, 147, 231, 234, 356, 429, 564, 616, 619, 655, 794
  - text — 1067
- `store/storyboard_messages_test.go`
  - chain — 184, 194, 402, 408, 564, 579
  - severity — 573
- `store/transcript.go`
  - identity — 25
  - chain — 25
