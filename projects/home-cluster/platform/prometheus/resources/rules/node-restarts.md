# `node-restarts` alerts

| Alert | Fires when |
| --- | --- |
| `NodeRestarted` | A node started less than 30 min ago (warning). The message gives the restarts of the last 24 hours. It has no resolved message |

Prometheus reads no boot time. The rule uses the start of the two Cilium
containers that run on every node, `cilium-agent` and `cilium-envoy`. A node
counts as restarted when both started again in the same pods. An upgrade of
Cilium makes new pods, so it does not alert.

A second restart within 30 min sends no second message. A restart that ends
while Prometheus itself is away for more than 30 min sends none.

The page lists the commands that find the reason. A node that froze has no last
log line. The first server also records the kernel messages of the joining
servers (`factory-netconsole-recv.service`).
