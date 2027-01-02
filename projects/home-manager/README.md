# Home Manager

The shared list of household tasks, reminders and renovation costs at
`home.jomcgi.dev`. It links to Home Assistant at `ha.jomcgi.dev`.
Design and reasons: [ARCHITECTURE.md](ARCHITECTURE.md).

```mermaid
flowchart LR
  B["browser"] -- "HTTPS" --> E["edge: Authentik sign-in,<br/>household or administrators"]
  C["calendar app"] -- "GET /cal/TOKEN.ics" --> E
  E -- "X-Home-* headers" --> H["home-manager :8080"]
  H -- "SQL" --> P[("PostgreSQL")]
  H -- "chat completions" --> R["roam-broker :8082"]
  R -- "provider key" --> O["openrouter.ai"]
```

## Quickstart

Run these from `projects/home-manager/`. `web/dist` comes from the Vite build.

```bash
go test ./...                                   # rules, API and chat, in memory
(cd web && pnpm test && pnpm typecheck && pnpm build)
DATABASE_URL="postgres://USER@127.0.0.1/DATABASE" WEB_DIR=web/dist \
  PUBLIC_BASE_URL=http://localhost:5173 go run ./cmd/home-manager
(cd web && pnpm dev)                            # http://localhost:5173
```

The server refuses an API call without `X-Home-User`. `pnpm dev` adds
development identity headers, so use the Vite address and keep both ports
private.

To run the store tests on PostgreSQL too, set
`HOME_MANAGER_TEST_DATABASE_URL`. **The tests drop the schema `home` in that
database.** Use an empty one.

## Inputs

| Input | Where it comes from | Used for |
| --- | --- | --- |
| `DATABASE_URL` | Secret `home-manager-app`, key `uri`, from CloudNativePG | All data. The server stops without it |
| `LLM_BROKER_URL` | Chart value `llmBrokerUrl` | Chat. Empty turns chat off |
| `LLM_MODEL` | Chart value `llmModel` | The model the broker calls |
| `PUBLIC_BASE_URL` | Chart value `publicBaseUrl` | Calendar links and the check for requests from other sites |
| `HOME_ASSISTANT_URL` | Chart value `homeAssistantUrl` | The link on the home page |
| `LISTEN_ADDR`, `PROBE_ADDR`, `WEB_DIR` | Chart template | Ports 8080 and 9090, and the built web files |

## Operate

### Check

1. Read `/healthz` on port 9090. It answers when the process runs.
2. Read `/readyz` on port 9090. It answers 200 when the database does.

### Replace a calendar link

1. On the Reminders page, revoke the old link. Its address then returns 404.
2. Make a new link and copy it. The page shows it once.

### Undo a change

1. Open the activity list on the home page, or the change list under a chat
   answer.
2. Select **Undo**. If someone changed the same field later, the server
   refuses and keeps the later value.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `/readyz` returns 503 | PostgreSQL does not answer, or a migration fails | Read the server log. The server tries the migration again every 3 seconds |
| Each API call returns 401 | The request has no `X-Home-User` | Use the edge address. In development, use the Vite address |
| A change returns 403 | The browser address differs from `PUBLIC_BASE_URL` | Correct the value |
| Chat says Claude is still working on a message | One turn runs at a time | Wait. A turn ends in five minutes or less |
| Chat says Claude did not answer | The broker or its provider failed | Read `chat model call failed` in the server log, then the broker log |
