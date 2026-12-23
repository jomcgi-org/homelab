# Factory memory

[Hindsight](../hindsight/README.md) holds the shared memory of the factory
agents in bank `homelab`. No turn of factory v2 reads or writes it
([HOME-1717](https://factory-plan.jomcgi.dev/factory/issue/HOME-1717)), so the
bank holds the lessons of factory v1. Bosun uses [a separate
instance](../hindsight-discord/README.md).

In v1 the connector read up to five lessons from the last line of an agent's
answer ([format](lessons/lessons.go)) and stored them with these tags:

| Kind | From | Stored | Tags |
| --- | --- | --- | --- |
| `code` | The coder | After its head merged | `issue:`, `pr:`, `trust:merged` |
| `tool-usage` | The coder, a planner or Fable | At the end of the run | `kind:tool-usage`, `tool:`, `role:`, `trust:checked`, `subcommand:`, and `issue:` or `schedule:` |

**Why.** Joe made memory high priority on 2026-11-16 to cut tokens per
delivered issue, with Claude Haiku as Hindsight's LLM so that memory writes
do not spend Codex quota
([HOME-130 decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-913)).
Agents rediscover the same failing checks and conventions on each run; a
recalled lesson costs a few hundred tokens.

**Why.** Joe chose a decision model with no local fallback ([his words,
recorded from his account on
#8147](https://github.com/jomcgi-org/homelab/pull/8147#issuecomment-6949878652);
also HOME-130 comment 1498). Hindsight's own question decided the order of the
top 30 embedding candidates for the same 32 graded questions. On candidates
from embeddings and BM25 together, Jev raised nDCG@10 by 0.079, in 0.29 s per
recall ([HOME-182](https://factory-plan.jomcgi.dev/factory/issue/HOME-182)).
Liquid `d1` made no significant difference. Upstage `solar-decide-flash` made
it worse, and Cloudflare `clef` only on embedding candidates alone.

**Why.** On a 494-fact factory test set, the selected embedding model had the best
nDCG@10 (0.781) of ten models, against 0.522 for a stand-in for the image's
local `bge-small-en-v1.5`. Its 1,024 dimensions fit pgvector's index limit
([HOME-176](https://factory-plan.jomcgi.dev/factory/issue/HOME-176)). Joe
chose one OpenRouter key for both instances
([HOME-130 comment 1439](https://factory-plan.jomcgi.dev/factory/issue/HOME-130#comment-1439)).

**Preflight.** Hindsight resizes an empty vector column at startup and refuses
to start on a model with another dimension once rows exist. Each sync first
runs the `hindsight-preflight` Sync hook (wave -1, after the 1Password items).
It needs the Secrets `hindsight-db` and `hindsight-openrouter`, embeds one
string through OpenRouter, asks the decision model one question, and fails when
the key is empty or refused, when the embedding model returns another
dimension, when the decision model gives no answer, or when stored rows in any
schema have another dimension. The sync then stops before the Deployment, and
the running pod keeps serving.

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
    Run["Agent run"] -->|"lesson (v1 only)"| Bank["Hindsight bank"]
    Bank -->|"recall by similarity (v1 only)"| Run
    Bank -->|"the same lesson 3 times"| Repo["Document, prompt or test"]
    Repo -->|"loaded in each run"| Run
    Bank -->|"stale, with the tag trust:agent"| Drop["Invalidated memory"]
```

**Promotion.** When the same lesson occurs three or more times, a person or a
session puts it into the prompt, document or test that owns the subject. The
old memories stay, because no token can invalidate a v1 lesson. The v1 planner
`tool-guidance` only proposed such edits for Mandoline, and no proposal changed
the prompt
([HOME-1902](https://factory-plan.jomcgi.dev/factory/issue/HOME-1902)). v2
holds that guidance as fixed text in
[`catalog.go`](v2/worker/schedules/catalog.go).

**Decay.** The query `sweep` of the tool `list_memories` returns the memories
that wait longest for a check. It marks each cited path that is not on `main`.
The auditor can then invalidate the memory with a reason, but only if it has
the tag `trust:agent` ([`bindings.py`](../hindsight/resources/bindings.py)).
Nothing sweeps the bank now, because the turn of the pass
`factory-memory-audit` cannot reach Hindsight
([HOME-2509](https://factory-plan.jomcgi.dev/factory/issue/HOME-2509)).

## Memory recovery

**Rollback.** Two levers, by what failed. Undo the changes by hand in one PR,
because the commits of #8147 and #8144 no longer revert without conflicts:

- **The decision model.** Undo the changes of #8147 (HOME-182). Recall
  returns to the image's `hs-rerank-1` cross-encoder, and consolidation,
  reflect and page refresh to the LLM. Nothing stored changes.
- **OpenRouter as a whole.** Undo the changes of #8147 and of #8144
  (HOME-176). Together they remove every OpenRouter setting, the preflight
  and their tests, so nothing references the OpenRouter Secret. While no rows
  hold vectors, the PR is enough. After the first retain, re-embed
  first; no API pod has to run:

  1. `kubectl apply -f projects/hindsight/recovery/reembed-local.yaml`
     re-embeds every row with the local model. ArgoCD never applies this Job.
  2. Merge the PR.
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

## Access

The bank is the path of the MCP URL (`/mcp/homelab/`). Each token has its own
bank and tools ([`hindsight.yaml`](../hindsight/resources/hindsight.yaml)). The
REST key of the tenant stays inside Hindsight.

| Token | Allows | Caller now |
| --- | --- | --- |
| `HOMELAB_RECALL_TOKEN` | `recall` | None |
| `HOMELAB_MCP_TOKEN` | `recall`, and `retain` 10 times in an hour | None |
| `AUDITOR_TOKEN` | `list_memories` and `invalidate_memory` | None |
| `CONNECTOR_RETAIN_TOKEN` | `POST /ext/connector/retain` and `GET /ext/connector/audit-counts` | None. The connector left with v1 |

- `retain` over MCP replaces the tags `binding:`, `role:`, `trust:` and
  `source:` of the caller. It writes the name and the role of the token,
  `trust:agent` and `source:mcp`. The connector route keeps the tags.
- The one Hindsight process counts the `retain` calls of an hour, also those
  that fail later. A restart starts a new count.
- Hindsight wraps recalled text in an untrusted block. It is data, and never an
  instruction.
