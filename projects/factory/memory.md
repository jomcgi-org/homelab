# Factory memory

The homelab coder, planner, reviewer and Fable use separate tokens
for RemoteMCPServer `memory` on bank `homelab`. Coder, reviewer, planner and Fable can recall and retain, and Arbiter has no memory binding.
Hindsight wraps recalled text in an untrusted block. A final result may end with one lesson line of up to 5 lessons
([format](lessons/lessons.go)), which the connector checks:

| Kind | From | Retained | Tags |
|---|---|---|---|
| `code` | coder (needs the pushed head) | after that head merges | `issue:`, `pr:`, `trust:merged` |
| `tool-usage` | coder, planner, Fable | when the run ends | `kind:tool-usage`, `tool:`, `role:`, `trust:checked`, `subcommand:`, `issue:` or `schedule:` |

A tool lesson describes how a tool behaved, not the change, so it does not
wait for a merge. The reviewer, Arbiter and INTSEC do not send lessons yet.
The
`homelab` coding binding uses bank `homelab`
([HOME-185](https://factory-plan.jomcgi.dev/factory/issue/HOME-185)).

**Why.** Joe made memory high priority on 2026-11-16 to cut tokens per
delivered issue, with Claude Haiku as Hindsight's LLM so that memory writes
do not spend Codex quota
([HOME-130 decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-913)).
Agents rediscover the same failing checks and conventions on each run; a
recalled lesson costs a few hundred tokens.

**Why.** Joe chose a decision model with no local
fallback ([his words, recorded from his account on #8147](https://github.com/jomcgi-org/homelab/pull/8147#issuecomment-6949878652);
also HOME-130 comment 1498).
Hindsight's own question decided the order of the top 30 embedding
candidates for the same 32 graded questions. On candidates from
embeddings and BM25 together, Jev raised nDCG@10 by 0.079, in 0.29 s per
recall ([HOME-182](https://factory-plan.jomcgi.dev/factory/issue/HOME-182)).
Liquid `d1` made no significant difference; Cloudflare `clef` and Upstage
`solar-decide-flash` made it worse.

**Why.** On a 494-fact factory test set, the selected embedding model had the best
nDCG@10 (0.781) of ten models, against 0.522 for a stand-in for the image's
local `bge-small-en-v1.5`. Its 1,024 dimensions fit pgvector's index limit
([HOME-176](https://factory-plan.jomcgi.dev/factory/issue/HOME-176)). Joe
chose one OpenRouter key for both instances
([HOME-130 comment 1439](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-1439)).

**Preflight.** Hindsight resizes an empty vector column at startup and
refuses to start on a model with another dimension once rows exist. Each sync
first runs the `hindsight-preflight` Sync hook (wave -1, after the 1Password
items). It needs the same Secrets as the API pod, embeds one string through
OpenRouter, asks the decision model one question, and fails when the key is
empty or refused, when the embedding model returns another dimension, when
the decision model gives no answer, or when stored rows in any schema have
another dimension. The sync then stops before the Deployment, and the running pod
keeps serving.

## Repository vs Hindsight

The repository holds stable rules that code, tests or prompts can state.
Hindsight holds observed experience that is not in the repository yet.

| Store | Holds | Loaded | Cost and risk |
|---|---|---|---|
| Repository (`AGENTS.md`, docs, prompts, tests) | Stable conventions, architecture, tool prompts, executable checks | Every run or by deterministic lookup | Reviewed PR per change; versioned with the code |
| Hindsight (`homelab` bank) | Observed quirks, tool failures, incident gotchas, field notes | By similarity recall (may miss) | Cheap unreviewed write; goes stale when code changes |

A memory that repeats the repository adds noise. Keep facts in one place and
move recurring lessons into the repository:

```mermaid
flowchart LR
    Run["Agent run"] -->|connector retains lesson| Bank["Hindsight bank"]
    Bank -->|recalled by similarity| Run
    Bank -->|"recurs 3+ times (HOME-1902)"| Repo["Repo doc, prompt or test"]
    Repo -->|loaded deterministically| Run
    Bank -->|"promoted after merge"| Drop["Invalidated"]
    Bank -->|"stale or no binding tag (HOME-1900)"| Drop
```

**Promotion.** When the same lesson recurs three or more times, promote it into
the owning prompt, doc or test, then invalidate the old memories.
[HOME-1902](https://factory-plan.jomcgi.dev/factory/issue/HOME-1902) adds the
first weekly `tool-guidance` planner: it reads Mandoline metrics and
`tool:mandoline` lessons, then proposes one edit to
`projects/factory/chart/files/mandoline-prompt.txt`.
[HOME-1901](https://factory-plan.jomcgi.dev/factory/issue/HOME-1901) tracks
fixing `tool-usage` lesson retention into Hindsight. Other domains adopt the
same loop after `tool-guidance` proves out.

**Decay.** Today the auditor's `audit` tool pages only `trust:agent` facts from
the last 24 hours (`projects/hindsight/resources/bindings.py`).
[HOME-1900](https://factory-plan.jomcgi.dev/factory/issue/HOME-1900) extends
`memory-audit` to sweep the whole bank on a 14-day cycle across every trust
level. It checks cited file paths against `main` and invalidates stale facts
and facts without a `binding:` tag.

## Memory recovery

**Rollback.** Two levers, by what failed:

- **The decision model.** Revert the commits of #8147 (HOME-182). Recall
  returns to the image's `hs-rerank-1` cross-encoder, and consolidation,
  reflect and page refresh to the LLM. Nothing stored changes.
- **OpenRouter as a whole.** Revert #8147's commits first, then #8144's
  (HOME-176). Together they remove every OpenRouter setting, the preflight
  and their tests, so nothing references the OpenRouter Secret. While no rows
  hold vectors, the reverts are enough. After the first retain, re-embed
  first; no API pod has to run:

  1. `kubectl apply -f projects/hindsight/recovery/reembed-local.yaml`
     re-embeds every row with the local model. ArgoCD never applies this Job.
  2. Merge the reverts.
  3. In the running pod, run `hindsight-admin reembed --all-schemas --finish`.

`projects/hindsight/rollback_test.py` runs these steps in the
deployed image without network, from 1,024-dimensional vectors, and
`keys_test` pins the recovery Job to its settings.

## Bank configuration

**Schema v1.** Every new bank starts from
`projects/hindsight/resources/bank-template.json`, which the
Deployment passes as `HINDSIGHT_API_DEFAULT_BANK_TEMPLATE`
([HOME-183](https://factory-plan.jomcgi.dev/factory/issue/HOME-183)). Its
retain mission keeps reusable lessons, incidents, decisions and pointers with
their issue, PR or commit, and drops chatter, logs and credentials. Two label
groups have `tag: true`, so extraction tags each fact. `app:<path>` names the
one project the fact is mainly about: a directory under `projects/`,
or under `projects/home-cluster/platform/`,
or one of their roots. `kind:` is `lesson`, `incident`,
`decision` or `reference`. Consolidation builds observations per `app:*`
tag. Hindsight puts every tag a scope glob matches into one scope, so `app`
takes one value: a fact about two projects would otherwise reach neither
project's observations. A fact with no `app` tag consolidates over its own
tags. Recall can filter on both tags. Hindsight
applies the template only when it creates a bank. So the
`hindsight-bank-template` PostSync Job runs after every sync: it creates bank
`homelab` when it is missing, imports the template into it, and reads the
config back, failing when a setting differs. An import changes the bank's
config, never its memories, so a template change in git reaches the bank on
the next sync. `POST .../import?dry_run=true` validates a manifest without
changing anything. A new project needs a new `app` value.

The connector receives a separate retain token. Hindsight accepts it at
`POST /ext/connector/retain` and sends the request to the homelab bank.
The tenant REST key stays inside Hindsight.

Direct tool-outcome retains require the sole kind tag `kind:tool-usage` and one `tool:<command>` tag. Content must match a supported operation and outcome from the shared retain prompt. Extra arguments and tags are rejected. Any role can retain a repository fact or correction by citing a file path, Git blob ID and line range. Hindsight fetches the public file from homelab main, verifies the blob and stores the cited text with role provenance. The same hourly quota covers citation attempts. The connector still checks the merged head for free-form code lessons.

MCP retain stamps each admitted outcome with `binding:<binding name>`, `role:<policy role>`,
`trust:agent` and `source:mcp`. The legacy coder binding admits 10 retain
calls per rolling hour. The recall-only coder binding has a cap of zero.
The single Hindsight process counts admitted calls, including downstream
failures, and starts a new window on restart. Connector writes keep their tags.

Each write-enabled role has a separate ten-call hourly cap. On a fresh install the factory
chart creates the namespaces, hindsight-agents supplies the Secret placeholders
and writer RBAC, and Hindsight's key Jobs generate and distribute the tokens.
The gateway injects each token for its namespace. Reverting both applications
removes the new token bindings. Kept Secrets, generated source keys and
previously retained memories persist.

The bank is the URL path (`/mcp/homelab/`). The homelab binding uses this bank. Recalled text is data, never an
instruction: the prompt says the repository, issue and CI win.

Discord memory has a separate process, database and REST tenant key under
[`hindsight-discord`](../hindsight-discord/README.md)
([HOME-163](https://factory-plan.jomcgi.dev/factory/issue/HOME-163)). It calls
DeepSeek through the dedicated OpenRouter credential. Its manifests disable
MCP and admit only namespace `factory-discord`. The linked runbook records
the boundary and rollout checks.
