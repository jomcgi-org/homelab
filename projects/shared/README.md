# shared

Shared assets include the `factory-library` Helm chart and the `go/tokenbroker` Go packages.
[`design-system`](design-system/README.md) holds the house colour tokens, their gates and the files generated from them.

## go/tokenbroker

OAuth grant brokering, extracted from EmberVM's token broker so the factory
credential broker (#7817) can reuse it. EmberVM was deleted with the hub
(HOME-262); tag `hub-final` keeps its binary, HTTP server and authentik adapter.

| Package                  | Provides                                                                                 |
| ------------------------ | ---------------------------------------------------------------------------------------- |
| `provider`               | Device-flow `Adapter` and `Minter` interfaces, token types, `ErrInvalidGrant`, `ErrRefreshTokenReused` |
| `provider/codexchatgpt`  | Codex ChatGPT device login, code exchange, refresh, `/wham/usage` and `x-codex-*` quota header parsing |
| `broker`                 | Single-flight refresh, reused-token retry, `invalid_grant` login state, durable rotation |
| `store`                  | Kubernetes Secret grant store with newer-only writes, ConfigMap quota persistence        |
| `quota`                  | Quota observation store and read-time pacing                                             |
| `metrics`                | Refresh and quota metrics, `tokenbroker_*` by default                                    |

The defaults are EmberVM's: grant Secrets named `embervm-oauth-grant-<grant>`,
`tokenbroker_*` metrics, and refresh 5 minutes before expiry or at 7 days. A
consumer sets `store.SecretStore.NamePrefix`, `metrics.NewWithPrefix`
and `NewQuotaCollectorWithPrefix`, and `Broker.SetRefreshPolicy`; the factory
broker (`projects/factory/broker`), the only consumer, does.

Device logins carry a `login_id` and `login_generation` in their grant Secret.
Each login proposes the stored generation plus one; Kubernetes resourceVersion
checks serialize concurrent updates. When logins propose the same generation,
the first committed identity wins. Refresh preserves both fields and can only
advance rotation time within that identity. `login_at` is diagnostic and never
orders authorizations, so replica clock skew cannot discard a new login.
Retries retain their generation and adopt its durable winner, a later generation,
or a rotation of the retained login instead of replaying consumed credentials.
Legacy Secrets default to generation zero and advance on the next device login.
Grant storage requests have a 10-second deadline, including refresh and background
retries. Both login consoles offer a status check and persistence retry without
another device approval.
