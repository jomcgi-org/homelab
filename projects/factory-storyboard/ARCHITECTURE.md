# Factory storyboard

The storyboard publishes versioned, sanitized snapshots daily at 05:17 UTC via
Garage and R2 to `https://jomcgi.dev/factory`. Only the publisher reads private
factory APIs. This package defines the wire contract, the publisher and
synthetic test fixtures ([HOME-68](https://factory-plan.jomcgi.dev/factory/issue/HOME-68)).
The Astryx reader is part of the
[`jomcgi.dev` site](../jomcgi-site/README.md#factory-preview-home-224), under `/factory` (HOME-224).

**Why.** The contract replaces the monolith's publication payloads. A mutable
manifest points to immutable objects so a publication identifies its current
records, readers can reuse unchanged objects, and an unavailable transcript
does not make a goal unreadable. Hashes establish byte identity, not publisher
authenticity. The publisher and the site's snapshot deploy own the publication
and origin boundaries (HOME-213).

The JSON Schema is the wire contract. The TypeScript types describe the same
records. Readers must validate objects, verify hashes and construct links
only from typed IDs. A withheld turn's schema excludes every content field.
Narrative numbers come from the current story stats. Snapshot text must never
become HTML, Markdown, CSS or a URL.

The independent schema test validates the fixtures with draft-07 JSON Schema,
checks their hashes and cross-links, and exercises rejected inputs. The
[README](README.md) describes fixture updates and the live publishing contract.

| Component | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- |
| schema | Defines the versioned public documents shared with the site. | Public snapshot documents | None |
| publishrule | Holds the publish rule (projects and withheld labels) that the publisher and the connector both read (HOME-1163). | None | None |

The publisher joins the configured itsaplan project to connector delivery
records and publishes session text by default. Joe chose this on 2026-11-19
in place of per-message owner approval
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-414#comment-5459)).

```mermaid
flowchart LR
  I["itsaplan (HOME issues and labels)"] -->|read-only key| P[Publisher]
  V["storyboard_prose_messages view (HOME, completed, binding agent)"] -->|read-only login| P
  C["storyboard_pull_requests and storyboard_reviews views (HOME)"] -->|read-only login| P
  U["storyboard_run_usage view (HOME, coder runs)"] -->|read-only login| P
  A["factory-artifacts (standard experiments)"] -->|projected token| P
  H["api.github.com (pull requests)"] -->|no credential| P
  P <-->|facts of the pull requests| T[(Garage storyboard-state, private)]
  W["Workstation (T3 token counts)"] -->|node session port-forward| N[storyboard-usage-ingest-0]
  N -->|write-only key| Y[(Garage storyboard-t3-usage, private)]
  Y -->|read-only key| P
  P -->|redact, gitleaks| G[(Garage factory-public)]
  G -->|mirror| R[(R2 factory-data.jomcgi.dev)]
```

A connector store view returns the text of assistant messages in completed
kagent tasks from the connector's task journal. The view fixes project HOME
and admits only tasks that the HOME binding's own agent ran, so another
project's transcripts and the security agent's sessions never cross this
boundary. The publisher reads the board's live labels and skips each issue
that the publish rule in `publishrule/rule.json` withholds: a project outside
the rule, or a private or security label. The connector applies the same
file to record a withheld flag per issue for factory-db row security
(HOME-1163). A security finding re-filed from INTSEC into another project
carries the `security` label, as HOME-1142 and HOME-1143 do, so it stays
withheld until someone removes the label. It withholds each turn that the secret scan
matches. The publisher has no network path to the kagent controller, whose
trusted-proxy listener accepts unverified bearer tokens.

Two more HOME views give each PR's title and opening time and the trusted
reviewer check's verdict on each head (HOME-965). The connector records them
from its PR polls, so the publisher reads no review from GitHub. Each verdict is a
`review` event. Its round is the view's `review_round`: the connector's
review rounds before the verdict, plus 1 (HOME-1074). A rebase head or a
human-gate hold keeps the round before it, as `review_rounds` does.
`PUBLISH_REVIEW_DETAIL: "true"` is live and publishes PR titles and review
findings after the same redaction and secret scan as issue text; a matched
text keeps only the event header. Before the first write of a commit, the
publisher also checks each object against the public schema, and one misfit
stops that commit (HOME-2714). Each run, the publisher writes the
new immutable objects to Garage, marks the objects that it drops, and then
commits the manifest. The mirror copies them to
R2 for `https://jomcgi.dev/factory`, and the site checks each hash before it
copies an object into its deployment.

One more HOME view, `public.storyboard_run_usage`, exposes per-run token usage
(`input_tokens`, `cached_input_tokens`, `output_tokens`), origin, model, arm
and timestamps for non-withheld HOME issues. The view joins
`factory_private.issue_withheld` directly and excludes withheld, unrecorded and
non-HOME issues. Unmeasured token counts stay `NULL`; prompts, errors and
session secrets stay off the view.

The publisher reads the `public` views of `factory_connector` on one connection
and in one transaction. `connector_source.check_views` checks each
view and each column before the first read. When one is missing, the cycle fails
and publishes no new data. The usage view counts only while
`PUBLISH_USAGE_STATS` is on. A second database needs its own connection.

A second source, `github_source.py`, reads the pull requests that GitHub shows
to everyone (HOME-2722). It uses no credential and follows no redirect. It
checks the certificate of GitHub with the CA file of `botocore`, because the
image has none. It treats each field of an answer as untrusted. It admits only
pull requests of the listed authors from branches of the same repository, so no
fork can put a title into the story. Its facts stay in a private bucket, and
the text of a pull request is never kept. The publisher applies the publish rule
to the live labels before it uses a fact: an issue that one source withholds is
absent from the story, whatever another source holds. A pull request that names
such an issue gives nothing to any issue. GitHub's facts change only the counts
and the lists. The [README](README.md#github-pull-requests) has the rules, the
state and the faults.

## Experiment Explorer

The publisher writes [experiments.json](schema/v1/experiments.schema.json)
to Garage bucket `factory-experiments`, and `factory-public` mirrors that key
to R2 root (`https://factory-data.jomcgi.dev/experiments.json`) via
`public.copyKeys` with `Cache-Control: public, max-age=60`. The manifest and
story keep their existing schema. The publisher commits the snapshot first.
The experiment write has no effect on the retention of objects in the manifest.

The CronJob reads `EXPERIMENTS_API_URL` with a projected token for
`factory-artifacts`. Only the standard service lists experiment IDs and serves
`contract.yaml`, `log.jsonl` and `outcome.json` on the storyboard routes.
The ID pattern excludes the replay holdout. The reader cannot fetch bundles,
patches or traces. The publisher checks the ID and contract against the live
public HOME issues and rejects any case-insensitive `INTSEC` key reference. It
redacts text and scans each run with gitleaks. It checks the schema and scans
the final document before the write. Withdrawal can only drop runs and keeps
the previous timestamp.

The controller writes one immutable outcome at the end of the workflow.
Across continuations, it counts kept trials and sums the spend in the log.
On upgrade, the incremental story cursor stays moving while a separate
`experimentPass` scans GitHub from the configured start date using remaining
request budget per cycle. Experiment publication waits for that backfill pass
to finish. An exact `factory/exp-<lowercase ID>` branch identifies a PR,
including one closed without a merge. Every HOME key it names must be public.

For a ledger without an outcome, the publisher uses the first measured
baseline and the best kept trial. Without a kept trial the baseline stays.
It derives the contract path from the target and evaluator. The PR creation
time approximates the finish. A run without a matching PR gets `no_pr`.
The log cannot distinguish a run in progress from a historical run. Each
cycle reads the ledger again. Missing times and measurements stay absent,
and the stop reason stays `unknown` until the controller supplies it.

## Source availability

A cycle also fails when a source is empty: a board with no issue, or a delivery
view with no row of the project. When the view has rows and each one belongs to
an issue that is withdrawn, the cycle publishes the story without them. The
[README](README.md#rollout-order) lists the errors.

`usage_stats.py` turns these rows into tokens per merged issue, a weekly cache
hit rate and tokens by model (HOME-1941). It reads only issues that pass the
publish rule. The run ID, origin and arm stay private. A run that lacks a
count joins no total, and the story counts such runs and their issues.
`PUBLISH_USAGE_STATS: "true"` is live.
The [README](README.md#token-usage) defines each field and the rollout order.

The T3 usage of the operator's workstation joins two of these charts
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2748#comment-38856)).
The upload command keeps only days, model names and counts, so paths, titles, host
names and costs stay on the workstation. `t3_usage_source.py` holds the contract.
The ingest pod and the publisher both apply it, and it admits no unknown field,
no free text and no model outside a fixed list. The pod listens on its loopback,
has no Service and no ingress rule, and reaches only Garage. Its one credential
is a key that writes the bucket `storyboard-t3-usage` and cannot read it. The
publisher has a key of its own that only reads it. Kubernetes RBAC lets only the node session forward a port to it
(`projects/home-cluster/platform/kube-access/resources/sessions.yaml`). The
story gets sums by week and by model, and the newest day. The
[README](README.md#t3-usage) has the steps and the mapping of the counts.

## Withdrawal

The first step of each cycle only withdraws ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2761#comment-39198)). It uses the function
that gives the usual cycle its allowed issues, on a board read of its own:

```mermaid
flowchart TD
  S[Cycle starts] --> B{"Does the publish rule allow each issue in the last manifest?"}
  B -->|yes: no write| C[Read the sources and build the new story]
  B -->|no| W["Commit the last story without these issues"]
  B -->|read fault| L[Log the error class]
  W -->|fault before or after commit| L
  L --> C
  W -->|success| C
  C -->|good| P["Commit the new story with new numbers"]
  C -->|fault| F["The Job fails, and the last commit stays"]
```

`withdrawal.py` checks the manifest against the public schema. If the rule
allows every listed issue, the step reads no other object. The next good cycle
checks pull requests for withheld keys outside the manifest.

When a listed issue leaves, the step checks each object against its manifest
key. It also reads IDs inside misfiled objects and departing timelines.
Only the owner of a session can keep its timeline events.

The step has no credential or network path of its own. It reads the private
GitHub state without writing it. An issue leaves if a pull request it shows
names a withheld issue. Without GitHub facts, each issue with a pull request
leaves. For an exemption, `issueToMergeHours` and `reviewRounds` must pair
each charted issue with one pull request in the same order, without
duplicates, and the step must read each charted issue.
The exemption also requires the step to read every issue and session in
the manifest, verify each object's kind and match each issue and
session to its key. Each session must name a readable issue.
Each pull request it shows must have a `reviewRounds` point and both review
and merge events on that issue. No other issue can share the pull request.

The step drops points from totals if their labels name an issue, a pull
request or a withdrawn session. It keeps the other numbers and replaces
generated prose with the fixed headline. An issue key or withdrawn session ID
in the remaining story or goal metadata stops the step. For each non-exempt
issue with a pull request, the step checks published issue and pull request
titles for withheld keys. It skips other free text in retained issues.

A guard checks the reduced objects and the serialized manifest before any
write. The usual scan and schema checks apply. Only changed objects need new
hashes. Withdrawal keeps the manifest version and exact `generatedAt`.
Full publication writes a new `generatedAt`. Both use the current time for
cleanup. If cleanup fails, the manifest that the publisher just wrote stays.
The [runbook](README.md#withdraw-a-published-issue) checks removal separately
from the age of the mirror and the presence of token data.
