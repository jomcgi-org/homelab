# factory-run

`factory-run` is the in-cluster Streamable HTTP MCP server for `HOME-928`. It gives authorized factory agents a fixed three-tool surface (`find_tools`, `run`, `call`) so prompt caches stay stable across turns.

## Tools

| Tool | Purpose |
| --- | --- |
| `find_tools(intent)` | Searches cached tool descriptors from the caller's allowlisted MCP endpoints and returns TypeScript stubs for `codemode.<tool>(args)`, plus `extract(text, fields)` / `decide(state, questions)` when `workers_ai` is on, and a worked browser-research example when `playwright` is bound. |
| `run(script)` | Creates a single-use `code-runner` gVisor fork child with `parent_actor` and `parent_actor_jwt` (`HOME-925`), resumes it, posts `{script, endpoints}` to `/run` through `atenet-router` (mTLS with P-384 podCertificate), deletes the child on exit, and returns output capped at 64 KiB. |
| `call(tool, args)` | Direct fallback for one MCP tool invocation when `run` fails. Resolves `tool` strictly against the caller's configured catalog and `tools_allowlist`, refusing any tool outside the caller's rights. |

## Security boundaries

- Every request requires a verified Substrate actor JWT (`actorjwt.Verifier`, audience `factory-run`, non-empty `ACTOR_JWT_ATESPACES`, rejects `worker-for-actor` tokens).
- Endpoint URLs and per-endpoint `tools_allowlist` come only from `--catalog-file` (operator-owned YAML or JSON), never from model arguments.
- `find_tools` caches descriptors per `(atespace, endpoint)` so one caller never sees another atespace's tools.
- `run` passes the caller's verified Bearer JWT only to `ateapi.CreateActor` (`parent_actor_jwt`, `debug_redact = true`) and never logs or traces token bytes or scripts.
- `call` bypasses the fork sandbox so it remains available when the fork pool is unavailable. Per-endpoint auth supports `none` (default, for unauthenticated MCPs such as `browser-mcp`), `forward_bearer`, or `bearer_file`.
