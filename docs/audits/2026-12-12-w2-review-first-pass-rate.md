# Where factory reviews need another coding round

Start with the first fix for a finding that covers several callers. A coder can fix the cited hunk, leave a second caller broken, and need another round. The reviewer already asks for all instances. The opportunity is to check that the coder can find and test them before pushing.

The priorities below rank opportunities by how directly they can prevent a coding round. Their frequency in production remains unverified. All source links point to the audited revision of main.

## Count deliveries and findings separately

For each UTC merge week, divide merged deliveries with zero requested coding rounds by all merged deliveries. Show both counts alongside the percentage. Open deliveries drop out of this denominator, so also track how many reviewed PRs still await merge. A week with many unresolved PRs can look better than its eventual cohort. [delivery_statistics][stats]

The connector starts a review round against the head and tree. Its routing takes a CI-fix flag. Dispatch handles rebase, split and recut triggers separately before incrementing the review-round metric. A review-round count alone cannot tell whether a coder repaired CI or answered a reviewer. [startReviewRound][start] and [dispatchReviewRound][dispatch]

For diagnosis, count distinct PRs with each blocker class as well as total blockers. One PR can have several classes on the same head. The reviewer reuses a record for the same head. Deduplicate by PR and head before counting findings. [roundRecord][record]

## High priority. Close the full class of a finding

The review prompt groups instances with equal severity. It puts their paths and symbols first because later detail can be cut. A named instance left broken keeps the finding open. An overlooked instance gets a new ID. The same incomplete fix can therefore appear as either a persistent blocker or a newly reported one. [findingClasses][classes]

Have the coder map each named instance to a changed hunk or a test. For grouped locations, search for callers outside the changed directory. The committed-diff check already requests callers and requires direct inspection when analysis is incomplete. Use that result once per changed symbol. Wider searches cost time on shared APIs. Limit the extra inspection to callers that depend on the changed behavior. [Coder instructions][coder]

**Check.** Replay a two-caller change where the second caller lives outside the edited package. Leave that caller on the old contract. Verify that the coder identifies it before pushing and that its behavioral test fails until both callers agree.

## High priority. Give the goal reviewer evidence it can verify

The coder brief asks for a file or command per criterion before the final message. Its test checks the paragraph's length, wording and placement. Those assertions survive an answer that cites a passing test for the wrong behavior. The goal reviewer checks private evidence against the commit without running PR commands. A command name alone can leave a criterion unresolved. [selfCheckBrief][brief], [TestRenderIssueBriefSelfCheckParagraph][brief-test] and [factory review rules][goal]

Pair each criterion with the implementation symbol and the assertion that distinguishes old behavior from new behavior. Do this while the coder can still amend the change. Keep criterion text in the private reply. This adds reading time for criteria that span packages, but lets the reviewer follow the evidence without a new session.

**Check.** Give a coder a change with two criteria and a test that covers only one. Check whether its reply locates the covered assertion and identifies the missing one. Repeat after adding the missing behavior and assertion. Check that the public result contains only the service's acceptance summary.

## Medium priority. Separate late discovery from a regression

The classifier checks open IDs and cleared IDs before it examines scope. A changed anchor or an explained change can count as new. An untouched anchor since the first reviewed head can count as late. A change after that first head can instead yield missed. Missing history or an unreadable comparison can yield unknown. Goal findings have broader anchors because an issue edit or any changed path can touch them. [roundFacts.class and anchorTouched][rounds]

Use these classes to select cases for inspection. For each late blocker, compare its anchor on the first head with the delta that exposed it. The later-head prompt already asks for a changed-file cause and preserves high and critical findings. Lowering their severity to improve the rate could hide a real defect. Inspecting historical diffs costs more than counting labels, so sample distinct PRs. [laterRule][later]

**Check.** Replay an unchanged high-severity defect, a caller broken by the next edit, and an unavailable comparison. Verify the first stays blocking, the caller counts as new when its cause explains the change, and missing evidence remains unknown.

## Low priority. Clarify where a disputed finding gets answered

The connector tells the coder to put a finding ID and verifiable counterevidence in the pushed commit. The reviewer cannot read the coder's session reply. Even a fully supported dispute needs a new head when every finding is wrong. Private criterion evidence follows a different route. [reviewResponse][response] and [factory review rules][goal]

Add a short example to the revision prompt only if sampled disputes put evidence in the wrong place. Use a public path and assertion for the disputed code finding. A longer initial brief would cost context on deliveries that never receive a dispute.

**Check.** Render a revision with one disputed code finding and one unresolved private criterion. Verify that the coder places the public rebuttal in the commit and keeps the private criterion in the ticket reply.

## Evaluate a prompt change

Try one change at a time on comparable deliveries. Report first-pass counts by merge week and split subsequent rounds by CI repair and reviewer feedback where the trigger is known. Compare persistent and late blockers per reviewed PR. List unknown classifications and unresolved deliveries beside the rates. If first-pass improves while unresolved deliveries grow, inspect those heads before attributing the gain to the prompt.

[stats]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory-storyboard/delivery_stats.py#L8-L39
[start]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/delivery.go#L2548-L2565
[dispatch]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/delivery.go#L2920-L2937
[record]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/reviewer/review/rounds.go#L162-L190
[classes]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/reviewer/review/prompt.go#L596-L606
[coder]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/files/coder-mandoline.txt#L1-L17
[brief]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/issue_brief.go#L28-L38
[brief-test]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/issue_brief_test.go#L230-L258
[goal]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/REVIEW.md#L46-L69
[rounds]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/reviewer/review/rounds.go#L100-L144
[later]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/reviewer/review/prompt.go#L645-L651
[response]: https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/connector/dispatch/delivery.go#L2940-L2947
