# Agent notifications

The factory connector posts to `POST /notify` on the in-cluster Discord bridge.
Set `discord.bridge.policy.notificationChannels.homelab` to the approved channel ID.
Provision a dedicated random caller password in the 1Password item selected by
`connector.notify.itemPath`, field `app-password`. Enable `connector.notify.enabled`
once the bridge and credential are available. Both workloads read the mounted
field on each request. The bridge accepts only the factory-connector identity.

The request contains Channel (homelab), Level (info, warn or error), and Text
with Key, Title and optional Status, Count and canonical Link. Both ends validate
the fixed vocabulary. Discord receives a Components V2 post with mentions
disabled, a stable nonce for short-window retry deduplication and a `ref` line
with that nonce. For ordinary notices, the bridge reads the channel's messages from
the start of the UTC day (at most 1,000) and skips a key that Bosun already
posted there. The record is the channel itself, so a same-day restart of either
workload posts nothing new. Bosun needs View Channel and Read Message History in
the channel; a failed read returns 502 and the connector retries. Confirm the
connector startup smoke notification in the homelab channel after rollout,
restart the connector, and confirm there is still one message.

This path ships off: the deploy values set neither the channel nor
`connector.notify.enabled`. Agent sessions have no notify tool: the hub's
`monolith-agent-notify` went with the hub (HOME-262). HOME-228 tracks an
entry point for them on the bridge.

## Daily delivery retrospective

Each retrospective covers the 24 hours up to the scheduled 00:35 UTC cutoff.
Consecutive reports share a boundary even when the connector claims a run late.
The connector supplies merged PR titles and HOME issues with a recorded transition into a completed column
during that window, including issues later reopened or archived. It freezes these records for retries and resolves links
from their positions in that snapshot. The agent supplies project names and short
outcome sentences. A merge or Done transition alone provides no rollout evidence.
The post includes the current count of Todo issues assigned to Joe without a delegate,
a link to the first such issue (otherwise the HOME board), and up to ten overridden
decisions by HOME key. A day without merges uses one summary line. On retry the bridge searches for the report marker back to the report date, including across UTC midnight. A failed or timed-out history read leaves the send pending. The connector saves the validated report when it processes the planner result. It retries delivery separately with the original report date, so a channel outage leaves the next daily run eligible.

After the compatible chart is published and pinned, enable the notify sink after provisioning the channel and credential described above.
Enabling notify transfers the 00:35 UTC slot from Delivery Health to the retrospective.
Check the startup smoke post and the next scheduled retrospective in the same channel.
After verifying the retrospective, disable connector.triageDigestWebhook.enabled through GitOps, remove the corresponding webhook exception from REVIEW.md in that change, and check that the next day has only the retrospective.
For rollback, restore its review exception if removed, enable the legacy webhook and disable notify in the same GitOps change as the pin rollback. The older chart receives no retrospective cron or prompt. Reverting restores the old webhook path and preserves HOME-386 audit comments and
previously delivered Discord messages.

A sustained itsaplan outage reaches Discord without this path: the
`FactoryItsaplanOutage` Prometheus alert reads the connector's
`factory_connector_itsaplan_unavailable` gauge, which the connector sets with
notifications off (HOME-960).

## HOME-385 rollout verification

The HOME-385 local replay used 22 ms HTTP latency, twenty held issues with one
shared open blocker, one deferred board and two PR checks. Counts are
coordinator HTTP requests per simulated sweep.

| Revision | Deferred | Admissions | Delivery | Total | Requests/s |
| --- | ---: | ---: | ---: | ---: | ---: |
| Before pacing | 2 | 60 | 4 | 66 | 42.52 |
| With pacing and shared blocker reads | 2 | 41 | 4 | 47 | 10.63 |

After rollout the delivery owner samples
`select request_count, last_request from apikey where name='agent:Factory coordinator'`
several times over one minute during normal sweeps and records the readings on
HOME-385. The acceptance threshold is below 300. The chart's PostSync bootstrap sets
the verified or re-minted coordinator key to 1,000 requests per 1,000 ms.
A rollback to an older chart keeps that ceiling: the old bootstrap does not
set key limits, and the unpaced connector has run on 1,000 since the
2026-11-18 22:05Z stopgap. The upstream 100 ceiling is what caused the
outage, so no hook lowers it.

## FactoryConnectorStalled

Check connector logs for admission, send and tick errors. Compare
`factory_connector_busy_runs` by agent with the configured concurrency.
If all slots are occupied, inspect those runs' task progress and lease
deadlines. If slots are free, inspect the oldest runnable run and its latest
send outcome. An accepted send or an empty runnable queue clears the alert.

## FactoryUnresolvedPRCreate

Find the work item ID in connector logs around the timestamp reported by
`factory_connector_oldest_pr_create_timestamp_seconds`. Look for "opening the PR failed"
and check GitHub for open and closed PRs on the item's branch. Check the connector's
GitHub access if lookups are failing. Once the connector discovers and records the
PR, its mark clears. If the branch still has no PR, escalate the work item and
branch to the delivery owner before attempting another create.

## FactoryIdleRoundsParked

Find "revision round ended without a new commit" in the connector log. It
names the work item, run, PR and head. Many parked PRs at the same time
point to a shared cause: coder pushes fail, but the coders report success.
Push from a coder session to a scratch branch, then read the remote ref with
`git ls-remote`. Check the push guard, branch protection and the coder's
GitHub credential. After you repair the cause, each parked PR still waits
for a new commit or for feedback from a new source. Feedback from the same
source on the same head does not act again.

## FactoryMergeQueueNeedsPerson

Find "merge queue removal" with `needs_person=true` in the connector log. It
names the work item, PR, head and action. A stale-base rebase can park
before enqueue. The HOME issue has the round or cap comment.

- `action=capped` with `reason=failed_checks` or a timeout: the queue removed the
  same green head 3 times. Read the merge-group checks on the PR. A shared
  cause, such as a reviewer rate limit, can remove many PRs at once. After
  you repair it, enqueue each head again by hand.
- `action=round_limit` or `rebase_limit`: no round remains. Fix the branch,
  or close the PR.
- `action=parked`: a rebase pushed nothing, or a round pushed nothing on a removed or conflicting head, after any configured idle retry.
  A branch with a merge commit fails with `invalid_merge_commit`: rebuild it
  as one commit on main and push with `--force-with-lease`.

## FactoryKagentSendRefused

Find "kagent did not accept the send" in the connector log. The `run` field
names the run, and `factory_connector_oldest_refused_send_timestamp_seconds`
gives the first refused call. Check that run's kagent session for a task that
still runs, and check that its worker pool has a ready worker. A send that
kagent accepts, or a run that closes, clears the alert.

## BosunDiscordGatewayDisconnected

Check the bridge target on Prometheus's Targets page, then inspect the bridge pod's logs in the `factory-discord` namespace. Repeated
gateway URL errors point to Discord API access. For connection errors, check
the bridge's outbound WebSocket access and Discord service status. The bridge
retries automatically. A READY or RESUMED dispatch restores the gauge to 1.

## BosunDiscordBridgeMissing

Check pod status and events in `factory-discord`. For a restarting bridge,
inspect the previous container's logs for a fatal gateway close code. If
the pod is running, inspect the bridge target on Prometheus's Targets page
for discovery and scrape errors.
