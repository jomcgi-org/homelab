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

The receiver checks every newly reachable object: blobs, commits, trees and
tags. A commit message or a file name is as public as a file. An object larger
than 1 MiB is refused. The receiver then pushes the accepted object IDs
atomically with leases against the GitHub refs it just read. If a branch
advanced since staging advertised it, the accepted tip must include the current
GitHub tip. A concurrent update after that read fails the lease. The scanner
samples 192 bytes every 16 KiB and recognizes raw bytes, hex, and standard or
URL-safe base64 across split alignments and line wraps. Three things can escape
recognition: other transforms, fragments between samples, and text that a file
path splits at each `/`.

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

Use a synthetic index and harmless fixtures to verify normal pushes and
rejections. Switch to the production index and verify receiver readiness
before selecting the private coder image.

Stage proposed binding changes from their reviewed checkout before merging them.
The receiver and gateway must already serve the candidate revisions. Roll their
changes separately while retaining the working binding. On first install,
provision the receiver pull secret and pinned index, the homelab WorkerPool,
ModelConfig, Git secret and non-Git egress policies before starting the actor.

```sh
helm template factory projects/factory/chart -n kagent -f projects/factory/deploy/values.yaml > render.yaml
projects/factory/push-guard/stage-discovery < render.yaml > candidate.json
kubectl apply -f candidate.json
```

Start a fresh coder session on the Agent named in candidate.json, with the
reviewed checkout and both probe scripts. The staged Agent uses the same pool
and model, its own Harness and its own receiver-scoped Git policy. The delivery
owner runs the following with a command prefix that executes arguments in this
session and with read access to the candidate objects and both Deployments.

```sh
projects/factory/push-guard/release-discovery "$gateway_revision" "$receiver_revision" "$gateway_config" "$receiver_image" "$index_sha256" "$receiver_url" render.yaml -- "${canary_exec[@]}" > receipt.json
```

Use the rollout revision numbers, gateway config volume's ConfigMap name,
full receiver image, index digest and receiver repository URL from the staged
rollout. Before the first promotion, the delivery owner enrolls an Ed25519
public key through a separate reviewed PR. In `projects/factory/chart/files`,
create a file named `push-discovery.pem` containing the public key. Keep the private key in the operator context. Review
promotions against the key already enrolled on main.

After the wrapper exits successfully, format receipt.json with Prettier,
then sign those exact bytes on the operator host:

```sh
openssl pkeyutl -sign -rawin -inkey "$operator_key" -in receipt.json -out receipt.sig &&
  openssl base64 -A -in receipt.sig -out projects/factory/chart/files/push-discovery.sig
```

Copy receipt.json to
`projects/factory/chart/files/push-discovery.json` in the binding promotion PR.
Review the receipt against the operator run. The chart regression checks the
operator signature, binding digest and probe outcomes. PR CI compares the
verification key with the key blob on fetched main. A gateway or receiver
prerequisite can roll with the existing binding and receipt. A changed binding
requires a matching receipt. On a receipt change, PR CI compares the receiver
pins and the mounted gateway ConfigMap name against the proposed renders. The initial entry records the
existing main configuration. Ordinary Argo syncs require no receipt Job. With guarded pushes enabled, the connector polls the factory Application for a
healthy, synced release. For each new deployment it starts a fresh session on
the shared coder and runs the canary from the deployed Git revision. The
connector computes the expected Git commit ID before dispatch from the deployed
parent, its tree and a fresh nonce. It checks that exact tip on GitHub and
confirms the ref disappears. The writer tracks the session before dispatch and
retries refused deletions in its session sweep. A failed check raises
`FactoryGuardedPushProbeFailed` and retries after five minutes. The connector
rechecks the current deployment after a writer restart.

Stop the isolated session and run
`kubectl delete -f candidate.json` after success or rollback. A failed write
canary can leave its temporary branch; check its tip before deleting it.

### Recover cleanup after a connector ServiceAccount replacement

The delivery owner can reconcile a retired caller's row using the operator database connection and the kagent controller's authoritative session records. Inspect and save the exact row and its version in the private incident record:

```sql
SELECT xmin::text AS row_version, *
FROM factory_private.guard_probe_cleanup
WHERE retirement_evidence IS NULL;
```

1. Match the stored caller UID, issuer, authority and endpoints to the retired ServiceAccount and controller. Verify the old writer and its sessions can no longer dispatch or push.
2. Resolve the create request under that original principal in the controller records, including when the response was lost and session_id is empty. Confirm that no create is in flight and that the session and runtime were deleted or never created. An absence reported to the replacement caller cannot establish this.
3. Verify on GitHub that `refs/heads/factory/canary-<nonce>` is absent. The nonce is the suffix of the stored `guard-<nonce>` request ID. For a remaining ref, require the recorded expected tip and remove it with an exact lease, then check absence again. Keep the row pending if either check is inconclusive.
4. Record the operator identity, retirement and both cleanup checks in the incident. In psql, bind the inspected request ID, caller, row version and private evidence reference to the variables below. Require one returned row. If the row changed, inspect and verify again.

```sql
UPDATE factory_private.guard_probe_cleanup
SET retirement_evidence = :'evidence'
WHERE request_id = :'request_id' AND caller = :'caller'
  AND xmin::text = :'row_version' AND retirement_evidence IS NULL
RETURNING request_id;
```

The connector retains the evidence on the row. A replacement writer can verify the rollout on its next poll. The original caller still has to complete its fenced sweep if it resumes.
