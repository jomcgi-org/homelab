# GitHub API budget for factory

The connector and reviewer both wake on GitHub facts. Each also reconciles every ten minutes. Size the hourly budget for both paths. The configuration records an estimate of two GraphQL points per open PR per reviewer reconcile. Current point costs, cache hit rates and remaining quota need runtime samples. [Connector settings](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/deploy/values.yaml#L416-L451) · [Reviewer settings](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/deploy/values.yaml#L854-L874)

```mermaid
flowchart LR
  facts[GitHub facts in factory-db] -->|make owned PRs due| connector
  facts -->|select PR or head| reviewer
  timer[Ten-minute reconcile] --> connector
  timer --> reviewer
  connector -->|read PR detail| graphql[GitHub GraphQL]
  reviewer -->|read head history| graphql
  connector -->|check statuses and runs| rest[GitHub REST]
```

## High priority. Measure headroom per installation and resource

Use 5,000 per hour as a planning limit for each primary resource. Verify the actual limit for each installation. At six passes per hour, the reviewer estimate alone gives the following scenarios. The residual must also cover focused wakes, extra pages and other clients sharing that installation.

| Open PRs | Reviewer points/hour at two points per PR | GraphQL points left from 5,000 |
| ---: | ---: | ---: |
| 50 | 600 | 4,400 |
| 100 | 1,200 | 3,800 |

For a connector handling 50 owned PRs, each point per scheduled PR read adds 300 points per hour under the same cadence. A sustained 15-second wake cadence permits 240 focused polls per hour for one busy PR. These are sensitivity estimates. Do not add the two workloads until their installation identities match. [Poll settings and estimates](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/deploy/values.yaml#L440-L451) · [githubFactGap](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/dispatch/github_facts.go#L11-L31)

For REST, count charged reads and writes separately. For example, 1,000 successful cacheable GETs with 700 authenticated 304s and 100 additional writes cost about 400 core requests. That leaves 4,600 before other traffic. Error responses require inspection. A 401 costs no quota. [requestKind](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/client.go#L1234-L1262)

Check the minimum of `factory_reviewer_github_quota_remaining_ratio` over an hour by installation and resource. Compare with the first and last observed used counts within each reset window. Group logs by resource and reset before taking differences. Concurrent callers contribute to those differences. Adding counters across clients can count the same remaining balance twice. Keep the secondary backoff separate. A retry delay can stop both paths while primary points remain. [Reviewer gauges](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/cmd/reviewer/main.go#L140-L171) · [RateLimit.check and observe](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/rate_limit.go#L12-L87)

## High priority. Attribute GraphQL points before splitting queries

The connector's PullRequestDetail fetches reviews, limited review IDs, queue state and up to 100 threads with 50 comments each. One POST can therefore return up to 5,000 thread comments. That response bound measures neither actual rows nor billed points. Splitting thread reads could save work on unchanged PRs. A second read adds latency and can see a different head. Check cost per named operation and compare decisions on the same head before moving any evidence out of the detail read. [pullRequestQuery](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/client.go#L846-L872)

The reviewer reads PullRequestHeads on individual PRs. The query walks commit and force-push history with nested check suites and completed runs. Earlier pages add requests. Ambiguous suites can require REST reads. A full pass multiplies the work by the open PR count. A focused pass still incurs the cost for selected heads. Sample short and long histories separately. Record page count, operation cost and REST fallback count together. Smaller pages reduce payload but can increase round trips. Preserve the historical checks on force-pushed heads. [pullRequestHeadsQuery and page readers](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/pulls.go#L630-L712) · [Reviewer callers](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/review/engine.go#L1613-L1695)

Rank operations first by hourly count, then by count times observed cost. Both request counters label GraphQL responses by operation. They count answers, including GraphQL errors in HTTP 200. To isolate cost during concurrent traffic, sample query cost in a follow-up instrumented read. Treat a delta in installation usage as an aggregate. The bounded status batch already has a one-point design estimate. Measure its frequency before changing its batch size. [githubOperation](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/rate_limit.go#L81-L101) · [StatusBatchSize](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/status.go#L21-L29)

## Medium priority. Separate conditional success from REST coverage

A repeated cacheable GET sends If-None-Match. A 304 reuses the saved body. Changed content requires a fresh body. The connector holds 256 entries with a 256 KiB body limit. Oversized bodies skip retention. New paths, eviction and cold starts create unconditional reads. The reviewer uses a cache with a default capacity of 1,024 entries and can restore a bounded snapshot. A restored validator still needs a server round trip. [Client request handling](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/client.go#L500-L565) · [ETagCache](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/etag.go#L8-L76) · [Connector wiring](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/cmd/connector/main.go#L430-L445) · [ETagSnapshot.Load and Save](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/review/etag_snapshot.go#L38-L99)

Run this query once per service by substituting its counter name. Keep the operation label. Use the hourly increases to calculate both ratios below. Report an empty denominator as missing data.

```promql
sum by (operation, kind) (increase(factory_reviewer_github_requests_total[1h]))
```

| Question | Numerator | Denominator (successful REST reads) |
| --- | --- | --- |
| How often does revalidation succeed? | not_modified | not_modified + changed |
| What share of reads avoids a primary charge? | not_modified | not_modified + changed + first_read + uncached |

Use `factory_connector_github_requests_total` for the connector. A high conditional success rate can coexist with many first reads. Compare reviewer eviction increases and first reads across restarts before raising capacity. Extra entries use memory. Increasing capacity cannot help paths that skip caching. Verify the change reduces charged reads per open PR at comparable activity. [Reviewer counters](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/cmd/reviewer/main.go#L145-L169) · [Connector counter](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/cmd/connector/main.go#L303-L310)

## Medium priority. Verify wake coverage before extending reconcile intervals

The connector processes up to four batches of 1,000 facts per tick. It makes owned PRs due for delivery and human-gate checks. GitHub reads establish current state. Repeated facts for one PR share a 15-second minimum gap. Compare facts consumed, PRs woken and receipt lag during bursts. A longer gap reduces reads but delays gate decisions. [wakeFromGitHubFacts](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/dispatch/github_facts.go#L11-L50)

The reviewer maps PR and review events by number, and status and check events by head SHA. It skips its own comments and checks. A merge group with a PR gets focused work. An unmapped group requests a full pass. Destroyed groups produce no wake. Startup and periodic full passes repair missed facts. Verify each mapping with TestFocusOfBatchesFacts. Compare focused versus full pass counts and measure time to discovery after withholding one fact in a test. Extending the interval saves idle reads but extends that recovery time. [focusOf and consume](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/cmd/reviewer/wake.go#L107-L165) · [TestFocusOfBatchesFacts](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/cmd/reviewer/wake_test.go#L336-L363)

## Low priority. Tune the cache after measuring cold reads

If first reads cluster immediately after reviewer restarts, compare restored entry counts with subsequent 304s before increasing the snapshot bound. Larger snapshots increase storage traffic and restore time. If first reads coincide with steady eviction instead, compare the active path count with cache capacity. Verify both cases against hourly charged reads and process memory. [ETagSnapshot.Save](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/reviewer/review/etag_snapshot.go#L81-L100) · [ETagCache.Restore](https://github.com/jomcgi-org/homelab/blob/6fd62638dded1d3d1da986623b2b9ef2b8b15551/projects/factory/connector/github/etag.go#L124-L147)
