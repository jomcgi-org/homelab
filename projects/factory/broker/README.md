# Broker operations and factory identities

## Git credentials

Both brokers check the mounted App ID against the configured ID before minting.
The author broker rotates the coder's repository token in its binding namespace.
The review broker rotates the reviewer's and planner's read-only git credentials.
These Secret writes use the same binding list as the admission policy. RBAC can
restrict updates by Secret name, but a create permission covers the resource
type. Admission checks the broker identity, target namespace, Secret name and
type on writes. [Admission policy](../chart/templates/broker-admission.yaml)

The reviewer dispatcher obtains its installation token through
`/github/reviewer-token`. PR comment operations use `/github/reviewer-comments`
so the comment credential stays inside the review broker. Deploy values enable
`commentContentsWrite` for resolving threads. The reviewer and planner actors
receive only the git credential. [Review broker](../chart/templates/review-broker.yaml)
and [deployment values](../deploy/values.yaml)

When GitHub refuses a call, the log has the request, the HTTP status and
GitHub's error type, such as `FORBIDDEN`. It leaves out GitHub's message,
which can quote the comment.

## Model access and task pins

The author broker reuses the Codex
OAuth code in `projects/shared/go/tokenbroker`, with the grant Secret prefix
(`factory-broker-grant-`), metric prefix (`factory_broker_`) and refresh
window configured per consumer. No Lease: grant
writes are newer-only and a `refresh_token_reused` answer rereads the Secret
and retries once, using a newer durable grant when available. Repeated reuse
stops further provider calls for that token and exposes `refresh_blocked` in
the grant state metric and admin responses. Valid cached access tokens remain
usable. The operator can await a pending writer or complete a new device login
if the replacement was lost. Storage reads cannot distinguish a lost rotation
from a successful rotation whose writes keep failing, so elapsed time never
promotes this state to `login_required`. Relay failures remain recoverable 503s
without causing the connector to persist a credential block. A newer stored
grant with a different refresh token or a completed device login clears the
reuse state, even after a prolonged persistence failure.

The Codex and Claude relays authenticate the actor before using the provider
credential. For a task pin, the author broker instead forwards the actor token
to the dispatcher selected by namespace. The dispatcher verifies the token
again and looks up the main commit recorded for the actor's active task.
[Actor verification and owner lookup](../taskpin/http.go)

A v2 call reserves a call slot and its estimated cost in `factory_v2` before it
goes to the provider, and settles both when it ends. If Postgres does not answer
within a few seconds, the call ends with a 503. The broker settles in the
background what Postgres did not confirm, for up to one hour. After SIGTERM,
open calls get 18 seconds to finish. The broker then cuts them, so that they
settle before it stops. [Settlement](v2grants/settle.go)
