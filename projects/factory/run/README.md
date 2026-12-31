# factory-run

`factory-run` is the in-cluster Streamable HTTP MCP server for `HOME-928`. It gives authorized factory agents a fixed three-tool surface (`find_tools`, `run`, `call`) so prompt caches stay stable across turns.

## Tools

| Tool | Purpose |
| --- | --- |
| `find_tools(intent)` | Searches cached tool descriptors from the caller's allowlisted MCP endpoints and returns TypeScript stubs for `codemode.<tool>(args)`, plus `extract(text, fields)` / `decide(state, questions)` when `workers_ai` is on, and a worked browser-research example when `playwright` is bound. |
| `run(script)` | Creates a single-use `code-runner` gVisor fork child with `parent_actor` and `parent_actor_jwt` (`HOME-925`), resumes it, posts `{script, endpoints}` to `/run` through `atenet-router` (mTLS with P-384 podCertificate), deletes the child on exit, and returns output capped at 64 KiB. |
| `call(tool, args)` | Direct fallback for one MCP tool invocation when `run` fails. Resolves `tool` strictly against the caller's configured catalog and `tools_allowlist`, refusing any tool outside the caller's rights. |

## `POST /eval`

`POST /eval` runs one JavaScript or TypeScript script for a ServiceAccount instead of an actor (`HOME-928-2`). Bosun's `code_run` tool calls it. The flag `--eval-enabled` (`factoryRun.eval.enabled`) serves the path. Without it, the path answers 404, and the pod gets no Kubernetes API token.

```mermaid
flowchart TD
  C["Allowlisted ServiceAccount"] -->|"Bearer token, script, optional files"| A{"TokenReview and allowlist"}
  A -->|"refused"| R1["401 or 403"]
  A -->|"admitted"| S{"Free slot?"}
  S -->|"no"| R2["429, Retry-After: 5"]
  S -->|"yes"| N["Create child without parent"]
  N --> P["Create deny-all egress policy"]
  P -->|"any error"| D["Delete child"]
  P --> R["Resume child, run script"]
  R --> O["Answer"] --> D
```

- A **request** such as `{"script":"..."}` can hold up to 32 KiB of script in a 64 KiB body. An optional `files` array raises the body limit to 1 MiB. Unknown fields fail the request.
- Each **file** needs `name`, `media_type` and `bytes`. Up to four text files supply `text` (32 KiB each, 64 KiB total). For a prefix, set `truncated` and count only the bytes sent. Up to four images supply `width` and `height` when known. Images can include `base64` for up to 64 KiB of raw data each. Metadata covers images up to 3.75 MB each and 5 MB total.
- When the request includes `files`, QuickJS exposes the frozen array **`ATTACHMENTS`**. Each entry is frozen and uses `mediaType` for `media_type`. For example, `print(JSON.parse(ATTACHMENTS[0].text).length)` counts entries in an attached JSON array. Logs and traces record only the file count and total bytes for attachments. A script error with attachments returns a fixed message because it can quote a file.
- **Pictures:** A script can call the frozen function **`emit(kind, source)`** at most 4 times. The kind is `figure`, `svg`, `mermaid`, `vega-lite`, `table`, `html` or `gif`. The source is a string, or an object for `figure`, `vega-lite` and `table`. All sources of a run have at most 48,000 bytes together, because the child prints at most 64 KiB in all. `emit` throws a fixed error for a wrong kind, a wrong source or a reached limit. It sends each source in a frame of the printed text, marked with a random value that is new for each run. `factory-run` removes the frames from the output and draws nothing itself. Logs and traces hold the count and the bytes, and no source.
- **Answer (200):** `{"run_id", "output", "truncated"}` with at most 16 KiB of output, and `artifacts` (a list of `{"kind", "source"}`) when the script emitted any, or `{"run_id", "error"}` when the script failed or reached `--eval-timeout` (20 seconds).
- **Other answers:** 400, 401, 403, 405, 429, 502 and 503 have `{"error"}` with a fixed text.
- **Egress:** The child has an egress policy without rules, so `extract` and `decide` fail too. If the policy already exists or its creation fails, the child never starts.
- **Capacity:** `--eval-max-concurrent` (2) bounds the children of `/eval` in one pod. The slot is free after the delete call. The answer does not wait for that call.
- **Language:** The script runs in QuickJS without `Intl`, so it has no time zone names. Its clock is UTC.

## Tool flavours

A flavour is a named, reusable set of MCP endpoints, each with a fixed tool allowlist. One `run(script)` can chain the tools of every flavour that its caller has. Declare the flavour and bind it to an atespace in the factory chart values:

```yaml
factoryRun:
  flavors:
    docs:
      description: Public documentation search
      workers_ai: true
      endpoints:
        - name: docs
          url: https://docs.example.com/mcp # Streamable HTTP
          tools_allowlist: [search_docs]
          auth: none
          tools: # optional descriptors for find_tools
            - name: search_docs
              description: Search the public documentation.
              input_schema: { type: object, properties: { query: { type: string } } }
  callerFlavors:
    factory-r-homelab: [docs]
```

- **Composition:** Flavour endpoints come first, in the listed order. `workers_ai` is on if the caller or one of its flavours sets it. An atespace without a caller entry gets one.
- **Checks:** The render fails for an unknown flavour, an endpoint without `tools_allowlist`, or a duplicate endpoint or tool name. The caller isolation rules of the chart also apply to flavour endpoints.
- **Egress for `run`:** The child uses the egress rights of the invoking actor. That actor must have egress to each MCP server in its catalog, and a flavour does not grant it: the child connects to all of them before it starts the script, so one server without a rule stops each `run`. The chart refuses such an endpoint for the atespaces in `v2.factoryRun.allowedAtespaces`.
- **Egress for `find_tools` and `call`:** The `factory-run` pod connects itself. Its network policy admits only the servers that [`factory-run.yaml`](../chart/templates/factory-run.yaml) lists. For another server, `find_tools` uses the static `tools`, and `call` fails until that policy has a rule. If `tools` is absent, the chart sets it to the allowlisted names.

A catalog file can also hold `flavors` at the top level and `flavors: [<name>]` in a caller. `factory-run` resolves them at load time. The chart resolves `callerFlavors` itself and writes only callers.

## Security boundaries

- Every `/mcp` request requires a verified Substrate actor JWT (`actorjwt.Verifier`, audience `factory-run`, non-empty `ACTOR_JWT_ATESPACES`, rejects `worker-for-actor` tokens).
- Endpoint URLs and per-endpoint `tools_allowlist` come only from `--catalog-file` (operator-owned YAML or JSON), never from model arguments.
- `find_tools` caches descriptors per `(atespace, endpoint)` so one caller never sees another atespace's tools.
- `run` passes the caller's verified Bearer JWT only to `ateapi.CreateActor` (`parent_actor_jwt`, `debug_redact = true`) and never logs or traces token bytes or scripts.
- `call` bypasses the fork sandbox so it remains available when the fork pool is unavailable. Per-endpoint auth supports `none` (default, for unauthenticated MCPs such as `browser-mcp`), `forward_bearer`, or `bearer_file`.
