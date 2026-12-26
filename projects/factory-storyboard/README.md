# Factory storyboard snapshots

The public, read-only storyboard publishes the factory's story from goals
through individual agent sessions daily (`PUBLISH_REVIEW_DETAIL: "true"`)
via Garage and R2 to `https://jomcgi.dev/factory`. This package holds the
publisher, the snapshot contract and synthetic test fixtures (no real sessions
appear in the fixtures).

HOME-68 added the contract and fixtures. The reader lives at `/factory`
in `projects/jomcgi-site/web` (HOME-224). This package has no separate site.

## Snapshot contract

`schema/v1/snapshot.schema.json` is a draft-07 JSON Schema. Its definitions
describe the manifest and the story, goal, issue and session objects.
`schema/types.ts` carries the corresponding TypeScript types. Every document
has `version: 1`; object documents also have a `kind`. A new incompatible
contract gets a new schema directory and version. Readers must reject
unsupported versions rather than treating them as the current format.

`manifest.json` is the only mutable document. It holds `generatedAt`, the
story path, and maps of every current goal ID, issue key and session ID to
an object path. Object paths have the form `objects/<sha256>.json`, where
the digest covers the exact UTF-8 bytes, including whitespace and a trailing
newline. Reformatting an object changes its address. Objects are immutable;
publish all new objects before replacing the manifest. References use typed
IDs, so a goal or issue can refer to another record without embedding its
current content hash.

The story carries its headline, narrative, goal chapters and progress,
named stats, chart series, work in progress and recently shipped issues.
The reader shows a non-empty `notice` on every factory page. When the newest
event is more than 48 hours older than the snapshot, the publisher writes a
fixed notice with the UTC date of that event, and an empty one otherwise. A
second fixed notice gives the date of the review, speed and token charts when
only they are old. While the [T3 usage](#t3-usage) counts,
the notice also gives its newest day.
The story's optional `issues` index lists every published issue with its
goal, title, state and the times it opened, merged and last changed. A
reader lists and counts issues from it without reading each issue object
([UX review](https://github.com/jomcgi-org/homelab/issues/9193)). The index
is complete or absent: a reader ignores one that does not list exactly the
manifest's issues.
An entry of the index can have the field `origin`, which says who delivered the
issue: `factory` for a coder of the factory, `session` for a session. It comes
from the author of the pull request that closes the issue. No publisher writes
the field yet. A site rejects a story with a field that it does not know, so
each site must know `origin` before a publisher writes it.
Goals carry their chapter, issue keys and burn-up measurements. Issues carry
one ordered timeline with issue creation, session turns, PRs, review rounds,
checks, merge queue changes and merge. Sessions carry individual turns, tool
calls and diffs. The allowed states are Working, In review, In merge queue,
Shipped and Stopped.

Narrative fields allow numeric claims only through `{{stat:key}}` placeholders.
The reader must fill them from the story's stats and display an en dash for an
unknown key. All text, including tool input, tool output and diffs, is plain
text. Readers must never interpret it as HTML or Markdown. Only typed IDs
and PR numbers become links; PR links use
`https://github.com/jomcgi-org/homelab/pull/<number>`.

A withheld turn contains only its number, timestamp, role and `withheld: true`.
It cannot contain text, tool calls or a diff. Readers must display:
"This turn was withheld because it matched the secret scan."
The publisher owns scanning and withholding; the site performs no secret scan.

## Fixtures and validation

The fixtures describe a fictional reading-list project. They include every
object kind and state, an empty goal, an unknown stat placeholder, a withheld
turn and a long transcript with tool calls, diffs and script-looking plain text.
`schema_test.py` uses the repository's existing `jsonschema` dependency to
check the schema, every fixture, exact byte hashes, typed cross-links and
invalid inputs. It runs independently of the later web package:

```sh
python3 -m pytest projects/factory-storyboard/schema_test.py
```

The Bazel targets are `//projects/factory-storyboard:schema_test` and
`//projects/factory-storyboard:rehash_test`. The rehash regression tests also
run with `node --test projects/factory-storyboard/fixtures/rehash.test.mjs`
from the repository root. Run `ci lint`,
`ci regen` and `ci ratchet` before pushing. BUILD generation and remote tests
run in PR CI for factory source guests.

After editing fixture objects, run this from the package root:

```sh
node fixtures/rehash.mjs
```

It reads all objects before changing files, rejects occupied or duplicate
destinations, then creates the new objects and updates the manifest paths
before removing the old files. A conflict found before writing leaves every
file unchanged; resolve it before rerunning. New objects use exclusive creation
so existing files cannot be overwritten.
The repository formatter excludes immutable fixture objects to preserve
their addresses.

## Reader and publication

The reader fetches `/data/factory/manifest.json`, then
`/data/factory/<object path>`, and polls the manifest every 60 seconds.
`schema/validate.ts` interprets the JSON Schema subset used by this contract
without generating code. The reader verifies hashes before displaying objects.
Missing or invalid objects leave the rest of the page readable. Vite serves
fixtures at those paths in development and tests; production builds contain none.

The factory-storyboard CronJob runs in the factory namespace daily at
05:17 UTC. Its ServiceAccount uses the read-only connector database login and
Garage read-write claims for `factory-public` and for the private bucket
`storyboard-state`, and a read claim for the private bucket
`storyboard-t3-usage`. The publisher reads the last
manifest and lists the objects, so it writes only the objects that this
manifest or the bucket lacks, and the objects that it repairs (below). The
same list shows it which objects can
expire. Its root filesystem is read-only, and the secret scan writes its
input files to a 256 MiB `/tmp` emptyDir.
Its egress allows only factory-db, the itsaplan API, Garage and
`api.github.com` on port 443. No
storyboard pod can reach the kagent controller, because its trusted-proxy
listener accepts unverified bearer tokens
(`projects/factory/ARCHITECTURE.md` finding 5).

The publisher writes an object again when its listed ETag is not the MD5 of
its content, and logs `has the wrong ETag` with its key. It also does this
when a published object changed after the last manifest, and logs `changed
after the last manifest`. When it has no last manifest to compare with, it
logs `the last manifest is absent` or `the last manifest is not a manifest`.
A site refresh fails on an object with other content, so the sites keep their
last copy. A cache can hold the wrong content for one year: purge the URLs of
that key on each host. The list cannot show a data block that Garage lost,
because the ETag stays.

The publisher reads kagent session text through the connector store and
publishes it by default
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-414#comment-5459)).
The connector journals each task's history in `task_transcript`. The
read-only `storyboard_prose_messages` view returns assistant messages and completed
Codex prose segments from the task journal
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-414#comment-5512)).
The Codex harness emits tool calls and results separately as structured data.
A review round has no journal, so it publishes no turn.
Lowering the storyboard chart pin to its prior version selects
`storyboard_messages` and stops publishing Codex prose on the next cycle.

| Rule | Enforced by |
| --- | --- |
| Project HOME only | `storyboard_prose_messages` view |
| Completed tasks only | `storyboard_prose_messages` view |
| Only tasks that the HOME binding's own kagent Agent ran; never the security agent in namespace `factory-intsec` | `storyboard_prose_messages` view |
| No issue labelled `private`, `security`, `security-finding` or `INTSEC`, in any letter case | Publisher, from the itsaplan labels |
| No turn, title or description that the secret scan matches | Publisher, with gitleaks |

The view fixes the project in the database, so the publisher login cannot
read the transcripts of another project. The view matches the session of
the task's attempt, not the current session of the work item. When the
connector releases the session of a done or stopped work item, it keeps the
attempt and its journal, so the text stays published.

The connector store holds no issue labels. On each cycle the publisher reads
the labels from itsaplan and skips a private or security issue before any
connector read. If the [first step](#withdraw-a-published-issue) of the next
cycle succeeds, it removes newly labelled issues from the public story.

The publisher redacts e-mail addresses and the project's assignee IDs. One
gitleaks run then scans every turn, title and description on its own. A
matching turn keeps only its number, time and role. A matching title
becomes the issue key, and a matching description becomes empty. Each
withheld record gets one log line with its issue key and no text. A last
gitleaks run scans every object and the manifest before the first write of a
commit. A match stops that commit.

Each text and object has two scan files: its serialized form and its decoded
strings. Both start with a line that gitleaks must report. gitleaks can skip a
file, so a file without that report counts as a match.

The factory chart's itsaplan bootstrap creates the publisher's key. The
bootstrap Job creates the external agent `factory-storyboard` with no
projects, no triggers and chat off. It gives the agent the read-only team
role `Factory reviewer` in HOME, which grants only `work_items` read. It
checks that access with the agent's own key, then writes the key to Secret
`factory/factory-itsaplan-agent-factory-storyboard`, key `apiKey`. The Job
runs after each sync of Argo CD app `factory` and rotates a key that stops
working. This chart reads that Secret as `ITSAPLAN_KEY` and owns no
1Password item. The publisher refuses a key with any `work_items` right
other than read.

### Schema check

After the last scan and before the first write of each commit, the
publisher checks the bytes of each object and of the manifest against
`schema/v1/snapshot.schema.json` of its own image (HOME-2714). One misfit stops
that commit before its first write, and the story of the last commit stays.
The cycle can write its private state before the check. The check changes no
object. `public_schema.py` gives the verdict of the reader,
`schema/validate.ts`, and `check_cases.json` holds both to the places where
Python and JavaScript differ.

The error gives the kinds, the counts and the schema path of the first broken
rule. It has no name and no value of an object. The check does not test that a
reference names an object of the right issue, and it does not read the objects
that the bucket already has. A site with an older build can still refuse a new
field.

For a new field, change the schema and `schema/types.ts` in the same pull
request as the publisher. For a new schema keyword, change `schema/validate.ts`
and `public_schema.py` too: the cycle fails at its start on a keyword or a
pattern that the check does not permit.

### Rollout order

In the factory chart, an init container of `factory-github-receiver` applies
the migrations of `factory_connector`. A PostSync Job of the same chart writes
the publisher's key. The storyboard chart has its own Argo CD Application. After
a merge, CI advances both pins, and the two Applications sync
independently:

```mermaid
flowchart LR
  M[Merge] --> C["Init container applies 20261121125100_storyboard_artifact_prose"]
  M --> B["PostSync bootstrap writes the key Secret"]
  M --> S["Storyboard CronJob uses the new image"]
  C --> R[storyboard_prose_messages ready]
  S -->|key or view absent| N["Cycle fails and publishes no new data"]
  S -->|key and view present| P[Cycle publishes]
  R --> P
  B --> P
```

The publisher reads the views in schema `public` of `factory_connector`. A
second database needs its own connection. A cycle that finds
nothing to read fails and publishes no new data. The last story stays, without
the issues that the [first step](#withdraw-a-published-issue) of a cycle takes
out:

| Error | Cause |
| --- | --- |
| `ITSAPLAN_KEY is empty` | The cycle started before the bootstrap wrote the key. The chart marks the key reference `optional`, so the pod starts without it. |
| A database error that names a view or a column | The cycle started before a migration applied, or the view is gone. To publish without `storyboard_run_usage`, set `PUBLISH_USAGE_STATS` to `"false"`. The other four views have no such switch: the cycle reads `storyboard_reviews` and `storyboard_pull_requests` also with `PUBLISH_REVIEW_DETAIL` off. For them, apply the migration or lower the chart pin. |
| `the board has no issue of project HOME` | itsaplan gives an empty board, issues of other projects only, or archived issues only. |
| `storyboard_delivery has no row of project HOME` | The view is empty, or it holds rows of other projects only. Repair the source, or lower the chart pin. |
| A name that starts with `GITHUB_`, `STATE_` or `T3_USAGE_` and the words `is not set` | A setting of the [GitHub source](#github-pull-requests) or of the [T3 usage](#t3-usage) is missing. A name of a private bucket or of its key is also missing until `garage-init` fills the Secret, which it does each ten minutes. |
| `the store of the GitHub state` | The private bucket does not answer. Repair the bucket or its key. To publish without GitHub until then, set `githubSource.enabled: false` in `chart/values.yaml`. |
| `T3_USAGE_SINCE is not a date` | The setting of the [T3 usage](#t3-usage) is missing or wrong. |
| `the store of the T3 usage` | The private bucket does not answer. Repair the bucket or its key. To publish without the T3 usage until then, set `t3Usage.enabled: false`. |
| `the T3 usage t3-usage.json is not valid` | The uploaded object is damaged. Upload again, which replaces it. |
| `the GitHub state github-pulls.json is not valid` | The state object is damaged. Delete `github-pulls.json` from the private bucket, and the fill starts again. To publish without GitHub, set `githubSource.enabled: false`. |
| `objects do not fit the public schema` | The publisher made an object that breaks the [schema](#schema-check), at the rule that the error names. After a new release, turn off the flag of the new field in `chart/values.yaml`, or lower the chart pin to a version without the fault. A lower chart with the same check refuses the same object. When new source data causes the misfit, a lower pin does not help: repair the publisher or the schema. |
| `the check cannot read the public schema` | The schema file in the image is absent or damaged, it lacks a kind of document, or it has a keyword or a pattern that `public_schema.py` does not permit. The error names the fault. Lower the chart pin. |
| `the withdrawal step failed` and the class of an error | Check the current manifest. If cleanup failed after the manifest write, the withdrawal already took effect. The rest of the cycle still runs. If it fails too, repair that fault first. |

The first cycle after the fault publishes again. The alert
`CronJobNotSucceeding` fires if no cycle succeeds within two hours of the
scheduled run.

An issue leaves the story when it gets a label that the publish rule
withholds. It also leaves when it is archived, deleted or in another project,
while another issue of the board is not archived. Each works also for the last
issue that has a delivery row, and the
cycle then publishes a story without an issue of the connector. The archive of
every issue of the board takes nothing out: the cycle fails, and the last story
stays. To withdraw an issue, use a label
([steps](#withdraw-a-published-issue)).

An issue that only GitHub has also leaves the story when no pull request counts
for it any more ([rules](#which-pull-request-counts)), when
`githubSource.enabled` goes off, and from the start of a new fill until that
fill ends.

To roll back the publisher, lower `targetRevision` in
`deploy/application.yaml` to an earlier pin whose publisher works with the
current connector views. Do not go below chart 0.19.34. A publisher below
that chart deletes an object in the cycle that drops it when that object was
written at least 24 hours ago. The current publisher writes an unchanged
object once, so most live objects are that old.

Before the pin goes down to a chart whose publisher is older than HOME-2717,
one cycle of the current publisher must complete, and no other cycle may start
after it. A cycle that stopped can leave the mark of a drop on a live payload,
and only the current publisher clears it. The operator does these steps:

1. Do steps 1 to 3 of the write by hand below.
2. Go to step 5 if the newest Job of the CronJob shows Complete, that Job wrote
   the `generatedAt` of the manifest, no person put a manifest back, and no
   publisher older than HOME-2717 ran since that change went live.
3. Read the manifest. If it is absent, or is not a JSON object whose `story`
   is an object key, do not lower the pin: set `suspend` to `false`, wait
   until one cycle completes, and start again at step 1. Otherwise read the
   metadata of each object that the manifest names.
4. Put each object that has `dropped` again, with the same body, the content
   type `application/json` and no metadata.
5. Lower the pin, and wait until Argo CD shows the new revision as Synced.
6. Set `suspend` to `false`.

Never start a Job, and never write an object or a manifest to the bucket,
while a cycle can run. This rule holds at all times. The operator does each
write by hand in this order:

1. Suspend the CronJob:
   `kubectl -n factory patch cronjob factory-storyboard -p '{"spec":{"suspend":true}}'`.
2. Wait until `kubectl -n factory get jobs` shows no active Job of the
   publisher.
3. Read `spec.suspend` again. The chart does not set it. If it is not `true`,
   go back to step 1.
4. Do the write. For a Job, use
   `kubectl -n factory create job --from=cronjob/factory-storyboard factory-storyboard-manual`
   and wait until it ends.
5. Set `suspend` to `false`.

Put an older manifest back only as a last resort. The first cycle after it
takes that manifest as the last one. A payload that only the newer manifest
held can then go early, because no cycle dropped it.

After publisher rollout, run the [rollout verifier](./verify-rollout.mjs) with
Node 22.18 or later:
`node projects/factory-storyboard/verify-rollout.mjs --mirror-only`.
It checks the mirror at `factory-data.jomcgi.dev`. A pass means that the
manifest is valid and its `generatedAt` is between zero and 25 hours old.
This gives the daily publisher and mirror one hour to finish. A pass also
means that every referenced object
matches the SHA-256 digest in its path, matches the schema and belongs to its
manifest entry.

Once the first complete mirror is available, set
`httpsManifests.factory.enabled` in the site's sources.json to true and deploy
the preview site. This also activates its browser requirement. Run
`node projects/factory-storyboard/verify-rollout.mjs` to repeat the mirror
checks and check the copies at `next.jomcgi.dev` and `jomcgi.dev`. An older
site copy can pass because the verifier checks age only on the mirror. The
sites copy the mirror every 30 minutes.

The verifier prints the number of points in each series of the story, so it
shows which staged series are live. It fails when a token series is in the story
with no point. While `PUBLISH_USAGE_STATS` is on, a story in which no published
issue has a measured coder run also fails. The verifier uses the schema of your
checkout. An older site build can still reject the snapshot, so also open the
page.

### Withdraw a published issue

The publisher checks the last manifest against the live board before it reads
the other sources ([flow](ARCHITECTURE.md#withdrawal)). If the rule now
withholds a listed issue, the step removes it and its sessions. The withdrawal
can take effect even if the rest of the cycle fails.

During withdrawal, the step also removes an issue if a
[pull request](#github-pull-requests) it shows names a withheld issue.
Without GitHub facts, it removes every issue that shows a pull request.
Both rules exempt an issue only if the merge time chart lists it and the
timeline and review chart confirm every pull request as merged.

If all listed issues still qualify, the step reads only the manifest from the
bucket. The next full publication checks pull requests for withheld keys
outside the manifest.

The reduced story keeps the previous `generatedAt` and the remaining numbers.
The step drops points from totals if their labels name an issue, a pull
request or a withdrawn session. It replaces generated prose with the fixed
headline. Check the text of retained issues separately for references.

1. Record the affected issue key, its session IDs and the old object paths
   from the mirror, preview and production manifests. Include previous
   versions that carry the withdrawn text. Keep this inventory private.
2. Add the label `private` to the issue in itsaplan. For a security issue,
   add `security` instead. Wait for the next publisher Job. On success, the withdrawal
   step logs a count such as `withdrew 1 issues and 2 sessions`. Check the
   manifest after either the count or a failure warning.
3. Fetch `https://factory-data.jomcgi.dev/manifest.json`. Record its
   `generatedAt`. Check that the issue key and its session IDs have
   disappeared from the indexes and from the story. Check all current
   references against the inventory. If full publication fails before the
   manifest write, the old `generatedAt` stays. If it fails after the write,
   the new `generatedAt` stays. Verify removal by the missing references.
   If the issue stays, use the [table of errors](#rollout-order).
   The [rollout verifier](./verify-rollout.mjs) can fail when the mirror is
   over 25 hours old or a token series is empty. Neither failure tells
   you whether the issue left. Continue the content checks on both sites.
4. After the mirror check, sync each site that served the affected snapshot.
   The Argo CD Applications are `jomcgi-site-dev` for preview and
   `jomcgi-site-prod` for production. Wait for each deployment and its site
   checks to succeed. Repeat the content and reference checks on
   `https://next.jomcgi.dev/data/factory/manifest.json` and
   `https://jomcgi.dev/data/factory/manifest.json`. Each `generatedAt` must be
   at least the mirror timestamp from step 3. Both stories can have the same
   time, so check for the absent key on each site. Run
   `node projects/factory-storyboard/verify-rollout.mjs` to check the objects.
   If age or an empty token series stops the check, repeat it after the next
   full publication.
5. Check the old keys separately. The publisher normally expires unreachable
   Garage objects in two passes. The commit that drops a payload marks it before
   it writes the manifest. A later commit deletes the payload when the mark is
   24 hours old, so nothing expires while no cycle commits. If the last
   manifest is absent or damaged, the next cycle deletes nothing. It marks every
   object that it does not publish, so an expiry can take one more day. This covers the [library writer
   retention of 990 seconds](../shared/helm/factory-library/README.md#buckets-and-public-mirrors)
   after the first manifest that drops it, also when a cycle stops at any
   write, and after an outage. The next
   mirror sync removes them from R2. For an urgent takedown, have the bucket
   operator remove the affected, unreferenced Garage keys with the steps for a
   write by hand ([rollout order](#rollout-order)): suspend, wait, check,
   remove, resume. Confirm the deletions reach R2. Use authenticated listings
   of both buckets. Preserve objects still referenced by a current snapshot and
   resolve any remaining reference before deletion.
6. After origin removal and site redeployment, have the Cloudflare zone
   operator purge the exact old object URLs and manifest URLs on all three hosts.
   The mirror gives immutable objects a one-year cache lifetime. Check each
   original URL with an ordinary GET from outside the cluster. Expect HTTP
   404 or 410 for withdrawn objects at both `/objects/…` on the mirror and
   `/data/factory/objects/…` on preview and production. Repeat the manifest
   checks after the purge. If a deployment-specific Worker URL still serves an old copy,
   disable access to that deployment and verify its URL too. Keep that
   revision out of rollback while it contains withdrawn data. Copies already downloaded by readers can persist.

### Rollback of the database read access

To stop the storyboard reading the connector database, set `login: false`
for `factory_storyboard` in
`projects/factory/db/resources/cluster.yaml`. CloudNativePG
applies managed-role changes. Then end any open sessions, which keep
their access, and check that none remain:

```sh
KUBECONFIG=~/.kube/factory.yaml kubectl -n factory-db exec factory-db-1 -c postgres -- \
  psql -At -c "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'factory_storyboard'"
KUBECONFIG=~/.kube/factory.yaml kubectl -n factory-db exec factory-db-1 -c postgres -- \
  psql -At -c "SELECT count(*) FROM pg_stat_activity WHERE usename = 'factory_storyboard'"
```

The second command must print 0. Use the primary's pod name if
`factory-db-1` is not the primary. The `storyboard_delivery` and
`storyboard_prose_messages` views and their grants stay, so a later redeploy works
without a new migration. Until the HOME-518 follow-up, the chart 0.1.10
views and their grants also stay. To remove the grants as well, add a forward
migration that revokes them.

## Delivery metrics

Deploy frequency counts public factory PRs merged in the seven days preceding
publication and divides by seven, including idle days. Change failure rate is
the percentage of those merges with a connector-recorded revert on main within
168 hours. Recent merges can still acquire a revert. Time to restore is the
median elapsed hours from original merge to revert merge among those failures.
An empty cohort shows “no data”, including restore time when no revert was
observed. Issue-to-merge lead time measures time from issue creation to merge
across public shipped issues.

### Token usage

`PUBLISH_USAGE_STATS` adds token metrics to the story (HOME-1941). The chart
turns it on. The metrics cover the coder runs in the view
`storyboard_run_usage`. That view has no reviewer runs. It also has no
Factory v2 runs (HOME-2498), so the runs end with the v1 connector, which
was removed on 2026-12-15. From that day on, the [T3 usage](#t3-usage) of a
workstation adds to two of the charts. A run uses its input tokens plus its
output tokens, and the input already includes the cached tokens
([token accounting](../factory/token-usage.md)).

A run is measured when it is closed and has all three counts. An unmeasured
run adds nothing to a total or a rate, so a missing count never reads as zero.
The counts of a run cover the calls that reported their usage. A call that
ended without a report is not in them, and the view does not show such a call.

| Story field | Value |
| --- | --- |
| `charts.tokensPerShippedIssue` | Tokens over all runs of a merged issue. The issue has no point while one of its runs is open or unmeasured, or when it has no run. |
| `charts.weeklyCacheHitRate` | Cached input as a percentage of the input of the measured runs that closed in that UTC week, together with the T3 usage of that week. A week without input has no point. |
| `charts.tokensByModel` | Tokens of the measured runs and of the T3 usage by model ID. Usage without a plain model ID counts under "Not recorded". |
| `stats.usageMeasuredRuns` and `stats.usageUnmeasuredRuns` | Closed runs with and without all three counts. |
| `stats.usageUnmeasuredIssues` | Merged issues without a point in `tokensPerShippedIssue`. |
| `stats.t3Tokens` | Tokens of the T3 usage. The stat is absent while no upload has a day that counts. |

The story has no run ID, cohort arm, prompt, response or call record.

The site rejects a story with an unknown field or unit, so an older site shows
no story at all. `jomcgi.dev` accepts the token metrics and the `issues` index
since site chart 0.275.13. The [rollout verifier](./verify-rollout.mjs) must
list the three token series for each host.

Before you roll `jomcgi.dev` back below that chart, set `PUBLISH_USAGE_STATS`
and `PUBLISH_ISSUE_INDEX` to `"false"` in `chart/values.yaml`. Then wait until
the verifier lists no token series for `jomcgi.dev`.

## T3 usage

The story also counts the tokens of all T3 Code sessions on the operator's
workstation, for any project
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2748#comment-38856)).
An operator uploads them by hand:

```mermaid
flowchart LR
  subgraph W[Workstation]
    C["T3 usage cache: paths, hosts, costs"] --> U["upload_t3_usage.py keeps days, models, counts"]
  end
  U -->|kubectl port-forward| I["storyboard-usage-ingest-0 checks each field"]
  I -->|"t3-usage.json, key can only write"| S[(Private bucket storyboard-t3-usage)]
  S -->|"checked again, key can only read"| P[Publisher]
  P -->|"sums by week and by model, newest day"| T[Public story]
```

1. In T3, open Usage without a model filter, for a period that starts on or
   before 2026-12-15. T3 then saves its summary.
2. Examine the document:
   `python3 projects/factory-storyboard/upload_t3_usage.py --dry-run`. It has
   only a day, a model name, three token counts and a number of sessions for each
   bucket.
3. Run the command again without `--dry-run`. It uses the
   [node session](../home-cluster/README.md) and closes the port-forward at
   the end.
4. The next cycle publishes the new sums in the two charts and in
   `stats.t3Tokens`. While an upload has a day that counts, the notice names the
   T3 usage and its newest day.

Only the names in `PUBLIC_T3_MODELS` of `t3_usage_source.py` can become public.
The command counts each other model under "Not recorded", and the pod refuses a
document with another name. To publish a new model, add its name to that list.

`--input` names another copy of the cache. The cache has three parts of the
input that do not overlap:

| Count in the upload | Counts in T3 |
| --- | --- |
| `input_tokens` | `uncachedInputTokens` + `cachedInputTokens` + `cacheCreationTokens` |
| `cached_input_tokens` | `cachedInputTokens` |
| `output_tokens` | `outputTokens`, which already includes `reasoningTokens` |
| `sessions` | `sessions`. A session with two days or two models counts in each bucket, so a sum of them is too high. It stays private. |

- An upload replaces the last one. So the command refuses a summary that does
  not hold the day `--since`, which has the same default as `t3Usage.since` in
  `chart/values.yaml`. It uploads no earlier day. It also refuses to upload no
  usage, except with `--allow-empty`, which removes the last upload. The longest period of T3 is 90 days. Thus from the
  middle of March 2027 both days must move, and the days before them leave the
  story.
- A day is a day in the time zone of the workstation. A run of the connector
  counts in its UTC week.
- The T3 usage has no issue and no run. It changes no count of runs and no
  point of `tokensPerShippedIssue`.
- Before the first upload the story is the same as without this source. A
  damaged object fails the cycle ([errors](#rollout-order)).
- The pod answers two requests at a time and refuses each other one with 503.
  A request that does not arrive in 15 seconds gets 408.

To take the T3 usage out of the story, set `t3Usage.enabled: false` in
`chart/values.yaml`. The change also removes the pod. The object stays in the
private bucket until an operator deletes it. An older object of the public
bucket expires as in [withdraw a published issue](#withdraw-a-published-issue).

## GitHub pull requests

The publisher also reads the pull requests that GitHub shows to everyone, and
the story counts each public issue that one of them closes, whoever built it
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2498#comment-38445)).
`githubSource.enabled` in `chart/values.yaml` is the switch. It adds the
settings below, the private bucket and the egress rule to `api.github.com`. With
the switch off, the publisher sends no request to GitHub, and the story has the
work of the connector only.

```mermaid
flowchart LR
  G[api.github.com] -->|"title, times, author, keys"| R[Reader, once per daily run]
  R <--> S[(Private bucket storyboard-state)]
  S -->|complete| J{Is each key that it names public now?}
  B[Live labels of the board] --> J
  J -->|yes| T[Story]
  J -->|no| N[Gives nothing to any issue]
```

| Setting | Value |
| --- | --- |
| `GITHUB_SOURCE` | `"true"`. Any other value turns the source off. |
| `GITHUB_REPOSITORY` | The repository, as `owner/name`. |
| `GITHUB_AUTHORS` | The logins whose pull requests count, with commas: the owner and the factory bot. |
| `GITHUB_SINCE` | The start of the source, 1 December 2026. It is the date of the first merge that counts and of the oldest change that the first fill reads. |
| `STATE_BUCKET` and `STATE_AWS_*` | The private bucket and its key. The generated narrative uses the same bucket. |

### Which pull request counts

A pull request counts only when all of these are true:

- its base branch is `main`, and its branch is in the same repository, not in a
  fork;
- its author is in `GITHUB_AUTHORS`;
- it is open, or it merged on `GITHUB_SINCE` or later;
- its title or its text has a line such as `Closes HOME-1` outside a code block.
  The grammar is the one of `ClosingKeys` in
  `projects/factory/v2/worker/schedules/session_merge.go`.

A pull request that merged before the start of the source gives no fact, also
when it changes later. An open pull request can be older, if it changed after
the start.

The reader sees the title and the text only. A closing line that is only in a
commit message does not count, and a `Refs` line closes nothing.

An issue that one source withholds is absent from the story, whatever another
source holds. So a pull request that names a withheld issue, an archived issue
or a key that the board does not have gives nothing to any issue. A key counts
as named in any place of the title or the text. The check runs on the live
labels of each cycle.

### What a reader sees

| Issue | In the story |
| --- | --- |
| The connector merged it | The connector's record. GitHub changes nothing. |
| The connector has it without a merge | The connector's title, text and events. A merged pull request makes it Shipped. For an issue that is still open, an open pull request makes it In review, or Working when each one is a draft. Without one it is Stopped, because factory v1 does no work. |
| Only GitHub has it | The title of the first pull request that merged, else of the newest open one, an empty description, and the times of its pull requests. No text and no time of the tracker. |

The merged and the open issues of GitHub count in the totals, the lists, the
burn-up and the issues shipped per week. An issue counts in the week of its
first merge, and `mergedAt` of the index is the same merge. The burn-up counts
an issue that only GitHub has from the day its first pull request opened, and
that day can be before `GITHUB_SINCE`. The issue-to-merge time, the review
rounds, the first-pass rate, the change failure rate, the time to restore and
the token metrics count only the connector's issues, because GitHub alone does
not have their facts.

### State and faults

The facts are in the object `github-pulls.json` of the private bucket. It holds
the number, the title, the times, the author and the issue keys of each pull
request, and never its text. A read sends at most ten requests and goes on
where the last one stopped. Until the fill reaches `GITHUB_SINCE`, the story has
no fact of GitHub.

A page of 50 pull requests with the longest texts fits in the size limit of one
answer. A read of the fill starts one page early, with the last page of the
read before. So it also gets up to one page of pull requests that left the list
between two reads. It does not get more of them, and a read that got one page
only starts at the next page. The first read thus gets ten pages, and each
later one gets nine new pages. On 26 December 2026, 2,133 pull requests had a
change since 1 December. They have 43 pages, so that fill takes 47 requests in
five reads. With one read per day, the fifth read starts four days after the
first. New changes can extend the fill.

Each cycle writes one line with counts, also when no read is due. A read
happened when the number of pages is not 0, and the fill ended when `complete`
is `true`:

```text
INFO GitHub pull requests: 10 pages read, 61 in the state, complete false
```

The image has no CA certificates of the system, so the reader uses the CA file
of the `botocore` package. It checks the certificate and the host name.

The requests have no credential. GitHub allows 60 such requests each hour for
one address, and other callers of the cluster can share that address. When
GitHub refuses or does not answer, the cycle logs one warning, keeps the facts
that it has and waits as long as GitHub asks. The warning names the kind of the
fault, a number and the class of the error, and no part of the answer:

| Warning | Fault |
| --- | --- |
| `HTTP status 403 (HTTPError)` | GitHub refused the request. |
| `size limit of 33554432 bytes` | The answer is too large. |
| `time limit of 15 seconds (TimeoutError)` | The connection gave no data in this time. |
| `time limit of 60 seconds` | The read took too long. |
| `TLS error 20 (SSLCertVerificationError)` | The connection has no trusted certificate. |
| `connection error 111 (ConnectionRefusedError)` | There is no connection, or it stopped. The number 0 means that the error has none. |
| `wrong form in 512 bytes (KeyError)` | The answer is not a list of pull requests. |

A fault of the private bucket or a damaged state fails the cycle
([errors](#rollout-order)). When an operator deletes the state
object, the story has no fact of GitHub until the next fill ends. A change of
the settings also starts the fill again.

## Generated narrative

With `narrative.enabled` on, the publisher sends the tool-free kagent agent a JSON
object containing public statistics, project summaries and up to twenty recent
shipments and twenty active issues. The publisher posts these facts to the factory connector. Kubernetes TokenReview
checks the dedicated audience and the publisher service account. The connector
quotes the facts in a new SendMessage to the storyboard Agent, which uses the
broker model relay. Deploy the updated connector before enabling generation.
The scheduled writer records the input digest and attempt time in
`narrative-attempt.json` in the private Garage bucket `storyboard-state` before dispatch.
The GitHub source uses the same bucket, and the chart declares the claim while
one of the two is on. The publisher needs the
claim credential before its first generated story. Each attempt
requires changed facts and at least one hour since the previous attempt.
The writer secret-scans candidate prose before accepting it. A valid answer supplies the headline and paragraphs for the story
and each project. The headline limit is 120 characters. Each section allows
one to four paragraphs of up to 400 characters. Numbers require known
`{{stat:key}}` references. Issue identifiers, links and markup are excluded.
If generation fails, the publisher reuses the last accepted prose from the committed
manifest. On first install and after a commit that only
[withdraws](#withdraw-a-published-issue), that is the fixed headline without
paragraphs.

Set `narrative.harnessDigest` to the published storyboard harness digest.
Its Claude Code launcher supplies an empty tool set.
Set `narrative.relayURL` to the broker Claude Code relay and `narrative.snapshotLocation` in the deployment configuration to the worker's snapshot storage location before enabling generation.

The value defaults to off. Provision storyboard-agent independently with the substrate-workers label and privileged pod security before activation. Disabling generation leaves the namespace intact. Workers require nodes labeled factory.jomcgi.dev/agents=true. Activation requires kagent, Substrate and broker
model access for the storyboard-agent namespace. Turning it off restores the
static story on the next publish. The attempt marker stays in the bucket and
old snapshot objects follow normal publisher retention.
