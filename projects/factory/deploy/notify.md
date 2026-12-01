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
with that nonce. Before it posts, the bridge reads the channel's messages from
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
