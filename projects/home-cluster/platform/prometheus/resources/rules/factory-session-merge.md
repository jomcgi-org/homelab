# `factory-session-merge` alerts

The connector closes the HOME issue of a merged session PR itself
(HOME-1572, [session_merge.go](../../../../../factory/connector/dispatch/session_merge.go)).
A `Closes HOME-N` line in the PR body or a commit message moves the issue to
Done, or files an "Activate HOME-N" follow-up for an `Activation:` step.
The healer scans at start, every 10 minutes and after a merged-PR webhook
fact. It retries each issue up to 20 times with backoff.

| Alert | Fires when |
| --- | --- |
| `FactorySessionMergeUnclosed` | For 15 min, an issue that a merged session PR closes is still open 2 h after its scan. Either the healer has not closed it (it gave up, it keeps failing, or a Done move started and the issue is open again), or it skipped the issue in the last 24 h as `human_owned` or `factory_active`. Read the connector log lines `a merged Closes line left its issue open` and `session merge healer gave up`, and `factory_connector_session_merges_total{outcome="skipped"}` by `reason`. Close the issue, or move it if it must stay open. The next scan reads each issue again and clears the gauge when it is closed or a person changed its status after the scan. |

The healer never changes an issue that a person owns, a closed issue, or an
issue that a PR names only in a `Refs` line. A person owns an issue with a
`human` or `needs-human` label, or one assigned with no delegate to someone
other than `joesessions`. Joe's own PR is the exception: its `Closes` line
closes an issue assigned to Joe (HOME-1706). A skip counts as
`outcome="skipped"` with its `reason`, and the alert counts the skips that
leave the issue open.
