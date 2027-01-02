# Home Manager architecture

Home Manager keeps one household's tasks, reminders, costs and calendar feed
at `home.jomcgi.dev`. One Go server serves the web app and the API, and one
PostgreSQL database holds all data. A chat assistant can change tasks through
the same rules as a person. It runs on the factory home cluster in the
namespace `home-manager`. The chart has zero replicas, so each control on this
page is `staged off` until the first rollout.

```mermaid
flowchart LR
  U["household browser<br/>(untrusted)"] -- "HTTPS, session cookie" --> E
  K["calendar app<br/>(untrusted, holds a feed token)"] -- "GET /cal/TOKEN.ics" --> E
  subgraph edge ["edge: holds the OIDC client secret"]
    E["Envoy Gateway"]
  end
  subgraph app ["home-manager: holds the database password"]
    S["Go server :8080"] -- "SQL :5432" --> P[("PostgreSQL")]
  end
  subgraph broker ["roam-broker: holds the OpenRouter key"]
    M["broker :8082, models only"]
  end
  E -- "verified X-Home-* headers" --> S
  S -- "POST /chat/completions" --> M
  M -- "HTTPS" --> O["openrouter.ai<br/>(answers are untrusted)"]
```

| Component | Role | Code | Pin | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- | --- |
| `cmd` | Process start, migrations, probes and shutdown | `projects/home-manager/cmd/home-manager` | Repository `go.mod` | None | Database password, from the environment |
| Server | API, task rules, undo, calendar feed and chat tools | `projects/home-manager/*.go` | Repository `go.mod` | Requests through the edge, model answers | Database password |
| `web` | The pages, as static files | `projects/home-manager/web` | `web/package.json` | Task text and model answers, shown as text | None. The edge owns the session cookie |
| `data` | PostgreSQL cluster, its network policy and its daily backup | `projects/home-manager/data` | `data/resources/database.yaml` | SQL from the server | Database password, backup bucket key |
| Model broker | Adds the provider key, limits the models | [`projects/roam/broker`](../roam/ARCHITECTURE.md) | Roam chart | Chat text and task text | OpenRouter key |

## Trust boundaries

| Boundary | Control |
| --- | --- |
| Internet to `/` | The edge asks Authentik for a sign-in and admits the groups `household` and `authentik Admins`. It writes `X-Home-User`, `X-Home-Name`, `X-Home-Email` and `X-Home-Groups` from the verified token |
| Internet to `/cal/` | No sign-in. The token in the path is the permission. The edge admits `GET` and `HEAD`, removes identity headers and limits the rate |
| Pod to pod | A Cilium policy lets only the edge Gateway reach port 8080. The server trusts `X-Home-*`, so this policy is part of the sign-in |
| Other site to API | The server refuses a change when `Origin` or `Sec-Fetch-Site` names another site, which includes another `jomcgi.dev` host |
| Server to network | Egress goes to DNS, its own database and the broker. There is no internet egress |
| Stored text to page | React writes text, never HTML. The content security policy permits no inline script or style |

The server returns 401 when `X-Home-User` is absent, empty or repeated.
Everyone in the household sees and changes the same data. Groups have no
further effect in the app.

## Data

The migrations in `migrations/` create the schema `home` at start. The server
records each applied file, so a restart repeats nothing.

| Table | Holds |
| --- | --- |
| `areas` | Rooms and topics. The first start adds a starter list |
| `tasks` | Title, area, status, urgency, impact, effort, cost range, actual cost, dates, recurrence, blocker and the next occurrence that its completion added (`spawned_task_id`) |
| `activity_log` | One row for each change: who, when, and the task before and after |
| `chat_messages` | The shared chat thread, with the change batch of each answer |
| `calendar_tokens` | Label, SHA-256 hash, creator, and the times it was made and revoked |
| `settings` | Two internal values: the starter-list mark and the current chat thread |
| `schema_migrations` | Names of applied migrations |

Money is a whole number of pence. Dates are calendar days in Europe/London.
A write and its activity row share one transaction, and an advisory lock puts
all writers in one line.

Undo restores only the fields that the change touched. If one of those fields
has a later change, undo returns 409 and changes nothing. It also returns 409
when the result is not a valid task, or when the change created something that
is already deleted. To undo a chat answer, the server reverses its whole batch,
newest change first, or none of it.

To complete a recurring task adds its next occurrence. To reopen the task, or to
undo the completion, takes that occurrence back:

```mermaid
stateDiagram-v2
  Open --> Done: complete, with the edits of the form
  Done --> Open: next one is unused, the server deletes it
  Done --> Open: next one is already deleted
  Done --> Done: 409, next one is changed or done, or another task waits for it
```

## AI broker boundary

```mermaid
sequenceDiagram
  participant P as Page
  participant S as Server
  participant B as roam-broker :8082
  participant D as PostgreSQL
  P->>S: message
  S->>D: read the current thread and its messages
  loop six tool rounds or fewer
    S->>B: thread, tool schemas (no key)
    B-->>S: answer or tool calls
    S->>D: check arguments, write task and activity
  end
  S->>D: save the message and the answer in that thread
  S-->>P: thread with its changes
```

The server has no provider key. The broker adds the key, permits only listed
models and asks the provider for no data collection. Port 8082 serves model
calls only: it has no MCP endpoint.

The model gets the chat thread, the areas and the tasks it asks for. Its eight
tools read or change tasks and areas. They go through the same validation as
the API, and each change has an activity row. Text in a task can mislead the
model, so the limit on damage is the tool set plus undo: no tool reads
calendar tokens, calls a URL or changes access.

A turn ends in five minutes or less, and each model call in 60 seconds or
less. The turn continues when the page closes. One turn or one start of a new
chat runs at a time, and that lock is in the process, so the server needs one
replica.

## Calendar capability

Calendar apps cannot sign in through Authentik, so a feed address carries its
own permission.

```mermaid
stateDiagram-v2
  [*] --> Active: a signed-in person makes a link
  Active --> Active: GET /cal/TOKEN.ics, the server compares hashes
  Active --> Revoked: a signed-in person revokes it
  Revoked --> [*]: 404, as for an unknown token
```

A token is 32 random bytes. The server shows it once and stores only its
SHA-256 hash, so a copy of the database opens no feed. A token reads the whole
feed: the title, dates, area, owner, effort and cost range of each open task
with a date. It opens no other address. A person who
has the address can read the feed until someone revokes the link.

## Priority

`insight.go` gives each open task a priority from 0 to 100 and the reasons for
it. Urgency, impact, near dates and quick wins add points. Blocked and waiting
tasks lose points. The pages and the model read the same value. The planner in
`web/src/planner.ts` picks the tasks with the highest total priority that fit
the time and the budget, at the highest cost of each estimate. It counts whole
minutes and pence. It keeps at most 5,000 sets of tasks at a time, and the page
says so when that limit can hide a better plan.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| First rollout at `home.jomcgi.dev` | No ticket yet | `staged off` behind the chart value `replicas: 0` |
