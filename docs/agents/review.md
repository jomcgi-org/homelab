# Review

What to check and how to rate it is in the root [`REVIEW.md`](../../REVIEW.md),
with every `REVIEW.md` that applies to the changed paths. This page is the
process.

The reviewer is independent of the author. It reports findings without
editing, committing, pushing, running `ci` or executing anything from the PR.
Independent agent review satisfies the review step under `AGENTS.md` "Merge
authority"; routine human sign-off is unnecessary outside `REVIEW.md` "Joe
decides".

The first review covers the whole diff at the head SHA. `REVIEW.md` "Later
heads" has the rules for the next ones. The landing owner confirms that
`factory review` and the other required checks cover the current head. A
passing review permits landing. Whether and when to land stays with the landing
owner, and a hold on landing still applies.

In factory v2, a Claude turn reviews each ready head, including `jomcgi` PRs
([workflow](../../projects/factory/v2-architecture.md#prreviewworkflow-and-candidate_review_v1),
[decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-3476#comment-39259)).
The optional `authorApproved` pass (`Review skipped: author approves`) is off
([rule](../../projects/factory/ARCHITECTURE.md#authorship-pass)). A review
reads the root `AGENTS.md` and `REVIEW.md` and the scoped `REVIEW.md` files, all
from the base branch.

After the push, [the goal check](https://factory-plan.jomcgi.dev/factory/issue/HOME-2511)
compares the head with each Done-when line of its HOME issue. Only the
separate goal prompt gets issue text. An unmet or unverified line fails
`factory review` with fixed wording. It advises on a verified maintainer PR
or a [docs, test or spike PR](https://factory-plan.jomcgi.dev/factory/issue/HOME-1127#comment-17235).
After an issue edit, comment on the PR or edit its description to run the
check again. The issue edit alone sends no signal.

Factory work authored by `jomcgi-factory[bot]` needs Joe's APPROVED review when
it touches a gated path or has a `human-gate` finding. Sessions Joe guides as
`jomcgi` may use approval by authorship under his
[decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6891640540)
and the [#8049 scope](https://github.com/jomcgi-org/homelab/issues/8049). Such
a session lands a gated change only when Joe asked for it in that session. The
PR must be authored by a `humanApprovers` account, with its head in the base
repository and every push since the latest branch creation by those accounts.
The review reads the whole push history of the branch, and its newest push must
match the head. A CI format commit pushed with Joe's token counts as his push.

The waiver verifies the GitHub accounts behind the PR and its pushes.
Joe's decision also covers other traffic using his account. GitHub activity
does not attest who supervised a session; the session remains responsible
for following Joe's request to land. HOME-56 excludes Renovate from this
account-based permission.

Renovate never gets this waiver: `renovate/` branches and commits with its
git author email are excluded, using base `renovate.json` `gitAuthor` when
set. Both `renovate@whitesourcesoftware.com` and the maintenance workflow's
`renovate[bot]@users.noreply.github.com` remain excluded when `gitAuthor` is
configured. Renovate needs a separate identity without admin permissions;
this exclusion applies until then. A hold label and a shared head still need an
APPROVED review. The authorship waiver clears the human gate; blocking
review findings and required checks still block the PR. Eligible PRs use the
merge queue through requested auto-merge.

A PR that passes the same authorship check is a verified maintainer PR
([rules](../../REVIEW.md#verified-maintainer-prs),
[decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-3488#comment-40375)).
Its title and description state the intent, so an intentional change needs no
separate note or decision link. Critical and high findings block. The review
comment shows medium and low findings as advice.

## Changing rules

Prefer a CI check to a rule (`docs/agents/evolution.md`). A rule is for what
a reviewer can check from a diff and CI cannot yet.

- A rule is one bullet: a bold name, what the diff must show, the failure it
  prevents, and the PR or issue it came from. It may name a severity.
- The PR adding a rule gives one change the rule must still allow, and
  checks the rules already on the path for a duplicate or a conflict.
- The PR adding a rule shows that a reviewer can apply it. Run three
  independent agent reviews, with the new rule, of the source PR at its
  original head. If fewer than two report the source failure, add a test or
  CI check instead.
- A `REVIEW.md` holds at most twelve rules. A thirteenth replaces or merges
  one.
- A rule is removed in the PR that adds the check enforcing it or deletes
  the code it guards. The owner of the domain's `ARCHITECTURE.md` prunes
  rules that produced no finding in 90 days and whose source failure a test
  now covers.

## Reviewer evaluation

A reviewer prompt, model or verdict change reports its score in the PR. Replay
each scored base-to-head diff in `projects/factory/reviewer/eval/cases.json`
with the candidate reviewer. Each defect case pins a commit before the fix.
Give the agent only its ordinary review inputs. Use the tuning
split for prompt development. The cases and the scorer come from v1
([HOME-2506](https://factory-plan.jomcgi.dev/factory/issue/HOME-2506)), and the
repository has no adapter for the v2 review yet.

After each replay, save the raw agent findings, base SHA, final check conclusion
and IDs of findings that blocked the check. Independently compare the findings
to the one-sentence answer and record the ID naming that specific failure,
preferring a blocking match when several findings identify it. Use null for a
miss. For each escaped defect, use the head SHA followed by a slash and its
escape key. Adjudicate each defect separately even when two share a head.
Use the head SHA alone for cases without an escape key, including controls.
Older head-only records for escaped defects work when the case has a unique
head in the manifest. The following example shows two defects and a control using
illustrative findings.

```json
{
  "<9056-head>/8973-home-1089": {
    "base": "<9056-base>",
    "findings": [],
    "matched_id": null,
    "blocking_ids": [],
    "conclusion": "success"
  },
  "<8973-head>/8973-home-1518": {
    "base": "<8973-base>",
    "findings": [{"id": "mtime"}],
    "matched_id": "mtime",
    "blocking_ids": ["mtime"],
    "conclusion": "failure"
  },
  "<control-head>": {
    "base": "<base>",
    "findings": [],
    "matched_id": null,
    "blocking_ids": [],
    "conclusion": "success"
  }
}
```

Run `python3 projects/factory/reviewer/eval/score.py results.json` and include
the counts alongside the rates. The optional `--split tuning` scores development
replays separately. An unrelated blocking finding earns no defect credit.

Controls use a null answer. Select merged factory-authored PRs with comparable
added plus deleted lines and verify 30 days of subsequent history for reverts
or corrective changes before freezing their revisions. The earliest commits
by Factory date from November 14, 2026.

A case with an `escape` key replays a defect that reached `main`
([escaped defects](../../projects/factory/connector/escaped-defects.md)).
Use the pinned `base` and `head`. For a source branch, fetch `pull/N/head`
from `origin`. The Garage case `8973-home-1089` uses `8fd5b002c4` on `main`
because the final head of #9056 includes the fix.
`score.py` refuses a second case for one key. A case in split `caught`
records a defect that a blocking finding named on the original head.
Scores skip it.

Each defect case also needs an entry in `rubrics.json`, which matches a finding
to the defect without a person. For a new scored case, run
`python3 projects/factory/reviewer/eval/make_fixtures.py`, then update the list
of fixtures in `projects/factory/v2/worker/review/evaluator/BUILD` and
`unique_prs` in `experiment.yaml`. `score.py --gate results.json` fails for each
missed defect.

To replay and score in one command from a checkout containing the pinned
commits, run `python3 projects/factory/reviewer/eval/score.py --reviewer /path/to/candidate-adapter`.
Supply an executable for the candidate under test. It receives the base and
head SHAs as arguments and the git diff on stdin. It runs the candidate with
its usual review context and writes a JSON object containing `findings`,
`blocking_ids` and the service's `conclusion` on stdout. After each defect
review with findings, enter the matching finding ID or press Enter for a miss.
A successful replay saves every scored record, including controls and misses, in
`results.json`. Use `--output PATH` to select a fresh evidence file for another run.
Pass that file as the positional argument to reproduce the aggregate scores.
Only the adjudicator sees the answer during this exchange.
