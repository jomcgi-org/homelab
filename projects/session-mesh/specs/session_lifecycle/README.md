# A reply survives a session handoff

[Mesh.Session](../../control/lib/mesh/session.ex) keeps a pending ask and
the hash of an earlier reply. The model starts with both on node 1.
Node 2 can race for ownership. Node 3 can adopt the winner during drain.

```mermaid
stateDiagram-v2
    attached --> parked: Stream closes or actor parks with an empty inbox
    parked --> attached: Same actor reattaches
    attached --> superseded: Peer wins
    parked --> superseded: Peer wins
    attached --> draining: Target adopts snapshot
    parked --> draining: Target adopts snapshot
    superseded --> stopped: Grace ends
    draining --> stopped: Grace ends
```

The highest external session epoch wins. At equal epochs, an attached
session beats a parked session. The higher node number breaks a tie.
Each node has at most one candidate for the actor.

The model checks two epochs and two payload hashes. A caller can keep
a stale PID across both transfers. It can follow three redirects.
The zero-hop case represents a caller that spent its redirect budget earlier.
The model excludes the separate message hop limit and the suspend timers.
The [self-park tests](../../control/test/mesh/self_park_test.exs) cover both.

For MESH-9, [ReplyToken](../../control/lib/mesh/reply_token.ex) binds
both durable actor UIDs. The first reply and its exact retry return 200.
A different UID or a changed payload on retry returns 404.
The model assumes valid lifetimes, mailbox space and a single tenant.
It treats adoption and election transfer as atomic. It excludes lost
casts, stale announcements and the interval before a snapshot arrives.

The witness requires a pending ask at drain and a reply on the new owner.
The parked owner accepts an exact retry after the source stops.
The delivery count stays at one. The `no_handoff` case clears
the source without copying its maps. `NoLostPendingAskOnDrain` must fail.
The [three-node test](../../control/test/mesh/cluster_3node_test.exs)
exercises the live processes.
