# Arbiter notices

Run `python3 reconcile.py` every minute with Python 3.11+ and boto3. Use
one persistent, privately writable SQLite file at `JOURNAL` and serialize
invocations, for example with `flock -n /var/lib/arbiter/worker.lock`.
Keep the journal across upgrades and back it up. On first run the worker
imports all retained arbiter decisions from the reviewer's audit bucket.

Supply the following through the worker's secret store.

- The Garage endpoint, region, bucket name and S3 credentials in the same
  environment variables as the reviewer's bucket secret. Grant list and
  read on arbiter records and write on `state/arbiter-suspended`.
- `TRACKER_API` (tracker API base), coordinator `TRACKER_KEY`,
  `HOME_COLUMN_ID` and Joe's immutable tracker ID in `JOE_USER_ID`.
- The alerts Discord webhook in `ALERTS_WEBHOOK` and a repository-scoped
  `GITHUB_TOKEN` with permission to read PRs and create revert branches and PRs.

The worker needs network access to those four services. Use bucket or
mirror audit storage for the reviewer. Historical notices identify heads whose veto window has closed. An actionable HOME notice accepts Joe's
original, unedited `/veto` comment for the exact merged head. A delayed
poll uses the comment's creation time. Check worker exit status for failed
deliveries, including reverts that GitHub cannot apply cleanly.

To roll back, stop the schedule and roll back the reviewer. Preserve the
journal, tickets, Discord posts, revert PRs and bucket suspension record.

Joe must first approve the veto input and authority policy and land human-gate coverage for both files named in the [arbiter contract](https://github.com/jomcgi-org/homelab/blob/74d656b7baea8ab9e818bff9a850807247580d67/projects/factory/reviewer/review/arbiter.md#proposed-for-joe-to-set). The delivery owner verifies both prerequisites before enabling the timer.

From the current homelab reviewer pod, save the single JSON startup log record with message `arbiter enabled in observe mode` to an operator-owned file readable by the worker. Set `REVIEWER_POLICY_RECORD` to its absolute path. Each run checks the effective veto window (24 hours), threshold (2) and decision count (10) before opening the journal. Stop the timer before changing reviewer policy and repeat this check with the new pod before restarting it.

For a systemd host, install the script under `/opt/factory-arbiter-notices`
with its boto3 virtualenv at `venv`. Install both unit files into
`/etc/systemd/system` and the root-readable environment file at
`/etc/factory-arbiter-notices.env`. After verifying the credentials and
recipient IDs, run `systemctl daemon-reload` and
`systemctl enable --now factory-arbiter-notices.timer`. The oneshot service
serializes timer runs and retains its private state directory between runs.

Set `REVERT_LOGIN` to the GitHub login that issues revert PRs. After an
ambiguous submission, the next poll looks for that author's revert of the
exact merge among the newest 100 PRs targeting the same base branch.

For an older revert, stop the timer and wait for the service to finish. Verify
the candidate PR's author is `REVERT_LOGIN`, its head repository is
`jomcgi-org/homelab`, and its base branch matches the original PR. Check that
the entire body matches `Services.revert_body` for the original PR number and
merge SHA. In the private journal, select the decision by its key and confirm
its original PR and head. For that row only, with `revert_sent=1`, `closed=0`
and `revert_pr IS NULL`, set `revert_pr` to the verified candidate number and
`closed` to 1. Read back both fields and verify `revert_sent` is still 1 before
restarting the timer.

If GitHub rejected the submission, resolve the rejection, verify no revert PR
exists and reset `revert_sent` to zero for that decision before retrying.
Discord delivery is at least once across process crashes.
