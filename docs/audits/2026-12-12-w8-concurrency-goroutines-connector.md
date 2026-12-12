# Connector concurrency audit

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Paths below are relative to `projects/factory/connector/`. Evidence describes source and test assertions. Runtime scheduling and race freedom were not measured.

## Findings and verification priorities

| Priority | Boundary and evidence | Verification criterion |
| --- | --- | --- |
| P1 | Revert starts two pollers and an auto-confirm worker before returning the HTTP server result. Each loop starts a fresh background deadline and sleeps unconditionally. A server return has no corresponding worker stop or join. Recovery and slot tests exercise individual operations (`cmd/connector/runbook.go:306-319,503-513,558-563`, `cmd/connector/runbook_test.go:91,371`). | Pass a service context into all three loops and join on server exit. Cancel during sleep and during a blocked API call. Require all workers to exit before the server function returns. |
| P2 | Broker token refresh releases the map lock before taking the per-repository lock, then reacquires the map lock while holding the repository lock. This avoids the reverse acquisition edge, but a canceled waiter must still acquire the repository lock. The coalescing test covers concurrent refresh (`github/tokens.go:52-83,85-96`, `github/github_test.go:756`). | Stall a refresh, cancel a second caller for the same key and require it to return before releasing the first. Preserve single-fetch behavior and independent keys. |
| P2 | The writer deliberately strips cancellation at the driver and transaction boundaries. Its mutex serializes session use. The cancellation test targets loss of the original session (`store/store.go:94-106,172-173,198-213,248-252`, `store/store_test.go:596`). | Exercise epoch shutdown while a transaction waits on a database lock. Time the join and verify the next writer can acquire the lease after cleanup. |

## Ownership and coverage

- Epoch cleanup registers a wait followed by a cancel defer, so cancellation executes first. Heartbeat and escaped-defect workers decrement the group on exit. Listener setup instead has listener closure on return. Verify listener startup racing epoch exit separately (`cmd/connector/main.go:560-561,651-652,840-873`).
- Admission stores one buffered completion channel per pass. The worker sends once from its defer, and release consumes outstanding completion. Closing this channel is unnecessary. Cancellation during admission reads has a dedicated test (`dispatch/admission.go:45-73`, `dispatch/engine.go:429,458-460`, `dispatch/admission_test.go:818`).
- Status fan-out allocates one result slot per possible binding and one recent-title slot. An early error can return while sends finish. The fallback producer closes its jobs channel and joins eight consumers before reading their mutex-protected results. Timeout fallback and in-progress read cancellation have separate tests (`status/status.go:144-163,166-204,205-255`, `status/status_test.go:138,568`).
- Metadata matchers drain their pipes after the regexp returns. The producer closes both writers with the copy error and receives both buffered replies even on malformed input. Exercise truncation while both readers are active (`kagent/status.go:55-81`, `dispatch/task_output_test.go:383`).

- The healer starts its metrics server and polling loop without a caller-owned stop signal. Each pass uses a background deadline. The pass-level tests cover retry/backoff. Include both goroutines in the P1 shutdown test and require the metrics listener to release its port (`cmd/connector/heal.go:278-288,327-357`, `cmd/connector/heal_test.go:89,122`).
- Census and reaping both select on cancellation between passes. Census starts in a separate goroutine. Verify an in-flight census returns before database teardown. The lease tests separately exercise exclusive ownership and disposal of an uncertain session (`cmd/connector/reaper.go:130-138,175-202`, `internal/reaper/lease_test.go:173,201`).
- GitHub batch readers each send once into a channel sized to the batch count. An early error leaves space for pending sends. Batch-size and input-bound tests cover the admission side (`github/status.go:67-104`, `github/status_test.go:17,79`).
- Notification deduplication uses a one-slot channel as a mutex. Acquisition and retry delay select on the request context. Deferred receive releases the slot. Closing this shared channel would invalidate subsequent acquisitions (`notify/client.go:161,172-185,219-223`, `notify/client_test.go:128`).
- PostgreSQL test teardown has exactly one closer. The waiter closes completion after child exit, and the timeout path kills the child then joins the same waiter (`internal/pgtest/pgtest.go:285-296`).

## Source and test site index

Each entry groups the acquisition, release, launch, synchronization or cancellation sites by file. Test entries identify synchronization used by the harness as well as assertions involving cancellation. A harness using a primitive does not establish that the production owner shuts down cleanly.

### Workers and timers

- `cmd/connector/atedb_test.go:95,101`
- `cmd/connector/guard_probe_test.go:182`
- `cmd/connector/heal.go:356,357`
- `cmd/connector/main.go:209,231,268,269,650,651,682,683,705,706,727,791,800,801,804,834,835,841,842,850,851,867,874`
- `cmd/connector/readiness_test.go:119`
- `cmd/connector/reaper.go:104,130,131,185`
- `cmd/connector/runbook.go:559,561`
- `cmd/github-receiver/main_test.go:102,105,106,112,254,257,258,268`
- `config/config.go:958`
- `config/config_test.go:78`
- `dispatch/admission.go:61`
- `dispatch/admission_test.go:614,931`
- `dispatch/engine.go:881`
- `dispatch/engine_test.go:727,2854,2919`
- `dispatch/escapes.go:97`
- `dispatch/fault_simulation_test.go:204`
- `dispatch/goal_reasons_test.go:576`
- `dispatch/reconciliation_wire_test.go:113`
- `dispatch/run_phase_test.go:147`
- `dispatch/task_output_test.go:223`
- `github/github_test.go:762,766,767,773,779`
- `github/status.go:90`
- `internal/pgtest/pgtest.go:289`
- `itsaplan/client_test.go:580,593`
- `kagent/a2a_test.go:345,406,484`
- `kagent/identity_test.go:119`
- `kagent/status.go:66`
- `kagent/stream.go:63`
- `kagent/stream_test.go:101`
- `notify/client_test.go:144,147,148,154`
- `status/status.go:147,182,203,207,208,254,336`
- `status/status_test.go:120,317,370,572,579`
- `store/deferred_test.go:193,252,262`
- `store/recovery_test.go:199,445,457`

### Mutexes and shared state

- `cmd/connector/heal.go:115,145,146`
- `cmd/connector/runbook.go:47,76,88,98,103`
- `cmd/github-receiver/main_test.go:238,241,244,246,249`
- `dispatch/activation_test.go:23,24,38,39,76,77,133,134,167,168,174,175,195,196,933,934,1806,1807`
- `dispatch/admission_activation_test.go:17,18,40,43,109,112`
- `dispatch/admission_replay_test.go:50,52,72,73,101,106,108,111,133,135,141,147`
- `dispatch/admission_test.go:24,25,589,591,1122,1129,1422,1424`
- `dispatch/artifact_transcript_test.go:39,40`
- `dispatch/auto_attest.go:71,97,99,104,105,152,153`
- `dispatch/auto_attest_test.go:18,25,26`
- `dispatch/bosun_requests_test.go:18,19`
- `dispatch/deferred_test.go:20,21,29,30,39,40,51,52`
- `dispatch/delivery_test.go:50,102,103,111,112,156,157,188,189,200,201,211,212,236,237,247,248,263,264,274,275,282,283,289,290,299,300,305,306,315,316,321,322,327,328,350,351,437,438,492,493,530,531,576,577,594,595,608,609,631,633,641,642,655,656,662,663,818,820,1607,1609,1655,1660,2239,2249,2487,2488,3296,3298,3435,3438,3750,3752,3754,3756,3820,3822,3824,3826,3920,3922,3939,3941,3956,3958,3967,3969,4037,4039,4042,4044,4654,4672,4673,4706,4707,4723,4724,4740,4741,4820,4822,5245,5247,5336,5338,5360,5362,5427,5429,5534,5536,5633,5639,5644,5648,5691,5693,5707,5709,5720,5721`
- `dispatch/engine.go:268,269,271,274,275,281,497,498,499,505,506,507,520,522,546,552,1469,1472,1673,1676,3440,3443,3454`
- `dispatch/engine_test.go:463,466,1372,1374,1399,1401,1466,1467,3096,3098,3116,3121,3148,3152,3190,3192,3359,3362,3667,3669,3693,3697,3708,3710,3774,3776`
- `dispatch/export_test.go:41,42`
- `dispatch/fakes_test.go:19,24,25,30,32,37,48,49,55,57,61,62,87,193,194,233,234,262,263,268,269,276,277,285,286,296,297,302,303,327,328,343,344,373,374,400,401,417,418,439,441,447,448,481,482,490,491,500,501,513,514,532,533,538,539,544,545,571,668,669,681,682,734,735,749,750,824,831,835,836,858,859,904,905,926,927,943,944,972,973,1001,1002,1033,1034,1061,1062,1068,1069,1076,1077,1084,1085,1092,1093,1109,1110,1122,1123,1132,1133,1138,1139,1144,1145,1151,1152,1160,1161`
- `dispatch/fix_verdicts_test.go:21,28,29,37,38,50,55,56,205,207,420,422`
- `dispatch/goal_reasons_test.go:28,37,38,47,48,251,253,283,285,382,384,390,392`
- `dispatch/hold_arbiter_test.go:57,63,219,221,224,226,230,233,305,307,318,320,368,370,431,433,460,466,487,489,500,501,510,511,524,526,570,572,577,579`
- `dispatch/human_gate_test.go:23,24,44,45,59,60,86,87`
- `dispatch/issue_tags_test.go:27,28,37,38,50,51,56,57,66,67,96,98,178,180`
- `dispatch/joe_archive.go:27,32,33`
- `dispatch/joe_decisions_test.go:27,36,37,47,49,66,68,79,87,88,99,100,113,114,126,127,224,226,312,314,316,318,326,328`
- `dispatch/planner_fable_test.go:233,235,262,264`
- `dispatch/planner_runs_test.go:60,61,240,243,331,333,479,481,502,504`
- `dispatch/provenance_test.go:21,22,994,996`
- `dispatch/queue_replay_test.go:34,35,48,49,57,58,65,66`
- `dispatch/reconciliation_wire_test.go:24,47,48,213,215,282,284,327,332,339,341,443,458,473,475,481,483,512,522`
- `dispatch/session_merge_replay_test.go:58,59,144,146,157,159,271,273`
- `dispatch/session_merge_test.go:23,30,38,39,76,77,100,103,365,369,387,389,401,403,488,490`
- `dispatch/sessions_test.go:113,115,124,127,141,144,149,151,154,156,293,301,324,326`
- `dispatch/task_output_test.go:24,43,62,64,70,72,85,87,255,257,261,263,303,305,330,334,336,338,361,363,369,371,389,407,416,418,440,442,489,491,507,509,515,517`
- `dispatch/triage_delegate_test.go:22,27,28,33,34`
- `dispatch/triage_delivery_test.go:23,24,42,43`
- `dispatch/triage_queue_test.go:87,89`
- `dispatch/workers.go:18,40,41,87,88`
- `dispatch/writer_replay_test.go:94,95,103,104,108,109,140,141,164,169,172,180,182,189,190,386,388,450,451`
- `github/etag.go:25,38,39,50,51,86,87,94,95,109,110,137,139`
- `github/github_test.go:30,39,40,60,61,136,139,140,154,155,285,288,290,312,313,615,619,620,686,691,696,700,704,705,794,802,803,850,852,922,926,927,967,968,1165,1168,1170,2205,2208,2249,2251`
- `github/rate_limit.go:17,25,26,68,79`
- `github/status_test.go:20,35,48,66,68`
- `github/tokens.go:39,41,57,59,63,66,67,68,76,77,90,91,100,101`
- `internal/pgtest/pgtest.go:57,92,94`
- `internal/reaper/census.go:224,315,316,325,326,332,333,345,347`
- `internal/tracing/tracing.go:55,96,97,111,120`
- `itsaplan/client.go:113`
- `itsaplan/decision.go:25,45,46`
- `itsaplan/status.go:42,162,163,175,176,190,191,199,200`
- `kagent/a2a.go:188,207,208,293,314,317`
- `kagent/identity.go:123,124`
- `kagent/stream.go:65,68`
- `notify/client_test.go:216,219,222,236,237`
- `session-control.md:56`
- `status/status.go:201,224,243,288,305,307,328,332,343,346,377,381`
- `status/status_test.go:477,482,483,510,511,528,529`
- `store/store.go:122,172,173,198,199,248,249,1951`

### Channel ownership and signaling

- `alerts/alerts.go:95,97`
- `cmd/connector/atedb_test.go:67,77,92,158,162`
- `cmd/connector/decision_test.go:89,104,136`
- `cmd/connector/guard_probe.go:24,65,67,115,117,244,246,268,270`
- `cmd/connector/guard_probe_test.go:126,127,167,169,171,177,180,181,183,186,188,190,192,194,198,207,249,301,352,378,390,391,540,565,682,683,689,818,819,820,957,958,959`
- `cmd/connector/intsec_writer.go:126,128`
- `cmd/connector/main.go:273,275,328,329,635,637,859,899,904,906,911,912,914,1047,1049`
- `cmd/connector/readiness_test.go:104,109,117,120,123,125,126,128,138`
- `cmd/connector/reaper.go:175,177,200,202`
- `cmd/connector/recovery.go:73`
- `cmd/github-receiver/main_test.go:115,116`
- `config/config.go:948,950,962,964`
- `config/config_test.go:87,88`
- `dispatch/admission.go:45,59,72,120,124,126`
- `dispatch/admission_test.go:556,557,562,564,566,597,608,613,614,642,643,648,650,652,662,666,673,674,706,713,715,717,723,724,754,755,761,765,767,773,774,780,825,826,831,833,835,841,842,853,871,872,878,882,884,890,891,906,931,951,952,957,961,963,981,997,998,1004`
- `dispatch/delivery_test.go:101,3290,4092,4150,4646,4973,6085,6094,6125,6141,6144,6167,6232,6235,6251,6270`
- `dispatch/engine.go:278,459,891,893`
- `dispatch/engine_test.go:670,671,677,679,680,721,726,727,729,730,777,779,783,2853,2856,2863,2915,2916,2918,2919,2922,2923,2928`
- `dispatch/escapes.go:108,110`
- `dispatch/export_test.go:75`
- `dispatch/fault_simulation_test.go:79`
- `dispatch/goal_reasons_test.go:326,330,628`
- `dispatch/human_gate_commit_test.go:21,78,96,111`
- `dispatch/human_gate_test.go:316,338,349,1125`
- `dispatch/reconciliation_wire_test.go:113`
- `dispatch/run_phase_test.go:104,105,109,111,113,137,146,147,149,150,159,161,165`
- `dispatch/sessions_test.go:195`
- `dispatch/task_output_test.go:217,220,222,223,226,227,232`
- `dispatch/usage_test.go:59,61,83,111,114`
- `github/broker_comments_test.go:20,22`
- `github/github_test.go:748,752,758,772,775,778,780`
- `github/status.go:88,92,97`
- `github/status_test.go:23,46,51,52`
- `internal/pgtest/pgtest.go:288,289,291,292,294`
- `internal/reaper/census.go:341,344,359,363,367`
- `internal/reaper/reaper_test.go:120,124,165,176`
- `intsecaudit/run.go:340,342,450,453,465,467`
- `itsaplan/client.go:115,124,127,128,133,139,140,141,149,253`
- `itsaplan/client_test.go:576,579,580,592,595,598,599,603,666,667,674,694`
- `kagent/identity_test.go:96,98,107,111,154,157,163`
- `kagent/status.go:61,65,71,79`
- `kagent/stream_test.go:101`
- `metrics/pooldemand.go:50,53,69`
- `notify/client.go:136,161,182,183,184,219,222`
- `notify/client_test.go:199,200`
- `status/status.go:146,162,174,188,192,199,204,249,250,253,341,354,356`
- `status/status_test.go:45,50,53,54,65,115,119,120,126,131,133,139,308,309,311,312,315,316,317,318,332,334,335,340,344,345,346,348,350,363,365,366,370,371,380,381,401,569,571,572,578,585,587,589`
- `store/deferred_test.go:185,198,207,251,257,261,263,273,274`
- `store/recovery_test.go:188,199,201,203,207,442,443,446,448,449,456,460,465,468,474,477,479,480,484`

### Cancellation and deadlines

- `alerts/alerts.go:99,171,193`
- `cmd/connector/atedb_test.go:136,137`
- `cmd/connector/guard_probe.go:26,40,42,57,116,169,170,245,269,285,286`
- `cmd/connector/guard_probe_test.go:74,78,79,172,178,179,189,199,204,205,210,228,229,259,292,293,331,348,349,353,374,375,380,519,520,548,613,687,688,703,769,770,836,915,916,979`
- `cmd/connector/heal.go:280,284`
- `cmd/connector/intsec_audit.go:72`
- `cmd/connector/intsec_triage.go:72`
- `cmd/connector/intsec_writer.go:127`
- `cmd/connector/intsec_writer_test.go:117,118,170,171`
- `cmd/connector/main.go:84,86,111,174,175,190,198,199,252,253,321,332,560,561,569,636,652,742,743,763,764,775,776,844,853,892,1048`
- `cmd/connector/readiness_test.go:116,123,139,140,180,181,209,210`
- `cmd/connector/reaper.go:28,29,126,137,172,176,188,190`
- `cmd/connector/runbook.go:66,67,308,310,505,507`
- `cmd/github-receiver/main.go:205,207,250,251`
- `config/config.go:949`
- `config/config_test.go:76,77,278,279`
- `dispatch/admission.go:127,669,685,686`
- `dispatch/admission_deadline_test.go:26,37,41,49,54,72`
- `dispatch/admission_test.go:565,572,575,578,615,653,707,718,768,836,845,885,932,964,991,992`
- `dispatch/auto_attest.go:314,315`
- `dispatch/delivery.go:905,906,3187,3188`
- `dispatch/delivery_test.go:465,1030,1034`
- `dispatch/engine.go:429,456,740,782,785,807,846,892,1059,1070,1082,1089,1119,1127,1619,1620,2080,2081,2243,2328,2379,2886,2912,2941,2974,2988,3071,3087,3559,3560`
- `dispatch/engine_test.go:173,531,572,681,724,725,945,1396,1419,1457,1458,1839,1953,2045,2057,2737,2744,2763,2770,2775,2797,2826,2990,3011,3024,3245,3441`
- `dispatch/escapes.go:109`
- `dispatch/fakes_test.go:275`
- `dispatch/goal_reasons_test.go:541,542,554`
- `dispatch/hold_arbiter.go:259,374,378,604`
- `dispatch/human_gate.go:207,441,493,515,516`
- `dispatch/human_gate_test.go:476,477`
- `dispatch/internal/admissionread/read.go:13,14`
- `dispatch/internal/admissionread/read_test.go:35`
- `dispatch/liveness.go:50,75`
- `dispatch/liveness_test.go:50,54,94,115,119,158,165,187,266,450`
- `dispatch/manual_goal_feedback.go:362,363`
- `dispatch/reconciliation.go:81,82,198,199`
- `dispatch/run_phase_test.go:114,119,120`
- `dispatch/task_output_test.go:122,138,160,165,343,344,452,453`
- `github/status.go:81,82`
- `github/status_test.go:63,64`
- `internal/reaper/lease.go:74,75,141,142`
- `intsecaudit/run.go:133,134,330,331,341,359,360,369,387,390,391,416,419,428,451`
- `intsecaudit/run_test.go:334,354,359`
- `intsectriage/run.go:138,139,194,195`
- `itsaplan/client.go:129,142,256,259,270,276,277,285,288,289`
- `itsaplan/client_test.go:588,589,590,591,602,635,636,670,671,691,692`
- `itsaplan/decision.go:47,48`
- `itsaplan/review_test.go:94,95`
- `itsaplan/status_test.go:22,23,53,121,122`
- `kagent/a2a.go:434,435,449,450,486,487`
- `kagent/a2a_test.go:136`
- `kagent/session.go:143,144,155,156,163,164,171,172,223,224,245,246,253,254,280,281`
- `kagent/stream.go:61,62,63`
- `metrics/pooldemand.go:54,55`
- `notify/client.go:172,173,185,211,212,221`
- `status/status.go:97,98,144,145,148,166,167,258,303,304,310,348,357`
- `status/status_test.go:55,74,75,121,134,145,146,306,307,349,395,396,403,405,575,576,588`
- `store/deferred_test.go:183,184,244,245,405,406`
- `store/human_gate.go:176`
- `store/recovery_test.go:145,146,338,339`
- `store/store.go:94,98,102,106,179,180,204,205,213,251,253,1666,1667,1674,1689,1701`
- `store/store_test.go:456,458,459,610,611,649,650`
