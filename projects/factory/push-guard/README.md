# Factory Git push receiver

The receiver image seeds a private bare repository from public homelab.
It serves Git push discovery and receive-pack for that repository. The
Substrate gateway authenticates the binding and presents its pod identity
certificate. The receiver sends the injected binding credential only to
GitHub. The pre-receive hook permits only factory work branches.

Generate the index privately from the pinned Bazel outputs for
`//bazel/tools/mandoline:mandoline` and `//bazel/tools/mandoline:layer`.
Run `pre-receive --index BINARY LAYER > index.json` under umask 077 and set
`MANDOLINE_INDEX` to the resulting private file. Rebuild it on every pin
change. It contains short lookup prefixes. Keep the inputs and index
outside guest-writable storage and public repositories.

The receiver checks every newly reachable blob, then pushes the accepted
object IDs atomically with leases against the GitHub refs it just read. If a
branch advanced since staging advertised it, the accepted tip must include
the current GitHub tip. A concurrent update after that read fails the lease.
A receiver-owned `PUSH_SIZE_ALLOWLIST` can name a file of SHA-256 digests
exempt from the 1 MiB size limit. Content checks still apply. The scanner
samples 192 bytes every 16 KiB and recognizes raw bytes, hex, and standard
or URL-safe base64 across split alignments and line wraps. Other transforms
and fragments between samples can escape recognition.

Before enabling the private coder image, route coder writes exclusively
through the trusted receiver and remove direct GitHub write authentication
from the sandbox egress policy. Verify rejection and acceptance from that
binding using a synthetic private reference and harmless push fixtures.

After CI publishes the image and chart, set `pushGuard.enabled`,
`pushGuard.image.digest` and `pushGuard.indexSHA256` in reviewed values.
The seed container waits for the private index. From an authorized operator
session, copy it to a temporary file under
`/var/lib/factory-push-guard/indices/` on the receiver's volume. Rename it to
`<sha256>.json` after the copy completes. The receiver verifies that digest
before it listens.

Keep the shared homelab binding on its working revision. Stage the candidate
Git configuration and receiver-scoped egress credential policy for an isolated
guarded canary coder. Wait for the gateway and receiver deployments and the wave-5 Job. On fresh installs provision the receiver's
image pull secret and pinned index first. From the operator session run:

```sh
projects/factory/push-guard/release-discovery "$gateway_revision" "$receiver_revision" "$gateway_config" "$receiver_image" "$index_sha256" "$receiver_url" "$gate_job" -- "${canary_exec[@]}"
```

Supply the two expected Kubernetes Deployment rollout revision numbers recorded
when staging the candidate. Use the content-hashed config volume name from the candidate gateway render
and the full digest-pinned receiver image and index from the candidate factory
render. Set `receiver_url` to the homelab repository URL on the receiver origin
from the candidate github-git EgressPolicy. Supply a command prefix
that executes its arguments in the isolated coder checkout. The operator needs
read access to both Deployments. The wrapper checks that all desired replicas
are updated, available and Ready with the expected settings before and after both probes. It runs receive-pack discovery followed by
`canary.sh` in the same coder. The write canary creates a temporary branch,
verifies its tip on GitHub and deletes it through the receiver. The wrapper
emits the revision JSON only after both commands succeed on stable revisions.
Record that JSON and successful exit in the rollout review. Argo CD then
syncs the shared Git rewrite and egress policy after the Job completes.

On failure, hold promotion and inspect the gateway and receiver logs. If a
canary branch remains, verify its tip before deleting it.

Use a synthetic index and harmless fixtures to verify normal pushes and
rejections from the active coder binding. Switch the index pin to the
production index and verify the new receiver is Ready before selecting the
private coder image.

For a guarded shared binding, Argo CD waits at wave 5 after the receiver
rollout. Set `gate_job` to the Job name in the candidate render. Its name
covers the coder Harness, Git policy and receiver pins. The operator needs
read access to that Job and ConfigMap write access in factory-r-homelab.
After the probes the wrapper publishes the revision snapshot and Job UID
in the Job's same-named ConfigMap. Its completion releases wave 6.
Reverting leaves the operator-created receipt behind. A recreated Job has
a fresh UID and requires another probe. Remove obsolete receipts on cleanup.
