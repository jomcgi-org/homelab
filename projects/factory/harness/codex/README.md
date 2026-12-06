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

With `coderExplorer.enabled`, the actor gateway grants the internal
`explorer-reads` service. That proxy verifies upstream TLS, allows GET and
HEAD, and has port 443 egress to the three listed hosts. It forwards no caller
credentials. The binding needs no additional direct GitHub origin grants.
