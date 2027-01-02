# Temporal policy

This service answers Envoy v3 external authorization checks with Dogwood 1.3.0.
It keeps one ordered history on a persistent volume. Run one replica per history.

## Quickstart

From the repository root, run the tests and start a loopback server with the
[test bundle](fixtures). The image contains no policy bundle.

```bash
bazel test //projects/temporal-policy:policy_test //projects/temporal-policy:image_lock_test
bazel build //projects/temporal-policy:image
POLICY_DIR="$PWD/projects/temporal-policy/fixtures" DATA_DIR="$(mktemp -d)" bazel run //projects/temporal-policy:temporal-policy
```

## Inputs

### Send an event

Call `/envoy.service.auth.v3.Authorization/Check`. Put the event in
`CheckRequest.attributes.context_extensions`, a map of strings. The service
ignores other request attributes. The caller must derive the principal from
an authenticated identity and choose the kind from the operation it handles.
Keep both outside user control.

| Key | Value |
| --- | --- |
| `kind` | The exact action name in `events.json`. The bundle selects the mode. |
| `principal` | The stable, case-sensitive ID of a `Policy::Principal`. Omit surrounding whitespace and control characters. |
| `input.<name>` | One entry per input field. Send strings verbatim, signed 64-bit integers in decimal, and booleans as `true` or `false`. |

The fixture accepts these two kinds. Send a separate `SearchResult` for each
URL a search returns.

```json
{
  "attributes": {
    "context_extensions": {
      "kind": "SearchResult",
      "principal": "user-42",
      "input.url": "https://example.org/a"
    }
  }
}
```

| Kind | Dogwood event | Meaning of success |
| --- | --- | --- |
| `SearchResult` | `Policy::Action::"SearchResult"::history` | The service stored the URL. This grants no permission to fetch it. |
| `Fetch` | `Policy::Action::"Fetch"::request` | The principal may fetch this exact URL. The fixture requires a result in the last minute and allows two fetches per minute. |

Change only `kind` to `Fetch` to check that URL. The server uses a single
resource, `Policy::Service::"gateway"`. Each principal sees only its own events.

```mermaid
flowchart LR
    Check -->|validate| Kind
    Kind -->|request| Dogwood
    Kind -->|history| Store
    Dogwood -->|allow| Store
    Dogwood -->|deny or error| Deny
    Store -->|commit| OK
    Store -->|full or error| Deny
```

Read `CheckResponse.status.code` even when gRPC returns OK. Code 0 with
`ok_response` means success. Code 7 with `denied_response` means deny
(HTTP 403 by default). Treat a timeout, transport error or missing result as
a denial. A lost reply or failed sync after rename can leave a committed event.
Each retry is a new event.

### Supply a bundle

Mount these files together in `POLICY_DIR`. Restart to load a change.

| File | Contract |
| --- | --- |
| `schema.cedarschema` | Declare actions in namespace `Policy` for entities `Principal` and `Service`. Use a flat `context.input` record of `String`, `Long` and `Bool` fields. |
| `events.json` | List action names in the two arrays `request` and `history`. Include at least one request. Each listed action must exist and occur once. |
| `*.dw` | The service joins top-level files in filename order. Give each rule a unique `@id("...")`. The built-in Dogwood macros are available. |

The service derives `request` and `history` events from the action inputs.
It records the same input that the policy reads as `context.input`, and pins
`callerPrincipal` to the principal. A request sees itself in `count_within`.
Only allowed requests and accepted history events enter later windows.
Denied events do not count.

### Configure the process

| Environment variable | Default | Use |
| --- | --- | --- |
| `LISTEN_ADDR` | `127.0.0.1:9001` | IP and gRPC port. A non-loopback address requires mutual TLS. |
| `TLS_CERT`, `TLS_KEY`, `CLIENT_CA` | Unset | PEM paths for the server chain, private key and trusted client CA. Set all three together. |
| `POLICY_DIR` | `/etc/temporal-policy` | Read-only bundle directory. |
| `DATA_DIR` | `/var/lib/temporal-policy` | Private persistent directory writable by UID 65532. |
| `RETENTION_SECONDS` | `3600` | Maximum age for all events, including each principal's history. |
| `MAX_PER_PRINCIPAL` | `256` | Maximum live events for one principal, across kinds. |
| `MAX_EVENTS` | `4096` | Maximum live events for all principals. |
| `MAX_EVENT_BYTES` | `8192` | Maximum compact JSON bytes per stored event, including keys, server time and mode. |

## Operate

Use the same port and client credentials for `grpc.health.v1.Health/Check`.
The empty service name and `envoy.service.auth.v3.Authorization` report
`SERVING` after startup. Use a dedicated CA. All clients it signs can submit
events in either mode for any principal. Restart to rotate certificates.

One lock covers the server clock read, evaluation and durable write. The clock
uses Unix microseconds. The service scales Dogwood windows to the same unit.
It retains both endpoints of a window. Checks discard expired events before
evaluation. An idle service removes expired events every 30 seconds.

The writer locks `writer.lock` and replaces `history.json` by atomic rename.
Each accepted event rewrites the snapshot. Size the bounds for the volume’s
write rate and the caller’s timeout.
Use a filesystem with file locking and directory sync. Reserve space for
two snapshots, each up to `MAX_EVENTS * (MAX_EVENT_BYTES + 1) + 256` bytes.
The volume contains event values. Restrict access. Decision logs contain the
known kind, the outcome and determining or erroring policy IDs. An empty list
means no rule supplied an ID.

## Troubleshooting

| Symptom | Cause and action |
| --- | --- |
| Startup fails | Check the listener, certificates, positive bounds and bundle. Dogwood rejects invalid policies and nested windows whose combined horizon exceeds retention. |
| History fails to open | Check the writer lock, clock and snapshot. Restore the original volume if data is missing or unreadable. A smaller count bound must fit existing records. Increasing retention needs a complete history for the longer window. |
| Check denies | Check the action, principal and required inputs. Blank, unknown, mistyped, oversized or nonconforming fields fail closed. Policy errors and non-increasing event times also deny. |
| A count limit is full | Wait for expiry or raise the bound. The service refuses the new event and keeps every live record. |
| A write fails | The service denies further events. Repair the volume and restart. A failed cleanup stops the server. |
