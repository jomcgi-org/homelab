# Review

What to check and how to rate it is in the root [`REVIEW.md`](../../REVIEW.md),
with every `REVIEW.md` that applies to the changed paths. This page is the
process.

The reviewer is independent of the author. It reports findings without
editing, committing, pushing, running `ci` or executing anything from the PR.
Independent agent review satisfies the review step under `AGENTS.md` "Merge
authority"; routine human sign-off is unnecessary outside `REVIEW.md` "Joe
decides".

The first review covers the whole diff at the head SHA. Later heads follow
`REVIEW.md` "Later heads". The landing owner confirms that the review and the
required checks cover the current head: the reviewer service for the
`factory review` check. A passing review permits landing. Whether and when
to land stays with the landing owner, and a hold on landing still applies.

On a docs, test or spike PR, the goal check's criterion findings advise and
do not block
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1127#comment-17235)).
The service sets the class from the changed paths and the trusted issue
title, never from PR text or labels (`projects/factory/REVIEW.md` "What the
agent sees"). The stated-problem finding, the code review and the human gate
block on every PR.

Factory work authored by `jomcgi-factory[bot]` needs Joe's APPROVED review
when it touches a gated path or has a `human-gate` finding. Sessions Joe
guides as `jomcgi` may use approval by authorship under his
[decision](https://github.com/jomcgi-org/homelab/issues/7817#issuecomment-6891640540)
and the [#8049 scope](https://github.com/jomcgi-org/homelab/issues/8049). Such
a session lands a gated change only when Joe asked for it in that session.
The PR must be authored by a `humanApprovers` account, with its head in the base
repository and every push since the latest branch creation by those accounts.
The reviewer rechecks complete activity within 100 events on every poll and
requires the newest push to match the head. A CI format commit pushed with
Joe's token counts as his push.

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
this exclusion applies until then. Hold labels, shared-head, foreign-check
and restart-recovery holds still need an APPROVED review. Other findings and
required checks still block, and eligible PRs use the merge queue through
requested auto-merge.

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

A reviewer prompt, model or verdict change reports its score in the PR.
Replay each scored base-to-head diff in `projects/factory/reviewer/eval/cases.json`
with the candidate reviewer. The heads precede the corrective commits on
the source branches. Give the agent only its ordinary review inputs. Use
the tuning split for prompt development.

After each replay, save the raw agent findings, base SHA, final check conclusion
and IDs of findings that blocked the check. Independently compare the findings
to the one-sentence answer and record the ID naming that specific failure,
preferring a blocking match when several findings identify it. Use null for a
miss. Store the records in a JSON object keyed by head SHA, for example:

```json
{
  "<head>": {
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
Its head is the original PR's head, and it needs `git fetch origin
pull/N/head`. `score.py` refuses a second case for one key. A case in split
`caught` records a defect that a blocking finding named on the original
head; scores skip it.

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

Build the deployed-agent adapter with
`go build -o /tmp/replay ./projects/factory/reviewer/cmd/replay` and pass
`--reviewer /tmp/replay` from the pinned checkout. Set `REVIEW_A2A_URL`
to the authorized kagent A2A gateway and, when required, `REVIEW_TOKEN_FILE`
to its projected caller token. The target is homelab-reviewer in
factory-r-homelab-review. Its deployment supplies the system prompt and tools.

Set `REVIEW_INPUTS` to a private directory containing `<head>.json` for
each replay, serialized from the historical first-round review.PromptInput
with its PR metadata, changed files and base-revision Rules. Keep the
adjudication and subsequent PR history out of these snapshots. This runner
evaluates ungated initial code reports with the review package's assessment.
