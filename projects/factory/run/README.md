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
  C["Allowlisted ServiceAccount"] -->|"Bearer token, script"| A{"TokenReview and allowlist"}
  A -->|"refused"| R1["401 or 403"]
  A -->|"admitted"| S{"Free slot?"}
  S -->|"no"| R2["429, Retry-After: 5"]
  S -->|"yes"| N["Create child without parent"]
  N --> P["Create deny-all egress policy"]
  P -->|"any error"| D["Delete child"]
  P --> R["Resume child, run script"]
  R --> O["Answer"] --> D
```

- **Request:** `{"script": "..."}`, at most 32 KiB of script in a body of at most 64 KiB. Another field is an error.
- **Answer (200):** `{"run_id", "output", "truncated"}` with at most 16 KiB of output, or `{"run_id", "error"}` when the script failed or reached `--eval-timeout` (20 seconds).
- **Other answers:** 400, 401, 403, 405, 429, 502 and 503 have `{"error"}` with a fixed text.
- **Egress:** The child has an egress policy without rules, so `extract` and `decide` fail too. If the policy already exists or its creation fails, the child never starts.
- **Capacity:** `--eval-max-concurrent` (2) bounds the children of `/eval` in one pod. The slot is free after the delete call. The answer does not wait for that call.
- **Language:** The script runs in QuickJS without `Intl`, so it has no time zone names. Its clock is UTC.

## Security boundaries

- Every `/mcp` request requires a verified Substrate actor JWT (`actorjwt.Verifier`, audience `factory-run`, non-empty `ACTOR_JWT_ATESPACES`, rejects `worker-for-actor` tokens).
- Endpoint URLs and per-endpoint `tools_allowlist` come only from `--catalog-file` (operator-owned YAML or JSON), never from model arguments.
- `find_tools` caches descriptors per `(atespace, endpoint)` so one caller never sees another atespace's tools.
- `run` passes the caller's verified Bearer JWT only to `ateapi.CreateActor` (`parent_actor_jwt`, `debug_redact = true`) and never logs or traces token bytes or scripts.
- `call` bypasses the fork sandbox so it remains available when the fork pool is unavailable. Per-endpoint auth supports `none` (default, for unauthenticated MCPs such as `browser-mcp`), `forward_bearer`, or `bearer_file`.
