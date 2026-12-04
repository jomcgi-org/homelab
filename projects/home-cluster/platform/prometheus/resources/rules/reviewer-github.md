# Reviewer GitHub read failures

| Alert | Fires when |
| --- | --- |
| `FactoryReviewerGitHubFailing` | A binding stays above 30 failed pull request head reads per 15 minutes for 15 minutes (warning). |

The usual cause is the reviewer GitHub App hitting its GraphQL rate limit.
Check the reviewer logs for the affected binding and look for `RATE_LIMIT`.
Inspect `factory_reviewer_github_quota_remaining_ratio{resource="graphql"}`
for the installation. After the quota resets, verify head reads succeed and
reviews resume. If quota is available, use the GitHub error in the logs to
diagnose the failing reads. The alert keeps firing for 30 minutes after recovery.
