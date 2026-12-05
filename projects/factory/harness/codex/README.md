# Explorer egress

`offload` starts Pi in a network namespace with only loopback. Its local HTTP
proxy listens on 127.0.0.1:18080 and crosses the namespace boundary through a
private Unix socket. Use origin-relative paths on that listener:

| Method    | Local path                      | Destination                            |
| --------- | ------------------------------- | -------------------------------------- |
| POST      | /chat/completions               | FACTORY_EXPLORER_URL/chat/completions  |
| GET, HEAD | /github.com/path                | https://github.com/path                |
| GET, HEAD | /api.github.com/path            | https://api.github.com/path            |
| GET, HEAD | /raw.githubusercontent.com/path | https://raw.githubusercontent.com/path |

For example, read repository metadata with
`curl http://127.0.0.1:18080/api.github.com/repos/jomcgi-org/homelab`.
The host process checks each request, returns 403 for refused routes and logs
refusals without request bodies. The checkout is read-only at /checkout.
Changes under /work go into a temporary overlay discarded when Pi exits.

On Substrate, the relay runs inside the actor. Its outbound connections use
the actor's atunnel path to the egress gateway. Each upstream origin needs a
grant on that path. The factory binding's `github-git` policy covers
`github.com`. The binding lacks grants for `api.github.com` and
`raw.githubusercontent.com`. Those two routes require a separately scoped
egress grant before enabling the explorer.
