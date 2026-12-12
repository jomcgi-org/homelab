# Connector GitHub request reliability

Source review at `80a67f544ad2672974d4539b9e68e3fe4e677f4d`. Package-relative citations below refer to `projects/factory/connector/github/`. Impact rankings describe possible outcomes in code. Production frequency was not measured.

## One installation cooldown gates delivery and status reads

```mermaid
flowchart LR
    D[Delivery client] -->|checks deadline| R[RateLimit]
    S[Status client] -->|checks deadline| R
    R -->|blocks until expiry| N[RequestNotSentError]
    R -->|permits dispatch| H[GitHub API]
    H -->|supplies quota headers| R
```

The writer constructs the shared limiter and cache. Delivery obtains repository tokens through the configured broker. Status uses its own token source and guarded HTTP transport with the same limiter, cache and request observer. The chart supplies the broker URL conditionally. Deployment values set review polling to ten minutes. See `projects/factory/connector/cmd/connector/main.go:428-448,651-669`, `projects/factory/chart/templates/connector.yaml:410-420` and `projects/factory/deploy/values.yaml:447-455`. Diagram transitions follow `client.go:463-479,514-539` and `rate_limit.go:13-37,67-79`.

### Dispatch, cancellation and backoff

1. Each attempt checks the deadline and optional caller guard before obtaining a token. Concurrent cold requests for the same repository serialize behind a mutex. The broker fetch carries the caller context and defaults to a 30-second timeout, but waiting for that mutex cannot observe cancellation. See `client.go:463-496` and `tokens.go:49-95,105-129`.
2. The GitHub request carries the context and checks the limit again immediately before transport. Its default 30-second timeout applies to one HTTP attempt. A transport failure returns directly. Only the first 401 or explicitly retryable 403 invalidates the token and repeats the guarded path. Page walks can span many such attempts. See `client.go:463-479,496-526,775-792`.
3. Zero remaining sets a primary deadline for REST or GraphQL, using a minute if reset is invalid or past. For 403/429, Retry-After accepts seconds up to 86,400 or an HTTP date. Without a future reset or retry deadline, a 429 or a 403 containing “rate limit” sets a shared minute-long cooldown. Concurrent observations only extend deadlines. A blocked caller gets an immediate error. See `rate_limit.go:21-79` and shared-client tests in `github_test.go:1879-1926`.
4. GraphQL POSTs bypass the REST cache. After transport succeeds, decoding rejects partial data accompanied by errors, maps a first NOT_FOUND error, and rejects missing or null data. A GraphQL error in a 200 without exhausted quota headers does not establish a cooldown. See `client.go:799-844`, `rate_limit.go:44-78` and `github_test.go:2262-2282`.

## What constitutes a complete read?

| Reader | Completion contract and edge case | Source |
| --- | --- | --- |
| Open PR inventory | Ascending creation order, 100 rows per page, at most 100 pages. A full final page yields partial results with complete=false. A closure can shift an item behind the cursor even before the cap. | `pulls.go:17-19,233-234,265-288` |
| Recovery | Updated PRs include the entire boundary page. After reaching the time boundary or a short page the reader repeats page one, so consumers can receive duplicates. At the 30-page cap it returns incomplete. Commit association validates each row and returns incomplete after ten full pages. | `recovery.go:12-19,35-81,84-112`, `recovery_test.go:13-71` |
| Revision size | GraphQL fetches 100 nodes after each cursor and verifies both SHAs per page. Empty or immediately repeated continuation cursors produce an error unless an earlier return wins. REST file listing independently stops after 30 pages and returns the accumulated slice. | `pulls.go:303-376` |
| Check history and statuses | Full check history rejects duplicate IDs, short intermediate pages and overruns of total_count. Latest-only returns after one page. Status lookup walks until creator/context match or a short page, invoking the caller guard per attempt. | `checks.go:78-109`, `client.go:769-792` |
| Comment evidence | Issue and review comments page independently. A full final page marks the search incomplete even if author filtering yields few matches. Sorting and the prompt-size limit come afterward. | `app_comments.go:28-82`, `app_comments_test.go:59-105` |
| Bounded lookups | Branch lookup ranks only the first 100 matches. Chart receipt lookup intentionally searches only 20 commits touching the chart. A miss therefore has different meaning from an exhaustive history search. | `client.go:635-663`, `chart_publication.go:26-55` |
| Windowed history | Merge recovery stops at an older update or a short page. Revert lookup walks the date interval to a short page and chooses the earliest matching commit. Both pass the page number into an attempt guard. | `pulls.go:1427-1458,1566-1596` |

## Revalidation and observability

The cache key is the request path including its query, so REST pages have distinct validators. A repeated GET still needs a token, an available quota bucket and an HTTP response. A 304 decodes the body captured with that request's validator. A tagged 200 replaces it before JSON decoding. The mutex-protected LRU drops an oversized replacement and evicts the least recently used key when inserting at capacity. The writer's 256 entries of up to 256 KiB bound retained body payload at 64 MiB. See `client.go:483-526,545-571`, `etag.go:8-29,37-76`, `github_test.go:791-869,1928-1940` and `projects/factory/connector/cmd/connector/main.go:428-443`.

The reviewer separately supports optional bucket snapshots. Restore reads least-recently-used order, skips held paths and revalidates on use. A failed startup load logs a warning and continues. Saves run periodically and at shutdown. See `etag.go:99-146`, `github_test.go:2310-2336` and `projects/factory/reviewer/cmd/reviewer/main.go:314-326,330-368`.

Use `factory_connector_github_requests_total` grouped by operation and kind to distinguish first reads, changes and revalidations. Its denominator is answered requests. Local cooldown refusals and transport failures return before observation. Conversely a GraphQL application error inside HTTP 200 counts as GraphQL traffic. Response logs carry status, resource, used, remaining and reset. Quota callbacks require parseable limit and remaining headers plus a resource name. See `projects/factory/connector/cmd/connector/main.go:305-310,435-443`, `client.go:518-545,1245-1263`, `rate_limit.go:81-90` and `github_test.go:2262-2282`.

## Ranked follow-ups

| Rank | Impact / effort | Failure and remediation | Regression case |
| --- | --- | --- | --- |
| 1 | High / small | A missing pageInfo defaults to terminal, and reaching 3,000 files succeeds even with hasNextPage=true. The reviewer measures that slice when comparison data was truncated. Require explicit terminal evidence and return incomplete when more files remain at the bound. See `pulls.go:319-357` and `projects/factory/reviewer/review/engine.go:2748-2758`. | Supply 30 full pages with a continuation on the last, then a separate response missing pageInfo. Require errors for both and success for an explicitly terminal page 30. |
| 2 | Medium / small | REST open-PR decoding accepts null as a zero-length page and reports complete. Apply the recovery reader's missing-list check before the short-page test. See `pulls.go:270-287`, `client.go:569-572` and `recovery.go:47-57`. | Return null on page two after 100 valid PRs. Require an error and complete=false. Preserve success for an empty array. |
| 3 | Medium / small | A 403 explicitly describing a secondary rate limit alongside zero remaining and a future reset sets only the primary bucket when Retry-After is absent. Classify explicit secondary evidence independently of primary exhaustion. See `rate_limit.go:44-78`. | Send that REST response and assert a subsequent GraphQL probe is locally deferred. Keep the primary-only control in `github_test.go:1879-1885`. |
| 4 | Medium / moderate | Canceled token waiters can remain queued for the repository fetch. Make the per-repository wait selectable on ctx.Done while preserving single-fetch behavior. See `tokens.go:49-82,114-126`. | Hold one fetch open, cancel a second caller, and require its return before releasing the first fetch. |
| 5 | Lower / small | An invalid tagged JSON 200 can enter the cache before decode fails. A later 304 then replays the same decode error. Validate the representation before storing it. See `client.go:545-571`. | Serve malformed tagged JSON followed by a corrected body. Assert the next read is unconditional and recovers. |
