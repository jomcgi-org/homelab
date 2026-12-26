# 06. The source of the public Factory story

The public story at `jomcgi.dev/factory` reads the delivery of factory v1.
v1 stopped on 13 December 2026, so the data of the story ends on 12
December. This file has the design of a source that makes the story current
again, and its pull requests P01 to P18. S36 of
[phase 3](05-phase-3-pull-requests.md) refers to it. The tracker issue is
HOME-2498.

A research pass wrote the design on 2026-12-25 from `origin/main` at
`f9ea56e0bf`. It read code and git history. It read no live system and ran
no build. The delivery owner checked the count on GitHub, added Joe's
answer of 2026-12-26, and moved the session work into the publisher (section
7, "The order after the decision"). "(inferred)" marks a conclusion. Each other statement
has a file and a line of that commit.

Short names for paths:

| Name | Path |
| --- | --- |
| `SB/` | `projects/factory-storyboard/` |
| `V1M/` | `projects/factory/connector/migrations/` |
| `V2/` | `projects/factory/v2/` |
| `V2M/` | `projects/factory/v2/artifacts/migrations/` |
| `DB/` | `projects/factory/db/resources/` |

## 1. The design in one page

```mermaid
flowchart LR
  GH[GitHub: public pull requests] -->|title, times, closing line| P[Publisher]
  T[(itsaplan board)] -->|live labels| P
  H[(factory_connector: v1 views)] --> P
  P <-->|facts of the pull requests| ST[(private state bucket)]
  P -->|redact and scan| G[(factory-public)]
  subgraph later [Later: the work items of v2]
    R[Pass story-refresh] -->|facts and withheld flag| A[factory-artifacts]
    RA[review-apply] -->|verdict of a head| A
    A --> S[(factory_v2: story tables)]
    S --> W[Views for the story]
  end
  W -->|own read-only login| P
```

- An issue that a session delivered comes from facts that GitHub shows: its key, and the number, the title and the times of its pull request. The publisher reads them itself from the public API. This part needs no database, no worker and no change of the site, so it comes first (P15).
- The next five points are the design for the work items of v2. That part comes later (section 7).
- A v2 worker writes a small **projection**: one row for each issue, its PRs and its review verdicts. The publisher reads it through views.
- The publisher gets a second, separate read-only login. It gets no key and no network path to the bucket of the v2 files.
- An issue that one source withholds is absent, whatever another source holds.
- v1 stays the history. No v1 row changes its place.
- The first slice publishes the timeline: opened, PR, review and merged. The times of the turns come next, and the words of the agent need their own decision.

**The most important limit.** v2 has delivered no commit to `main` that git shows as factory work. I counted the author names on `origin/main`:

| Period | Name starts with "Factory", or is `jomcgi-factory[bot]` | "Claude" (sessions) | Distinct `HOME-N` named |
| --- | --- | --- | --- |
| 1 to 12 December | 1,005 | 722 | 680 |
| 13 December to 15 December 17:03Z | 14 | 75 | 118 |
| 15 December 17:03Z (v1 removed) to now | 0 | 876 | 222 |

A check on GitHub on 2026-12-25 agrees. Since 15 December the factory bot merged 0 pull requests, and sessions merged 600. From 1 to 12 December the bot merged 639.

So a v2 source for work items alone does not make the story current. Joe decided on 2026-12-26 that the story also counts the issues that a session delivered, with the facts that GitHub shows (section 8, question 1). P15 builds it, and section 7 has the order that follows.

## 2. What the reader needs

All reads filter on `itsaplan_project` and `issue_id`. The line numbers are those of `SB/connector_source.py` and `SB/runtime.py`.

**`storyboard_delivery`**, one row for each issue (`connector_source.py:147`)

| Column | Type | Meaning | Public field |
| --- | --- | --- | --- |
| `itsaplan_project` | text | Tracker project | Filter only |
| `issue_id` | bigint | Tracker ID | Filter only. Joins the board |
| `issue_key` | text | `HOME-N` | `issue.key`. Must equal the key of the board, or the cycle fails (`runtime.py:135`) |
| `state` | text | `active`, `blocked`, `review`, `merging`, `done`, `stopped` | `issue.state`, by the map at `runtime.py:31-38`. The board can close an open state (`:159-171`) |
| `review_rounds` | integer | Coding rounds that a review asked for | `charts.reviewRounds` (value + 1), `stats.reviewRounds`, `stats.firstPass`, `charts.firstPassReviewRate` (`SB/delivery_stats.py:35-40`) |
| `pr_number` | integer | Current PR | The `merged` event, and the label "PR #n" of the chart |
| `merged_at` | time | Merge | The `merged` event, `shippedPerWeek`, `issueToMergeHours`, `burnUp`, `recentlyShipped`, `stats.shipped`, `stats.sevenDayMerges` |
| `reverted_at` | time or NULL | Revert of the merge | `stats.changeFailureRate`, `stats.restoreHours`. The first exists only when each merge row of the week has the column (`delivery_stats.py:30, 51`) |

**`storyboard_prose_messages`**, one row for each message (`:171-174`)

| Column | Type | Meaning | Public field |
| --- | --- | --- | --- |
| `session_id` | text | Session | `session.id`, as a SHA-256 (`runtime.py:197`) |
| `task_id`, `journal_attempt`, `first_event` | text, integer, bigint | Order of the messages | None. Order only |
| `finished_at` | time | End of the task | `turn.at` and the `session` event |
| `text` | text | Words of the agent | `turn.text`, after redaction and the secret scan |

The title of a session is the title of its issue (`runtime.py:198-201`). So v2 needs no session title.

**`storyboard_pull_requests`** (`:192`)

| Column | Type | Meaning | Public field |
| --- | --- | --- | --- |
| `pr_number` | integer | PR | `pullRequest` event, `issue.pullRequests[].number` |
| `title` | text | Title on GitHub | `issue.pullRequests[].title`, after the scan |
| `opened_at` | time or NULL | Opening | Time of the event. NULL gives no event (`runtime.py:225`) |

**`storyboard_reviews`** (`:213-217`)

| Column | Type | Meaning | Public field |
| --- | --- | --- | --- |
| `pr_number` | integer | PR | `review.prNumber` |
| `head_sha` | text | Reviewed head | Order only |
| `conclusion` | text | `success` or `failure` | `review.outcome` |
| `title`, `summary` | text | Output of the public check | `review.findings`, after the scan |
| `completed_at` | time | End of the review | `review.at` |
| `review_round` | integer | Round, from 1 | `review.round` |

**`storyboard_run_usage`** (`:256-260`), off today (`SB/chart/values.yaml:34`)

| Column | Type | Meaning | Public field |
| --- | --- | --- | --- |
| `run_id`, `origin`, `arm` | text | Identity and trial | None, they stay private |
| `model` | text | Model ID | Label of `tokensByModel` |
| `input_tokens`, `cached_input_tokens`, `output_tokens` | bigint or NULL | Counts. The input contains the cached part (`SB/usage_stats.py:3-6`) | `tokensPerShippedIssue`, `weeklyCacheHitRate`, `tokensByModel` |
| `created_at`, `closed_at` | time | Start and end | Week of the rate. An open run is not measured |

The title, the description, the labels, the column and the opening time of an issue come from the board, not from a view. They need no v2 source.

## 3. What v2 has

### Per column

| Reader needs | v2 has it in | Verdict |
| --- | --- | --- |
| `issue_key`, project | `turn_grant.workflow_id` and `work_item_generation.work_item_key`, form `wi/homelab/HOME/HOME-N` (`V2/worker/workflows/workflows.go:42`, `V2/worker/live_wiring.go:748`) | In a table, inside a text |
| `issue_id` | Only the input of the workflow (`live_wiring.go:753`) | **No table.** New column |
| `state` | Parts: a grant exists; `work_item_generation.state` (`V2M/20261215010000_work_item_state.sql:6-11`); settled intents. The code writes only `active` and `stopped`, never `completed` (`V2/artifacts/store/work_item.go:123-170`) | **No table has the state.** New column, derived |
| `review_rounds`, `review_round` | Workflow state only (`V2/worker/workflows/work_item.go:102-157`) | **No table.** Derived from the verdicts |
| `pr_number` | `external_write_intent.external_id`, form `pr#N:<node>` for `create_pr`, `update_pr`, `enqueue_pr` (`V2/worker/author/activities.go:832-836`, `compensation.go:376-381`) | In a table, inside a text |
| PR title, `opened_at`, `merged_at` | GitHub. The worker sees `Merged` but no time (`V2/worker/author/activities.go:946-956`). `github_fact` holds `merged` as yes or no, with no title and no merge time (`projects/factory/connector/cmd/github-receiver/main.go:133`) | **No table.** New columns, read from GitHub |
| `reverted_at` | Nothing durable | **Drop.** Leave the column out. A NULL would mean "no revert", which nobody checked |
| Review conclusion, title, summary, time | The active reviewer writes them to the GitHub check only (`V2/worker/review/activities.go:900-937`). `review_shadow_diff` gets rows only in shadow mode (`:859-882`), and shadow mode is off (`projects/factory/deploy/values.yaml:194`). `review_candidate` holds findings and no verdict | **No table.** New table, written by `review-apply` |
| Session and time of a turn | `turn_grant` (role `coder`, times) and `turn_commit.committed_at`, `manifest_json.session_id` (`V2M/20261213210000_initial.sql:10-39, 75-80`; `V2/turn-agent/types.go:149-163`) | **In tables** |
| Words of a turn | `result.json` field `final_text`, and `transcript.jsonl.gz`, in the bucket `factory-bundles` (`V2/turn-agent/types.go:123-139`, `main.go:368`) | **Bucket only.** See section 6 |
| Token counts | `usage.json` in the bucket (`V2/turn-agent/types.go:98-110`). `turn_reservation` has money and no tokens (`V2M/20261213210000_initial.sql:48-60`) | **Bucket only.** Copy three numbers into a table at the commit of a turn |
| `model` | `turn_grant.assignment ->> 'model'` (`projects/factory/run-provenance.md:10`) | In a table |

### The choice for each gap

| Gap | Choice | Reason |
| --- | --- | --- |
| Issue ID, state, PR, title, times | New table, filled by a periodic pass | One pass reads the board and GitHub and writes the same row again and again. It needs no change of a running workflow, it heals itself, and it does the backfill |
| Review verdict | New table, written at the publication of the check | Only that step knows the verdict of each head. It is the text that the public check already shows |
| Session and turn times | A view over the tables that exist | No new writer |
| Token counts | New table with three numbers, later | Numbers only leave the file. The publisher gets no path to the bucket |
| Words of a turn | Later, and only after question 2 of section 8 | Section 6 |
| Revert time | Drop | No source |

### What is lost

Temporal keeps a history for 168 hours after a workflow closes (`projects/factory/chart/values.yaml:357`). A run that ended before 18 December has no history today.

| Data | After 168 hours |
| --- | --- |
| Rounds and results of the review before the push | Lost. The IDs of those turns stay in `turn_grant`, and the findings of some stay in `review_candidate` |
| Why a run went to a person, why it failed | Lost, except the note on the tracker |
| Times in and out of the merge queue | Entry stays as an `enqueue_pr` intent. The reason of a removal is on GitHub |
| Verdict of each reviewed head | Not in v2. GitHub has the check. The PR comment holds only the last one, because the reviewer updates it (`V2/worker/review/activities.go:951`) |
| Merge time, PR title | Not lost, on GitHub |
| Turns, times, files | Not lost. I found no delete of these rows, and nothing deletes the files (HOME-2520, `projects/factory/v2-architecture.md`, Known gaps) |

HOME-2520 will add a rule that deletes files. It must not delete `usage.json` or `result.json` before the slice that reads them.

## 4. The embargo

### v1 today

- Prose: `WHERE binding.itsaplan_project = 'HOME'`, and for the attempt `kagent_namespace = binding.kagent_namespace`, `kagent_agent = binding.kagent_agent` and `kagent_namespace <> 'factory-intsec'` (`V1M/20261121125100_storyboard_artifact_prose.sql:25-27, 43`).
- PRs and reviews: `WHERE binding.itsaplan_project = 'HOME'` (`V1M/HOME-1038_storyboard_reviews.sql:37, 51`).
- Usage has the strictest rule: `JOIN factory_private.issue_withheld ... AND NOT flag.withheld`, project `HOME`, key `HOME-%`, and no attempt in `factory-intsec` (`V1M/HOME-1939_storyboard_run_usage.sql:22-44`).
- The publisher reads the live labels before any database row, and skips each issue that `SB/publishrule/rule.json` withholds (`SB/runtime.py:124-131`).

### v2: which fields name the project and the pool

| Table | Field | Row security |
| --- | --- | --- |
| `turn_grant` | `atespace`, `pool_namespace`, `workflow_id` | Yes. `factory_v2_artifacts` sees `atespace <> 'factory-intsec'`, `factory_v2_intsec` sees only `'factory-intsec'` |
| `turn_commit`, `turn_blob` | Through `turn_grant` | The same, through the grant |
| `work_item_generation`, `external_write_intent` | Only inside `work_item_key` | `USING (true)` for `factory_v2_artifacts`. No access for the INTSEC login |
| `review_candidate`, `review_shadow_diff`, `review_admission` | `repo_key` and PR only | `USING (true)` for `factory_v2_artifacts`. No access for the INTSEC login |

(`V2M/20261213210000_initial.sql:88-98, 403-483`, `V2M/20261225120000_mesh_meter_refill.sql`, function `provision_roles`.)

No v2 table records the publish rule. A v2 row can exist for an issue that the rule withholds, because a label can come after the start. So the projection needs its own flag.

### The rule in v2

**Tables.** The database refuses a wrong row, so a fault of the writer cannot store one.

```sql
CREATE TABLE factory_v2.story_issue (
    issue_id bigint PRIMARY KEY,
    issue_key text NOT NULL UNIQUE CHECK (issue_key ~ '^HOME-[1-9][0-9]*$'),
    project text NOT NULL CHECK (project = 'HOME'),
    atespace text NOT NULL CHECK (atespace = 'factory-r-homelab'),
    withheld boolean NOT NULL DEFAULT true,
    state text NOT NULL CHECK (state IN
        ('active', 'blocked', 'review', 'merging', 'done', 'stopped')),
    pr_number integer,
    merged_at timestamptz,
    refreshed_at timestamptz NOT NULL,
    CHECK ((state = 'done') = (merged_at IS NOT NULL)),
    CHECK (merged_at IS NULL OR pr_number IS NOT NULL)
);
-- story_pull_request (pr_number PRIMARY KEY, issue_id REFERENCES story_issue,
--   title, opened_at)
-- story_review (repo_key, pr_number, head_sha, verdict, title, summary,
--   completed_at, PRIMARY KEY (repo_key, pr_number, head_sha))
-- story_refresh (one row: complete_at, refreshed_at)
-- The view of the delivery derives review_rounds from story_review.
```

The rule names the **one allowed** atespace. "Not INTSEC" would admit each new pool. The table holds work items only. The issues that a session delivered are not in this database: the publisher reads them from GitHub (P15).

**Views.** They run with the rights of their owner and have `security_barrier = true`. So the result does not depend on the row security of the login, and the reader always gets the flag. `FORCE ROW LEVEL SECURITY` stays on, and the owner has a policy, as for the other tables.

| View in `factory_v2` | One sentence that a test checks |
| --- | --- |
| `storyboard_delivery` | Each row has project `HOME`, a `HOME-N` key, the atespace `factory-r-homelab`, and a flag that is not NULL, and a withheld row has NULL as its state, PR, merge time and rounds |
| `storyboard_pull_requests` | No row belongs to an issue that has no row, or a withheld row, in `storyboard_delivery` |
| `storyboard_reviews` | No row belongs to a PR that is absent from `storyboard_pull_requests`, and each row has the verdict `approved` or `changes_requested` |
| `storyboard_turns` | Each row is a committed turn with role `coder` and atespace `factory-r-homelab`, whose workflow ID is that of an issue with `withheld = false` |
| `storyboard_run_usage` | The same as `storyboard_turns`, and it has numbers, the model and times only |
| `storyboard_refresh` | It has one row, and no name of an issue |

**The login.** A new login `factory_storyboard_v2`:

- `SELECT` on these views, no right on a table, no `BYPASSRLS`, no inheritance.
- Connect only to `factory_v2`. A line in `pg_hba` rejects it on `factory_connector`. The file already does this for two logins, because PUBLIC can still connect to the older databases (`DB/cluster.yaml:75-78`).
- A new login, and not a second URL for `factory_storyboard`. The setup Job maps one login to one database (`DB/secret_init.py:183-201, 297`), and a fault in one database then stays in that database.

**Host rules.** No network rule changes. The publisher already reaches the port of `factory-db` (`SB/chart/values.yaml:22-25`), and both databases are on that cluster. The workers already reach `factory-artifacts` (`projects/factory/chart/templates/v2-artifacts.yaml:264-274`).

**The writer.** The flag comes from the same Go package that reads `rule.json` (`SB/publishrule/rule.go`). An issue that is not on the board, is archived, or has an unknown label ID is withheld. The pass refreshes the flag of **all** rows each time, also of done issues. The publisher still checks the live labels itself. So two independent checks must agree before an issue is public.

**Invariants.**

- Add `HOME-2498-1` to `SB/INVARIANTS.yaml`: "The publisher publishes nothing of an issue that its live labels or any of its sources withhold." State `live`, with the reader test. A new row needs no approval of Joe (`REVIEW.md:345-351`).
- Add `HOME-2498-2` to `projects/factory/INVARIANTS.yaml`: "Each row that the storyboard login can read as public in `factory_v2` belongs to a `HOME` issue that the publish rule admits, and comes from the coder atespace of `HOME` or from a merged pull request that closes the issue." State `live`, with the database test.
- `STORYBOARD-1` and `HOME-1941-1` keep their statements. A change to a statement, a state or a `live` test needs Joe's approval of the head. An added mechanism does not.

## 5. The join with v1

### The dates

| Time (UTC) | Fact | Source |
| --- | --- | --- |
| 13 December 00:52 | v1 pauses | commit `f8be1191cb` |
| 13 December 21:33 to 21:38 | The last 12 commits with a factory author land | `git log origin/main` |
| 15 December 13:14 | v2 takes the PR reviews | `fc2cce98fd` |
| 15 December 17:03 | The v1 runtime is removed | `03a9ee777b` |
| 15 December 23:01 to 16 December 00:16 | v2 schedules run for a trial | `95e34f1970`, `2d5ecf020e` |
| 17 December 09:49 | v2 schedules run again | `a09918cb07` |

**No overlap of coding work exists.** v1 started nothing new after 13 December 00:52, and the v2 dispatcher ran first on 15 December 23:01 (inferred from the two switches). So the join needs no date.

### The rule

Three sentences:

1. If a source withholds the issue, the issue is absent.
2. If the issue has a v2 row, that row gives the state, the PR, the merge and the rounds. If not, the v1 row does.
3. The timeline is the union of the events of both sources.

| Question | Answer with this rule |
| --- | --- |
| Same issue in both | One row, one state, one count. An open v1 issue that v2 takes again gets the v2 state |
| v1 merged it, v2 works on it again | The issue is in progress, and counts as shipped again at the v2 merge. The old merge stays in its timeline. v1 did the same with a second PR of one issue. For this, the field `mergedAt` of the index must come from the delivery row, not from the last `merged` event (`SB/runtime.py:367-371`) |
| Session IDs | The public ID is a hash of the session ID. v1 has IDs of its context, v2 has IDs of the CLI. A session with two issues still fails the cycle (`runtime.py:202`) |
| Weekly charts | One merge for each issue, so no week counts one twice. A week with no merge is a true zero (`SB/delivery_stats.py:76-85`) |
| Means over all time | Each issue counts once. The definition of a round must be the same in both, see below |
| Two databases | Two read-only transactions. One JOIN is impossible, and the publisher joins by `issue_id` and checks the key. A few seconds between the two snapshots do no harm, because v1 no longer changes |

**Rounds in v2.** `review_round` is 1 plus the number of earlier heads of that PR with the verdict `changes_requested`. `review_rounds` is the number of such heads. This is close to v1, where a rebase or a hold also started no round (`V1M/HOME-1074`, comment). The verdicts `waiting_ci`, `waiting_human_gate`, `superseded` and `author_approved` are no review of the code, so they give no event.

One difference stays. v2 also reviews a patch before its push. That review finds faults early, so the first-pass rate of v2 can be higher. Count only reviews of the PR, and say so under "How we count".

**A known hole in v1.** The capture of 23 December has its newest merge on 12 December. But 12 factory commits landed on 13 December, after the pause. It also has 189 shipped issues without a merge day. A small migration can add the known merge times of those PRs, from public GitHub data. It is P16 and it is optional.

## 6. The words of the agent

- **Where.** `result.json` holds the last message of a turn, `transcript.jsonl.gz` holds all output of the CLI, tool results included. Both are in `factory-bundles`.
- **Who may read them.** Only `factory-artifacts` holds the key (`projects/factory/v2-architecture.md:37`). Workers read a file through its internal route. INTSEC has its own server, login and bucket (`:38`).
- **What a scan needs.** The publisher redacts and scans each text with gitleaks. That covers secrets. It does not cover private words in plain language. A v2 prompt can hold issue comments with the names of their writers (`V2/worker/author/activities.go:182-198`), and an agent can repeat them.

**Proposal: the first slice publishes only the timeline.** Reasons:

1. The timeline needs no path to the bucket. The first slice then cannot leak a file.
2. The tables hold the times today. The words need a new reader of the bucket.
3. Joe's decision on session text is for the task journal of v1, which held assistant messages and no tool result (`SB/ARCHITECTURE.md:32-35`, `SB/README.md:111-119`). A v2 transcript is another kind of file.

**Turns without words.** The contract already has a turn with `withheld: true` and no text (`SB/schema/types.ts:124-131`). So the times of v2 turns can come before the words, with no new field. But the site shows the sentence "This turn was withheld because it matched the secret scan." (`projects/jomcgi-site/web/src/factory/parts.tsx:46-47`). For v2 this would be false. The sentence must first become "The text of this turn is not public.", also on `jomcgi.dev`.

**Words later, if Joe says yes.** `factory-artifacts` reads `final_text` of `result.json` when it accepts the commit of a coder turn, and stores it in a table. It never reads the transcript. The view shows it only for a public issue. The publisher scans it as today. The publisher still gets no key and no route to the bucket.

## 7. The pull requests

All entries: a change of the publisher or its sources is a publication boundary, so an independent security review reads it. **Gated** means "Joe decides" of `REVIEW.md`. The tracker issue is HOME-2498. Its children are HOME-2715 (P01), HOME-2716 (P02), HOME-2717 (P03) and HOME-2718 (P04).

| PR | Migration | Login | Grant | Network rule | Security review |
| --- | --- | --- | --- | --- | --- |
| P01, P02, P03, P04 | no | no | no | no | yes |
| P05 | yes, v1 database | no | no | no | yes |
| P06 | no | **yes** | connect | no | yes |
| P07 | **yes**, v2 database | no | **yes** | no | yes |
| P08, P09 | no | no | no | no | yes |
| P10 | no | no | no | no | no |
| P11, P12, P13 | no | no | no | no | yes |
| P14 | yes | no | yes | no | yes |
| P15 | no | no | no | **yes**, to the public API of GitHub | yes |
| P18 | no | no | no | no | yes |
| P17 | yes | no | yes | no | yes |
| P16 | yes, v1 database | no | no | no | yes |

```mermaid
flowchart LR
  P01[P01 one source] --> P02[P02 empty read fails]
  P02 --> P15[P15 session work from GitHub]
  P03[P03 retention] --> P15
  P15 --> P18[P18 origin and its series]
  P02 --> P11[P11 read v2, off]
  P06[P06 login] --> P07[P07 tables and views]
  P07 --> P08[P08 refresh pass]
  P07 --> P09[P09 verdicts]
  P07 --> P11
  P08 --> P12[P12 switch on v2]
  P09 --> P12
  P11 --> P12
  P10[P10 site sentence] --> P13[P13 turn times]
  P12 --> P13
  P12 --> P14[P14 tokens]
  P13 --> P17[P17 words]
```

### Track 1: make the publisher ready

#### P01. Read the story from one named source
- **Problem:** The publisher looks for its views in two schemas of one database. The second schema is in another database, so the lookup cannot work.
- **Goal:** The publisher names its source, and an absent view or column stops the cycle.
- **Changes:** `SB/connector_source.py` reads `public` only. The lookup of schemas, the owner search and the `owner` argument go away. A missing required column raises. `SB/ARCHITECTURE.md` and `SB/README.md` say the same.
- **Done when:** the output for the test data of v1 is the same byte for byte; a missing view or column fails the cycle and writes nothing; the text says that a v2 source needs its own connection.
- **Depends on:** nothing. **Size:** small. **Gated:** none. **Built:** the first commit of #11021.

#### P02. Fail a cycle that finds no public issue
- **Problem:** A source that is empty, or that joins no issue of the board, must not empty the story.
- **Goal:** The last good story stays when a source is empty.
- **Changes:** `SB/runtime.py` raises when the board has an issue that the rule allows, and the delivery view has no row of the project. It also raises for an empty board and for an absent key. The README names the label as the way to withdraw an issue.
- **Done when:** an empty view, an empty board and rows that join no issue each fail the cycle and write no object; one withdrawn issue still leaves the story, and so does each issue with a row when all of them are withdrawn; the alert text is right for a first install.
- **Depends on:** P01. **Size:** small. **Gated:** none. **Built:** the second and third commits of #11021. Its independent security review gave "land" with one finding. The first form of the rule failed the cycle when no allowed issue had a delivery row, so the withdrawal of each issue with a row was held back. The third commit gives the rule above. A second review read that commit with P15 and found no fault in it. P01 and P02 are live since 2026-12-26 04:45 UTC (#11021, merged 04:40 UTC, publisher chart 0.263.7): the first cycle on the new image succeeded, and the public manifest keeps its 1,367 issues and names the same story object. Not done: the run of `verify-rollout.mjs`.

#### P03. Keep a dropped payload for its full time after an error
- **Problem:** The time that an object stays must hold also when a cycle stops half way.
- **Goal:** `STORYBOARD-1` holds with an error at each step.
- **Changes:** In `publish` of `SB/publisher.py`, a cycle marks each object that it drops before it commits the manifest. A last manifest that is absent, or that is no manifest, makes each listed object count as live: the cycle marks each object that it does not publish and deletes nothing, so an expiry can take one more day (ruling of the delivery owner, 2026-12-26). The README gets one rule for each write by hand to the bucket.
- **Done when:** a test puts an error after each write of a cycle, and each dropped payload stays for 990 seconds; the statement of `STORYBOARD-1` is the same as before.
- **Depends on:** nothing. **Size:** small. **Gated:** none, if the test that the invariant names keeps its target and only gets stronger. If a reviewer reads the changed tests as a changed `live` test, Joe approves the head. **Built:** the second commit of #11019. Its independent security review gave "land" with two findings, and a third commit repairs both: the next cycle writes again a published object that changed after the last manifest, which clears a mark that a stopped cycle left on a live payload, and a cycle that does not know its last manifest logs one line. The README has the steps for a rollback of the publisher. One limit stays, an older manifest that a person puts back (HOME-2725). A second independent review read the third commit and gave "land", with five findings on the text of the README. A fourth commit repairs them: with no manifest in the bucket the operator does not lower the pin and waits for one complete cycle, and the short way of the steps is only for a bucket that no older publisher wrote since this change. The retention change replays with no conflict onto each head of the chain P01 to P15. It is live since 2026-12-26 04:35 UTC (#11019, merged 04:24 UTC, publisher chart 0.263.4): two cycles on that chart succeeded, and their logs have none of the three warnings of the change. Not done: the run of `verify-rollout.mjs`.

#### P04. Write an object again when its content in the bucket is wrong
- **Problem:** The bucket can lose or damage an object, and each cycle should repair it.
- **Goal:** A damaged object heals in one cycle.
- **Changes:** The publisher compares the listed ETag with the MD5 of the body, writes the object again and logs it.
- **Done when:** a changed object is written again, also when it is older than 24 hours; an unchanged one is not.
- **Depends on:** nothing. **Size:** small. **Gated:** none. **Built:** the first commit of #11019.

#### P05. Hold one project rule in the database for all five v1 views
- **Problem:** The rule "project `HOME` only" should stand in the database for each view, as a second check behind the publisher.
- **Goal:** All five views hold the same rule.
- **Changes:** One migration in `V1M/`: `CREATE OR REPLACE VIEW` with `security_barrier` and the project `HOME`.
- **Done when:** the login of the publisher reads the same `HOME` rows as before, and only `HOME` rows, on real PostgreSQL.
- **Depends on:** nothing. **Size:** small. **Gated:** none. **Marks:** migration.

### Track 2: the projection

#### P06. Give the story a login on the v2 database
- **Problem:** The publisher can read one database, and v2 is in another.
- **Goal:** A login exists that can later read the story views and nothing else.
- **Changes:** Role `factory_storyboard_v2`, its connect grant and its `pg_hba` line in `DB/cluster.yaml`; the entry in `DB/secret_init.py`; the empty Secret and its name in the Role of `projects/factory/db/factory/secrets.yaml`.
- **Done when:** the Secret has a URL; the login connects to `factory_v2`, reads no table there, and cannot connect to `factory_connector`; no pod mounts the Secret.
- **Depends on:** nothing. **Size:** small. **Gated:** none. **Marks:** login, connect grant. It must roll out before P07, because the grants run only for a role that exists.

#### P07. Add the story tables and their views
- **Problem:** v2 has no table with the issue ID, the state, the merge time or the verdict.
- **Goal:** The database can hold these facts, and refuses a row that the story must not have.
- **Changes:** One migration in `V2M/` with the tables, the views and the rules of section 4. `provision_roles()` gets the new grants. Copy that function from the newest migration, now `20261225120000_mesh_meter_refill.sql`, because each migration replaces it whole. New invariant `HOME-2498-2`.
- **Done when:** a test on real PostgreSQL checks each sentence of section 4 with the login of the story; an INTSEC row, a row of another project and a row of another atespace are refused; each other v2 login has no new right except `factory_v2_artifacts`.
- **Depends on:** P06. **Size:** medium. **Gated:** none, the invariant is new. **Marks:** migration, grant. Nothing reads or writes the tables yet.

#### P08. Fill the projection every five minutes
- **Problem:** The tables are empty.
- **Goal:** Each `HOME` work item since 15 December has a current row.
- **Changes:** Two routes in `V2/artifacts/server/`: one lists the work items from the grants and intents, one stores the row of one issue. A new control-plane pass `story-refresh` in `V2/worker/schedules/`. It reads the board once, reads from GitHub each PR that is open or changed, derives the state and the flag, and stores the rows. The two routes admit only the worker that runs the pass. Two PRs if the diff is above 600 lines: the routes first.
- **State:** `done` with a merge; `merging` in the queue; `review` with an open PR; `stopped` after a stop or a PR that closed without a merge; `active` with a turn in the last 24 hours; else `blocked`.
- **Done when:** a second run changes nothing; the first run fills the history back to 15 December and then sets `complete_at`; an issue with a withheld label, no board entry or an unknown label is withheld, also after its merge; each other caller of the server gets 403; an error on one issue does not stop the others and does not make an issue public.
- **Depends on:** P07. **Size:** medium. **Gated:** none.

#### P09. Record the verdict of each reviewed head
- **Problem:** v2 writes the verdict to GitHub only.
- **Goal:** The projection has the verdict, its public text and its time.
- **Changes:** After the check is on GitHub, `VerifyAndPublishReview` stores the verdict through a route that admits only `review-apply`. A failed store does not fail the review: it logs, and P08 reports the head as missing. No change of a workflow, so a running review goes on.
- **Done when:** a repeated activity stores one row; the text is equal to the text of the check; shadow mode stores nothing; a head without a review of the code gives no event in the view.
- **Depends on:** P07. **Size:** small. **Gated:** none. It touches `review/activities.go` and not the verdict logic. Heads before this PR have no row. A backfill from the public checks is possible with P08.

### Track 3: publish

#### P11. Read the v2 source, switched off
- **Problem:** The publisher knows one source.
- **Goal:** The publisher can join both sources by the rule of section 5.
- **Changes:** `SB/` gets a second connection from `V2_DATABASE_URL`, read-only and repeatable read, and the flag `READ_FACTORY_V2: "false"`. Reader, join, new invariant `HOME-2498-1`. The field `mergedAt` of the index comes from the delivery row.
- **Contract with the source:** each view and each column must exist; `storyboard_refresh` must say complete; one issue has one row; the flag is never NULL. If one fails, the cycle fails and the last story stays.
- **Done when:** with the flag off, the output is the same byte for byte; an issue that the board, v1 or v2 withholds is absent, with a test for each source and each kind of record; the cases of section 5 have a test each; a stopped refresh pass gives a warning.
- **Depends on:** P01, P02, P06, P07. **Size:** medium. **Gated:** none, the invariant is new.

#### P12. Switch on the v2 source
- **Problem:** The story has no work item of v2.
- **Goal:** The story shows the work items of v2.
- **Changes:** One value in `SB/chart/values.yaml`. Activation: before the merge, compare a dry run with the live story. The counts of v1 stay, and the new keys are a subset of the public board.
- **Done when:** `verify-rollout.mjs` passes; the newest event is less than one hour old while a work item moves; the list of new keys contains no withheld issue.
- **Depends on:** P03, P08, P09, P11. **Size:** small. **Gated:** none. **Revert:** the value goes back, and the story stands without the work items of v2.
- **Time to the page:** 5 minutes for the pass, 9 for the publisher and the mirror, 30 for the copy of the site, so 44 at most. So the goal of S36 is "within an hour".

#### P10. Say "not public" for a turn without text
- **Problem:** The site gives one reason for each turn without text. For v2 it would be wrong.
- **Goal:** The sentence is true for each source.
- **Changes:** `withheldMessage` in `projects/jomcgi-site/web/src/factory/parts.tsx`, and `SB/README.md:53`.
- **Done when:** `jomcgi.dev` shows the new sentence, so after a promotion.
- **Depends on:** nothing. **Size:** small. **Gated:** none.

#### P13. Show the turns of v2 without their text
- **Problem:** The timeline of a v2 issue has no work between its opening and its PR.
- **Goal:** A reader sees when the agent worked.
- **Changes:** The publisher reads `storyboard_turns` and writes each turn with `withheld: true`.
- **Done when:** no text of a file is in the output; a session has one issue; a turn that did not commit is absent.
- **Depends on:** P10 on `jomcgi.dev`, P12. **Size:** small. **Gated:** none.

#### P14. Count the tokens of v2 turns
- **Problem:** The counts are in a file of the bucket.
- **Goal:** The token charts include v2.
- **Changes:** At the commit of a coder turn, `factory-artifacts` reads `usage.json` and stores three numbers. A one-time read fills the turns since 15 December. The view and its reader. Codex counts the cached part inside the input, and Claude does not (inferred), so the store makes both equal to the rule of `SB/usage_stats.py`.
- **Done when:** `HOME-1941-1` holds with its statement unchanged; a bad file gives "not measured" and no error for the turn; INTSEC mode has no such code path.
- **Depends on:** P12, S37. It must land before HOME-2520 deletes files. **Size:** medium. **Gated:** none. **Marks:** migration, grant.

### Track 4: session work, and what waits for an answer

#### P15. Show the issues that a session delivered
- **Problem:** Since 15 December sessions deliver the work, and no source of the story has it.
- **Goal:** The story shows each public `HOME` issue that a merged pull request closed, with the facts that GitHub shows and no other. `jomcgi.dev` shows it with the site that it runs today.
- **Decided:** Joe, 2026-12-26, question 1 of section 8. For such an issue the story holds its key, and of its pull request the number, the title, the time of the opening and the time of the merge. No title, description, comment or time of the tracker leaves it, and no word of a session.
- **Changes:** The publisher reads the pull requests of the repository from the public API of GitHub, with no credential. It keeps their facts in a private state bucket and asks only for the pull requests that changed, at most each 15 minutes. A closing line has the grammar of `V2/worker/schedules/session_merge.go:44`, in the title and the text of a pull request. The live labels of the board decide in each cycle which issue is public, as for each other issue. When GitHub does not answer, the cycle uses the facts that it has.
- **Rules of the source (delivery owner, 2026-12-26):** A pull request is a source only when its base is `main`, its head is in the repository itself and its author is in a list of the chart. Any person can open a pull request from a fork with any title, so a fork is never a source. A pull request is used in a cycle only when each `HOME` key that its title or text names is a public issue of the board in that cycle. So a pull request that names a withheld issue gives nothing to any issue. The state keeps the keys and never the text. While the state is absent or its first fill is not complete, the story holds no GitHub fact. A closing line that is only in a commit message does not count.
- **In the fields of today:** such an issue has the title of its pull request, an empty description, the events "pull request" and "merged", and the state of its pull request: a draft is Working, an open one is In review, a merged one is Shipped. An issue whose pull requests all closed with no merge is absent. An issue that factory v1 left open, and that no open or merged pull request closes, becomes Stopped, because factory v1 does no work. The issue joins the counts, the lists, the burn-up and the shipped issues of each week. It joins no mean of hours or of review rounds, no first-pass rate and no token measure, because a session PR often has no model review and no issue time. While those series are old, the notice says so with fixed words and one date.
- **Two PRs:** the reader with its switch off (HOME-2722), and then the state bucket, the network rule to `api.github.com` and the switch (HOME-2723).
- **Done when:** the publish rule has the same tests for this source, and a withheld issue is absent also when a public PR names it; a test puts a marker word into the title, the description and a comment of the board issue, and no object holds it; the means of the hours and the rounds are the same with and without these issues; an issue that v1 delivered keeps its v1 form; the validator and the page code of the site at the production pin accept each object; a failed read of GitHub changes no issue and fails no cycle; after the switch `verify-rollout.mjs` passes, and the newest event is less than one hour old while sessions merge.
- **Depends on:** P01, P02. P03 lands before the switch. **Size:** medium. **Gated:** none after Joe's answer. **Revert:** the switch goes back, and the story of v1 stands again.
- **Built:** #11022 (the reader, switched off) and #11023 (the switch), on the branches `t3/storyboard-github-source` and `t3/storyboard-github-on`. A dry run on the public pull requests since 1 December read 2,200 of them: 133 are sources (114 merged, 19 open), and they close 128 issues with a merge. 1,646 have no closing line, 46 have an author outside the list, 14 have another base branch, and none comes from a fork. Of the 612 pull requests that sessions merged since 15 December, 79 have a closing line and 380 name their issue only with `Refs`. So the story gets about 128 issues, and not one for each merged pull request.
- **Choices of the builder that the delivery owner accepted:** each pass also reads 10 minutes past its cursor; the time of the next read is saved before the first request; the first merge of an issue sets its week; a change of the settings starts the fill again; the gate counts a key in any letter case; GitHub is read before the board, so the labels are the newest read; the gate covers keys of the public project only. The switch also changes the bucket owners of the object store and one ignore rule of the Argo CD application.
- **Invariants:** five new rows hold the rules, `HOME-2722-1` to `HOME-2722-5`: the source rule, the gate, no text of a pull request but its issue keys, no fact before the first fill ends, and the state never in the public bucket.
- **Review:** an independent security review read both pull requests on 2026-12-26. The reader can land. The switch waits for one repair in the paging of the reader. It found no path for the text of another person, a withheld issue, tracker text or the private state into a public object. The repairs are four more commits of the reader, so #11022 has eight commits: a page of 50 pull requests; the CA file of `botocore` for the request, because the image has none, so the switch would have had no effect; no fact for a pull request that merged before the start of the source; the first merge also in the index; a read of the fill that starts one page early; one line with counts in each cycle, and a warning that names the kind of a fault; the way out in the error table; a sixth invariant row, `HOME-2722-6`, for the equal series of the connector. Ruling of the delivery owner: the gate reads an issue key in its usual form only, and that stays, because the text of a pull request is never public and its title is public on GitHub already. A second independent review read the repair commits after the checks passed, and gave both pull requests the verdict that they can land. Its notes are on texts, and one docs commit of #11023 holds them: the comment on the size limit names the two facts about GitHub that it uses, the README gives the limit of the page that is read twice, the day from which the burn-up counts an issue of GitHub, and each way in which such an issue leaves the story. No review read that commit. Two hardening points of that review have the ticket HOME-2730. One fact of the size limit was checked on 2026-12-26: the API sends a character outside the first plane as four bytes of UTF-8. The first fill takes about 47 requests in five reads, 60 to 80 minutes, and the rollout of the switch counts them. The reader (#11022) merged at 06:00 UTC on 2026-12-26, as eight commits. Its chart 0.273.0 was live at 06:10 UTC. The cycle of 06:15 ran on the new image and ended with success in 32 seconds, and its log has no line of the reader, because the source is off. The switch (#11023) merged at 06:44 UTC on 2026-12-26, as two commits. Its chart 0.278.1 was live at 06:55 UTC, and the CronJob has the settings of the source. The cycle of 07:00 failed with `STATE_BUCKET is not set`, as the rollout text says, and the bucket job made the state bucket in its run of 07:00. The cycle of 07:05 ended with success, and its log has the line of the reader with 10 pages read and `complete false`: GitHub was read, and the fill has started. One sentence of the site ("a pull request the factory opened") is no longer exact when the switch is on. The fitted pages have the new sentence, and `jomcgi.dev` keeps the old one until its next promotion.
- **Live:** The fill ended with the cycle of 08:20 UTC on 2026-12-26. Its log says "7 pages read, 136 in the state, complete true", and the next cycle read no page. The fill read 47 pages: 10 at 07:05 UTC, 10 before 07:25 UTC (its log line was not read), 10 at 07:40 UTC, 10 at 08:00 UTC and 7 at 08:20 UTC. The manifest of `jomcgi.dev` and of `next.jomcgi.dev`, read at 08:42 UTC, has 1,501 issues up to `HOME-2726`. Before the switch it had 1,367. The fitted Overview of `next.jomcgi.dev` says "1,129 of 1,501 issues shipped", with data from 14 November to 26 December 2026. Two things show in the pages. Issues that one pull request closes have the same title. And the week of 14 December counts 2 merged issues: 128 pull requests of sessions merged in that week, and 3 said that they close an issue. S64 of phase 3 gives the pages words for that (HOME-2739). The publisher reads the state of each issue from the board already (`runtime.py`, `read_board`). A rule that also counts an issue that the board has as done, when a merged pull request names it with `Refs`, would close the gap. That changes the rule that Joe chose on 2026-12-26, so it is question 5 of section 8. The rollout verifier of the story ran for the first time in this delivery at 08:46 UTC, from `main` at `d06c1873b3` with Node 26: it passed for the mirror (2,617 objects of 08:40 UTC), for `next.jomcgi.dev` (2,615 objects of 08:35 UTC) and for `jomcgi.dev` (2,615 objects of 08:25 UTC), and each of the three token series has points.

#### P18. Mark the origin of an issue
- **Problem:** A page cannot count the work of the factory and the work of sessions apart.
- **Goal:** Each issue of the story says whether the factory or a session delivered it.
- **Changes:** The public schema gets one field, the origin of an issue. GitHub shows the author of a pull request, so the field is a fact of GitHub. The field is on an entry of the index and says only `factory` or `session`. The site calculates the series of the fit from the index, so the schema gets no new chart: the shipped issues of each week by origin, and the hours from the opening of a pull request to its merge.
- **Steps:** P18a, the readers learn the field: the schema, the types and the site accept it, and no writer writes it. It is built on the branch `t3/story-origin-reader` (one commit, hosted tests 65 of 65). Pull request: #11055, merged at 17:54 UTC on 2026-12-26. The site chart 0.453.3 has it and is live on `next.jomcgi.dev` since 18:12 UTC, and no page changes. P18b, the publisher writes the field, after the promotion of `jomcgi.dev` that has P18a, with an independent security review. P18c, the Overview shows the shipped issues of each week by origin, after P18b, so that Joe sees it on `next.jomcgi.dev` first.
- **Done when:** the readers learned the field first (P18a), and `jomcgi.dev` runs that site; S44 of phase 3 keeps the last good story of a site that does not know a field.
- **Depends on:** P15, S44, the second promotion of `jomcgi.dev`. **Size:** small. **Gated:** none. **Ticket:** HOME-2724.

#### P16. Add the merge times that v1 missed
- **Problem:** The PRs that landed after the pause have no merge time.
- **Goal:** The weeks around 13 December are right.
- **Changes:** One migration in `V1M/` with the PR numbers and their public merge times. It fills an empty value and changes no other.
- **Done when:** the count of the week of 7 December equals the merges on GitHub for these PRs.
- **Depends on:** nothing. **Size:** small. **Gated:** none. **Marks:** migration.

#### P17. Publish the last message of a turn
- **Problem:** A v2 turn has no text.
- **Goal:** A reader can read what the agent said at the end of its turn.
- **Changes:** As in section 6, "Words later".
- **Done when:** a security review has read real samples in private; a text with a secret, an e-mail address or a user ID never gets out; the transcript is never read.
- **Depends on:** question 2 of section 8, P13. It must land before HOME-2520 deletes files. **Size:** medium. **Gated:** Joe's answer. **Marks:** migration, grant.

**First useful result:** P01, P02, P03 and P15. P04, P05, P10 and P16 can go beside them. P06 to P14 add the work items of v2.

### The order after the decision

The work is where the sessions are, and GitHub shows it. So the session work comes first, in the publisher:

1. Track 1, P01 to P04. They hold under each answer.
2. P15: the reader of GitHub, and then its switch. The story is then current on `jomcgi.dev`, with the site of today.
3. S44 of phase 3, in the site chart of the second promotion of `jomcgi.dev` if it lands in time. After the promotion that has it: P18.
4. P06 to P14, the work items of v2. This part waits until factory v2 delivers work items again. Since 15 December it merged none.

**Why the publisher reads GitHub itself.** The research pass put the session work into the projection of v2. The delivery owner moved it on 2026-12-26, for these reasons:

| | A pass of the v2 worker fills a table | The publisher reads GitHub |
| --- | --- | --- |
| Changes | A login, a migration, two routes, a worker pass and a second connection of the publisher: six pull requests in three projects | One reader in the publisher and three values of its chart |
| A fault | A fault of the worker can stop the review of each pull request | A fault stops the story, and the last story stays |
| Private text | The table can hold the row of a withheld issue | The facts are public before the publisher reads them |
| Credential | The token of the worker | None. One job of the cluster already reads the same API with no credential (`projects/hindsight/resources/bindings.py`) |
| The site | The same | The same: the fields of today are enough for the first slice |

The publisher stays a reader: it gets one more source and one private bucket for the facts that it read. The library of the charts has both parts: an egress peer with one exact host name, and a bucket with its own key.

## 8. What only Joe can decide

**Question 1. Which work does the story count after 15 December?** Decided by Joe on 2026-12-26: "Factory + sessions, GitHub facts" ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2498#comment-38445)).

- Each `HOME` issue that a merged pull request closes counts, whoever built it.
- For session work the page shows only what GitHub shows: the title of the pull request, its times and the issue key. No text of the tracker leaves it.
- The other choices were session work with its briefs, the work items of v2 only, and a closed history of v1.
- The publish rule holds as before: a withheld issue is absent also when a public pull request names it.
- A reading of the delivery owner, not a word of Joe: the story marks the origin of an issue, because GitHub shows the author of a pull request. A session PR joins no mean of review rounds and no first-pass rate.

Why it was Joe's: v1 published only the work of its own coders. Session work is another set of work.

**Question 2. May the story show the words of a v2 agent?** Not asked. The first choice holds until Joe answers.
1. *(Recommended)* Not yet. The times of the turns first. The last message of a turn later, after a security review of real samples.
2. Yes, the last message of a turn, as soon as P17 is ready.
3. Never. Times only.

Why it is Joe's: the decision for v1 was about another kind of text (section 6).

**Question 3. Does the story get the new kinds of data that v2 has?** Not asked. The first choice holds until Joe answers.
1. *(Recommended)* No, not in this delivery. The ticket excludes new fields.
2. Yes, merge queue events and check results. The contract already has both kinds of event, and no publisher ever wrote them.
3. Yes, and also the cost of a turn in dollars. This needs a new field.

**Question 4. Does the story get a storyboard agent again?** Not asked. The first choice holds until Joe answers.
1. *(Recommended)* Not in this delivery. The pages get sentences that the code calculates.
2. Yes. A new agent on the v2 platform writes the headline and the paragraphs of the story and of each project.

Why it is Joe's: it is a new project, and it puts the words of a model on a public page. The narrative of factory v1 is no switch: `narrative.enabled` is off, its harness image has had no release since 2026-12-23 (`44d00b71dc`), and HOME-2506 deletes it with factory v1.

**Question 5. Does an issue count that the board has as done, when a merged pull request only refers to it?** Not asked. The first choice holds until Joe answers.
1. *(Recommended)* Yes. The issue is shipped at the merge of the newest pull request that names it. The page shows the title of that pull request, and no text of the tracker.
2. No. The rule of question 1 stays, and the pages say in words why a week counts few issues (S64 of phase 3).

Why it is Joe's: the answer to question 1 says "each `HOME` issue that a merged pull request closes", and the state of an issue on the board is no fact of GitHub. What it would change: in the week of 14 December 128 pull requests of sessions merged, 73 referred to an issue and 3 said that they close one, so the story counts 2 issues for that week. How many more issues the rule gives is not counted yet.

**No other decision is open.** The plan has no destructive step: the v1 tables stay, and each switch goes back with one value. No statement of an existing invariant changes. HOME-2506 and HOME-2515 must keep the five v1 views, the database `factory_connector` and the login `factory_storyboard`, because the history of the story lives there. Both tickets have a note.

**An owner is missing.** No running program applies the migrations of `V1M/` (HOME-2506). P05 and P16 are migrations there, so each needs an owner of that schema before it starts.

## 9. Not verified

| What | Why |
| --- | --- |
| How many v2 work items exist, and how many merged | I read no live system. Git shows none on `main` by author name, and a squash merge can hide one |
| That the views, logins and rows in the database match the migrations | No live read |
| The size of the overlap "same issue in v1 and v2" | It needs both databases. P11 should log the count |
| That v1 started no work after the pause | From the commit of the switch, not from its rows |
| That the PRs of 13 December are absent from v1 | From the capture of 23 December in the facts report, and from git |
| The text of `result.json` and the transcripts of real turns | No bucket read. Section 6 is from the code |
| That GitHub still has the checks of old heads | No request. It matters only for the backfill of verdicts |
| How Codex and Claude count cached input in `usage.json` | The code copies the numbers of the CLI (`V2/turn-agent/runner.go:593-632`). I inferred the meaning |
| The SQL of section 4 | I did not run it. It is a sketch |
| P01 and P02 against live PostgreSQL | Their tests use SQLite. The branch `t3/storyboard-one-source` has both, with hosted tests |
| That 60 requests each hour are enough for a caller of GitHub with no credential | The limit counts for one address, and other callers of the cluster share it. The publisher asks at most four times each hour after its first fill |
| That the site at the production pin shows an issue with no opening event | Its validator accepts a story with 129 issues, 54 of them with no row of the connector. Its page code says "Merged D." for such an issue, shows the heading "Brief" over an empty body, and says on the Overview that the factory opened the pull request. The pages need a look after the switch, and the fit repairs both sentences |
| The intervals under load | The 44 minutes are the sum of the schedules. The 9 minutes are from `SB/README.md:203-212` |
