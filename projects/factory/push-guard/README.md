# Factory Git push receiver

The receiver image seeds a private bare repository from public homelab.
It serves Git push discovery and receive-pack for that repository. Its only
client is the worker `author-apply`. The network policy admits no other pod,
and the receiver checks the SPIFFE ID in the client certificate. The worker
also sends an installation token of the author App, and the receiver uses this
token only at GitHub.

The sandbox of a turn holds no GitHub credential. `author-apply` checks the
patch of a turn before it pushes
([publication](../v2-architecture.md#workitemworkflow)).

## Checks

The pre-receive hook permits only factory work branches. It checks every newly
reachable object: blobs, commits, trees and tags. A commit message or a file
name is as public as a file. The hook refuses an object larger than 1 MiB. It
compares every position of an object with the samples in a private index, and
it finds raw bytes, hex and base64, also across line wraps. The index holds
samples, so a pass does not prove that an object holds no copy. This scan is a
second control, because no v2 seed holds the protected files.

The receiver then pushes the accepted object IDs atomically with leases against
the GitHub refs it just read. If a branch advanced since staging advertised it,
the accepted tip must include the current GitHub tip. A concurrent update after
that read fails the lease.

PR CI tests normal pushes and rejections with a synthetic index
(`guard_test.py`). After a rollout, check that the receiver is ready.

## Private index

Generate the index privately from the pinned Bazel outputs for
`//bazel/tools/mandoline:mandoline` and `//bazel/tools/mandoline:layer`.
Run `pre-receive --index BINARY LAYER > index.json` under umask 077. Rebuild it
on every pin change. It contains short lookup prefixes. Keep the inputs and
index outside guest-writable storage and public repositories.

To change the index of the receiver:

1. From an authorized operator session, copy the new file to a temporary file
   under `/var/lib/factory-push-guard/indices/` on the volume of the receiver.
2. Rename it to `<sha256>.json` after the copy completes.
3. Set `pushGuard.indexSHA256` in reviewed values.

The seed container of a new pod waits for this file, and pushes stop until the
file is on the volume. The receiver verifies the digest before it listens.

## Parts of factory v1

`stage-discovery`, `release-discovery`, `check-discovery` and `canary.sh`
tested the push path of factory v1 through a kagent Agent. The cluster has no
kagent API now, so an operator cannot use them. PR CI still runs them with
fakes (`discovery_test.py`). They stay until HOME-2506 removes the CI checks
that name their receipt, `projects/factory/chart/files/push-discovery.json`.

The alerts `FactoryGuardedPushProbeFailed` and
`FactoryGuardedPushCleanupOverdue` read metrics of factory v1, so they cannot
fire (HOME-2513).
