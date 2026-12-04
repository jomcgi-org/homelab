# `factory-session-merge` alerts

The connector closes the HOME issue of a merged session PR itself
(HOME-1572, [session_merge.go](../../../../../factory/connector/dispatch/session_merge.go)).
A `Closes HOME-N` line in the PR body or a commit message moves the issue to
Done, or files an "Activate HOME-N" follow-up for an `Activation:` step.
The healer scans at start, every 10 minutes and after a merged-PR webhook
fact. It retries each issue up to 20 times with backoff.

| Alert | Fires when |
| --- | --- |
| `FactorySessionMergeStuck` | For 15 min, an issue that a merged session PR closes is still open 2 h after its scan, and the healer has not closed or skipped it: it gave up, it keeps failing, or a Done move started and the issue is open again (a crash, or a person reopened it). Read the connector log lines `session merge healer gave up` and `factory_connector_session_merges_total{outcome="error"}`. Close the issue by hand, or fix the cause. The next scan reads each failed issue again and clears the gauge when a person closed it. |

The healer never changes an issue that a person owns (a `human` or
`needs-human` label, or an assignee other than `joesessions` with no
delegate), a closed issue, or an issue that a PR names only in a `Refs`
line. Those count as `outcome="skipped"`, not as stuck.
