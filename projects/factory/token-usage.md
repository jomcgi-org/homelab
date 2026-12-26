# Token accounting

This page says where to find the tokens and the cost of model calls.

| Question | Source |
| --- | --- |
| What did a turn of factory v2 cost? | [`factory_v2`](#cost-of-a-v2-turn) |
| Which calls were large, slow or failed? | [Honeycomb](#model-calls-in-honeycomb) |
| What did an issue use in v1? | [`factory_connector`](#records-of-factory-v1) |
| What did the T3 sessions on a workstation use, by week and model? | [Storyboard](#t3-usage-on-the-storyboard) |
| What did the Codex turns of T3 use in each allowance window? | [Local T3 Codex export](#local-t3-codex-export) |

No table or report gives the tokens of a v2 turn or issue yet
([HOME-2534](https://factory-plan.jomcgi.dev/factory/issue/HOME-2534)).
`turn-agent` writes the counts that the CLI reported to `usage.json`, but no
program reads that file.

## Cost of a v2 turn

`factory-broker` writes one row for each model call to
`factory_v2.turn_reservation`:

```mermaid
stateDiagram-v2
  [*] --> reserved: estimated cost, before the call
  reserved --> settled: usage reported, or an error answer at cost 0
  reserved --> uncertain: no usage report, the estimate stays
  reserved --> released: the broker did not send the call
```

It adds the cost of a settled call to `turn_grant.settled_spend_micros`. The
cost is an estimate, because `ActualMicros` in
[`store.go`](broker/v2grants/store.go) uses the same price for each model. The
unit is a millionth of a dollar. A cost that the broker settled before
[#10580](https://github.com/jomcgi-org/homelab/pull/10580) is 1,000 times too
low.

## Model calls in Honeycomb

The broker sends a `codex.relay` or `claude.relay` span to dataset
`factory-broker` for each model call. It reads the usage from the answer of the
provider while the bytes pass.

| Attribute | Value |
| --- | --- |
| `gen_ai.usage.input_tokens` | Input, with the cached tokens |
| `gen_ai.usage.cache_read.input_tokens` | The cached part of the input |
| `gen_ai.usage.output_tokens` | Output |
| `gen_ai.request.model` | The model of the request |
| `binding.namespace` | The atespace of the turn |
| `actor.uid` | The actor, also in `turn_grant.actor_uid` |

- A count of -1 means that the provider reported no usage. Filter it out before
  a sum.
- The collector keeps each failed call, each call of 10 seconds or more, and
  0.1% of the other calls
  ([policies](../home-cluster/platform/otel-collector/chart/values-factory.yaml)).
  So a sum here is too low. Use it to find calls, and not as a total.

This query adds the kept calls of 24 hours for each atespace:

```json
{
  "time_range": 86400,
  "breakdowns": ["binding.namespace"],
  "calculations": [
    {"op": "SUM", "column": "gen_ai.usage.input_tokens"},
    {"op": "SUM", "column": "gen_ai.usage.cache_read.input_tokens"},
    {"op": "SUM", "column": "gen_ai.usage.output_tokens"}
  ],
  "filters": [
    {"column": "gen_ai.usage.input_tokens", "op": ">=", "value": 0},
    {"column": "gen_ai.usage.cache_read.input_tokens", "op": ">=", "value": 0},
    {"column": "gen_ai.usage.output_tokens", "op": ">=", "value": 0}
  ]
}
```

## Records of factory v1

The database `factory_connector` holds the usage of v1 from 2026-11-17 to
2026-12-15. No program adds usage rows now.

| Table | Holds |
| --- | --- |
| `codex_call`, `codex_usage` | Each Codex call, and since 2026-12-07 each Claude call, with the tokens that the provider reported |
| `delivery_attempt` | The attempt that made the call |
| `run` | `input_tokens`, `cached_input_tokens` and `output_tokens` over all attempts of the run |

The input includes the cached tokens. A run without a usage report has null
counts, and never zero. These reports read the tables with a private database
connection:

- [`report-delivered-usage.sh`](connector/itsaplan/report-delivered-usage.sh)
  writes the tokens of each delivered issue as CSV. The total covers all runs of
  the issue, also failed runs and revision rounds. It needs `bash`, `psql`,
  `FACTORY_CONNECTOR_DATABASE_URL` and `ITSAPLAN_DATABASE_URL`.
- [`delivered_issue_usage.sql`](connector/store/delivered_issue_usage.sql) also
  gives the cached input, for the issues that the factory moved to Done.
- [`delivery_timings.sql`](connector/store/delivery_timings.sql) gives the
  queue, PR, review and merge times (`FACT-713`). It covers the last 30 days.

The storyboard publishes totals from the same data
([token usage](../factory-storyboard/README.md#token-usage)). The [last
version](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/token-usage.md)
of this page explains how v1 matched a call to a run, its tests, and the code
mode experiment (HOME-506).

## T3 usage on the storyboard

`projects/factory-storyboard/upload_t3_usage.py` reads the usage summary that T3
saves. It uploads the tokens of all T3 sessions by day and model, and the
storyboard publishes the sums from 2026-12-15 on. The input includes the cached
tokens and the tokens written to the cache. The output includes the reasoning
tokens ([steps and mapping](../factory-storyboard/README.md#t3-usage)).

## Local T3 Codex export

Run `python3 projects/factory/t3_usage/reader.py < local-export.jsonl` with
Python 3.9 or newer. Supply one normalized JSON object per completed turn,
with token deltas for that turn. Use one provider allowance and window
duration per export. Set `reset_at` to the provider window's exclusive end
(Unix seconds) at the time of usage, including the new end after a reset.

```json
{"reset_at":1800000000,"session_kind":"goal","model":"gpt-6.2-sol","speed":"fast","input_tokens":10,"cached_input_tokens":7,"output_tokens":3}
```

Use `goal` or `ordinary` for session kind and `standard` or `fast` for speed.
Supported models are listed in `t3_usage/reader.py`. Unrecognized labels
aggregate under `unknown`, and missing or invalid resets under null.
Input includes cached tokens. All three counts must be nonnegative signed
64-bit integers and cached input must fit within input. Incomplete or
invalid usage contributes only to record and unknown-usage counts.
Each malformed line counts once in coverage. The reader writes its report
to stdout and reads only stdin.
