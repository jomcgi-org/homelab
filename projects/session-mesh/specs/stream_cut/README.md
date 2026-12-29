# A cut cannot miss a forwarding stream

A worker can miss a cut if it checks the policy before it registers.
In both models, the worker registers first, then checks whether it can
forward.

## Slice 1 checks the shared registry

[`stream_cut.tla`](stream_cut.tla) follows the MESH-8 admission order in
[Mesh.StreamProxy](../../control/lib/mesh/stream_proxy.ex). If the listener
scans before the worker registers, the worker sees the change at admission.

```mermaid
sequenceDiagram
    participant Worker
    participant Registry
    participant Listener
    Worker->>Registry: Consume the grant and insert the stream
    Listener->>Registry: Publish expiry or a tombstone
    Worker->>Registry: Check the epoch, lease and tombstone
    alt Worker takes the row first
        Worker->>Registry: Abandon the stream
        Listener->>Registry: Scan finds no row
    else Listener takes the row first
        Listener->>Registry: Take the row and signal a cut
        Worker->>Registry: Drop finds no row
    end
```

Two workers can race for one of six grants and two handles. Each worker
owns one stream ID. A grant's `jti` indexes its immutable claims.
The listener can revoke one route, principal or tenant. Each scan takes
all matching rows in one step. A renewal after a lapse cuts old streams
before it opens the new lease. A live renewal leaves the epoch unchanged.

After a scan, no stream can forward under an old epoch or a matching
tombstone. Admission history detects a second use of a grant, even after
drop. Each handle has at most one registered owner. At every step the
model compares `charge_handle` lookup with the lease and stream history.

The witness requires a cut in the first lease and a successful lookup
of the same handle on a new stream after renewal. With
`read_before_write`, the worker checks authority before it inserts the
row. Expiry can finish its scan in between. The worker then forwards
under the old epoch and violates `NoZombieAfterLeaseExpiry`.

## Slice 2 checks the delay across the Unix socket

[`warm_fast_path.tla`](warm_fast_path.tla) models the proposed warm path in
[`libmesh_envoy.so`](../../envoy-module/README.md). A worker can still admit a
stream while the policy change waits in the queue.

```mermaid
sequenceDiagram
    participant B as BEAM EnvoyControl
    participant Q as Unix socket FIFO
    participant C as Envoy mesh_control
    participant W as Envoy workers
    B->>Q: Send a policy that denies principal 1
    W->>W: Register and admit under the old policy
    Q->>C: Deliver the policy
    C->>W: Publish the new policy
    C->>W: Scan slot 1 and cut the denied stream
    W->>W: Register another stream and check the new policy
    C->>W: Scan slot 2 and keep the allowed stream
```

BEAM sends a lease and a route with its epoch. It can send one policy
reload and one route or principal tombstone in either order. Envoy reads
one command at a time. It finishes both scan steps before the next read.
Workers can run between steps, and the scan can visit either slot first.

On a route hit, `BeginWarmOpen` inserts the row. `FinishWarmAdmit` checks
the local route, lease epoch, tombstones and policy. On a miss,
`ext_authz` issues one signed grant for principal 1. Either worker can
redeem it, even after a control message overtakes the response. The model
assumes a valid signature. It uses BEAM's send order for `issuedAt`.

- After a scan, no matching stream can still forward. A policy scan can
  cut only pairs the new policy denies. A handle lookup applies the new
  rules even while the scan runs.
- A local deadline, `Expire` or `Disconnect` ends the lease and cuts every
  registered stream. Socket loss also discards queued commands. Only
  `Expire` can precede a second lease in this model.
- `BoundedRevocation` checks that each affected stream eventually stops
  forwarding, including a stream admitted during delivery. It assumes
  weak fairness for the FIFO reader and scan. It sets no wall-clock limit.

The witness starts with two warm streams on one route. The reload cuts
principal 1 and leaves principal 2's handle open. With `stale_policy`,
the worker reads the old policy and delays insertion. The scan can pass
the empty slot. The late admission violates `NoZombieAfterAppliedPolicy`.

Run both models with `ci test -- //projects/session-mesh/specs/stream_cut/...`.
