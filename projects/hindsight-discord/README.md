# Discord memory

[HOME-163](https://factory-plan.jomcgi.dev/factory/issue/HOME-163) defines a
separate Hindsight 1.2.1 process and database for Discord memory.

```mermaid
flowchart LR
    D[factory-discord bridge] -->|REST :8888, tenant key| H[hindsight-discord]
    V[bosun-hindsight-view] -->|REST :8888, tenant key| H
    G[Substrate egress gateway] -->|MCP :8888, recall token| H
    H -->|Postgres :5432| DB[factory-db: factory_discord_hindsight]
    H -->|S3 :3900| M[Garage: discord-media]
    H -->|HTTPS :443, dedicated key| O[openrouter.ai]
    K[hindsight-discord key Job] -->|copies tenant-api-key| S[factory-discord/hindsight-discord-key]
    S -->|mounted| D
    S -->|mounted| V
```

The bridge is HOME-162. The viewer, `bosun-hindsight-view`, shows each server's
memory on a read-only page. [`projects/bosun/chart`](../bosun/chart) deploys
both. The only consumer copy of the tenant key is Secret
`factory-discord/hindsight-discord-key`, field `tenant-api-key`, which both
mount. The key grants REST access to every bank in this process, so both must
enforce server access. The bridge chooses the bank from the gateway event, never
from message text. The viewer chooses it from the URL path, and serves only the
servers on its allowlist. The edge controls who opens each path. A server's
members see only the memories of
[channels that each member can read](../bosun/ARCHITECTURE.md#trust-boundaries-and-security-controls).
For a turn in a private channel or thread, Bosun's recall reads only memories
of that channel or thread and of open channels and threads
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2719#comment-39243)).
A turn in an open channel recalls only memories of open channels and threads,
and a turn in a channel that the bridge does not know recalls only memories of
that channel.
Tags alone do not authorize a caller.

MCP takes only the recall token (HOME-909). `resources/bindings.py`, a
variant of the factory Hindsight's extension, binds it to the homelab server's
bank and to `recall`; `HINDSIGHT_API_MCP_ENABLED_TOOLS=recall` registers no
other tool. A client calls the multi-bank endpoint `/mcp/` and names the bank
in each call's `bank_id`. The server keeps no MCP session, so each request
uses its own token. A middleware refuses a recall without `bank_id` before it
runs, and a request whose URL path or `X-Bank-Id` resolves to a bound bank gets
no tools, because its recall ignores `bank_id`. So the fallback bank
(`HINDSIGHT_MCP_BANK_ID`, unset here, or an alias named `default`) must stay
outside the binding. The token cannot reach REST, retain, reflect or delete.
Recall results come back wrapped as `<untrusted_memory>`. The key Job copies
the token only to
`discord-1501965852042330302/hindsight-discord-recall`, labelled for
Substrate injection, so the egress gateway can inject it and an actor holds a
placeholder. No agent uses the token now, because Bosun has no recall binding.
The token reads the homelab server's whole bank, so give it only to turns of
that server.

Hindsight stores retained image bytes in the private Garage bucket `discord-media`,
by document and content hash. `factory-db` holds no image bytes.
`deepseek/deepseek-v4.1-flash-1017` (`HINDSIGHT_API_LLM_VISION: "true"`)
reads images through the dedicated OpenRouter credential. This backend accepts
multimodal retain requests. The Discord bridge currently sends text, and its history
importer records attachment filenames. HOME-580 activates Discord image intake
by sending supported image bytes from tagged messages as multimodal retain items.

The 1Password operator syncs `factory-discord-llm` into
`hindsight-discord/hindsight-openrouter`. Its `api-key` and `base-url` fields
set the LLM credential and endpoint (`https://openrouter.ai/api/v1`). HOME-163
requires a $250 monthly limit on this item. The model ID is a literal in
`resources/hindsight.yaml`; change it through a PR.

Every LLM request sets `data_collection: deny`, so OpenRouter uses only
endpoints that do not train on the text. Such an endpoint can still keep a
prompt for abuse checks. If no endpoint satisfies the policy, the API still
starts. Each retain then fails with HTTP 500 after four attempts and stores
nothing. The bridge keeps at most 500 unsent lines for each channel in memory
and sends them again. A bridge restart loses them. The next history backfill
adds the lost messages of people again. A recall does not use the LLM.
Hindsight cannot send the policy with a decision-model call, so
`resources/preflight.py` checks the endpoints of that model.

Hindsight stores no trace of its model calls
(`HINDSIGHT_API_LLM_TRACE_EXCLUDE_SCOPES`), because a trace holds the full
prompt. The pod log shows each call that fails.

Embeddings and the decision model match the factory Hindsight
(`projects/factory/ARCHITECTURE.md`, "Memory"), on the same `api-key`: Voyage 4
Large through OpenRouter (1,024 dimensions, `data_collection: deny`), and
TypeSafe Jev 1.16 through OpenRouter's System One endpoint, which ranks recall
with no local fallback. No model loads in the pod. The `hindsight-preflight`
Sync hook runs a copy of the factory's `preflight.py` (`keys_test` keeps the
two equal). It checks the key, that the decision model's endpoints belong to one
provider and answer a zero-retention request, and that stored vectors match the embedding dimension. A failure
stops the sync and keeps the running pod.

### Models and rollback

To use the image's local models, do the
[steps of the factory Hindsight](../hindsight/README.md#models-and-rollback) in
namespace `hindsight-discord`, with `recovery/reembed-local.yaml` and
`resources/kustomization.yaml` of this project. They bring recall back. The LLM
also comes from OpenRouter, so retain and consolidation still wait for it.

The factory Hindsight's `rollback_test` proves these steps in this image, and
its `recovery_test` checks this project's patches. `keys_test` keeps this
project's Job equal to the factory's.

### Rotate a key

Do the [steps of the factory Hindsight](../hindsight/README.md#rotate-a-key)
with namespace and Application `hindsight-discord`. The `hindsight-discord-key`
Job copies the value. The bridge and the viewer read the key file at each
request, so they need no restart. Their requests get 401 until the kubelet
updates the file, and the bridge sends its lines again.

### Network

The API permits ingress only from the bridge, the viewer and the Substrate egress
gateway. The bridge and the viewer are the pods in `factory-discord` whose label
`app.kubernetes.io/name` is `factory-discord-bridge` or `bosun-hindsight-view`.
The gateway is `app: atenet-egress` in `ate-system`. The API permits egress only
to `factory-db:5432`, `garage.garage.svc:3900` and `openrouter.ai:443`. The
cluster baseline also permits DNS through CoreDNS. Key Jobs have separate labels
and API-server egress. The consumer Application (`application-discord.yaml`)
creates the namespace, the Secret placeholders, their writer Roles and the
bridge's egress rule.

## Validate after rollout

These checks need cluster access and the populated 1Password item. Local
tests do not prove deployment readiness or the provider's startup check. The
repository declares the item reference; it does not prove that the item is
populated or usable.

1. Confirm the OnePasswordItem fetched successfully. Check that Secret
   `hindsight-discord/hindsight-openrouter` has nonempty `api-key` and
   `base-url` fields without printing either value. Record only field names,
   presence, and the OnePasswordItem's sync status on HOME-163.
2. Confirm Applications `hindsight-discord` and `hindsight-discord-key` are
   Synced and Healthy. Confirm Deployment `hindsight-discord/hindsight` has
   one Ready replica on the pinned image.
3. Check the startup log for successful LLM verification. Record the model ID,
   pod UID, deployed revision, and result on HOME-163 without credentials.
   Keep verification enabled. If the provider rejects the completion limit, lower
   `HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS` through a PR, then repeat.
4. Use a temporary debug pod in `factory-discord`, labelled
   `app.kubernetes.io/name: factory-discord-bridge`, the bridge's label, which
   the API admits. Mount only `hindsight-discord-key`, and read `tenant-api-key`
   from its file. Keep the key out of command arguments and logs. Send it as a
   Bearer token to
   `http://hindsight-api.hindsight-discord.svc:8888`.
5. POST the following body to `/v1/default/banks/discord-test/memories`.
   Synchronous retain must finish successfully.

   ```json
   {
     "items": [
       {
         "content": "The Discord acceptance test channel has a cobalt otter mascot.",
         "document_id": "HOME-163-acceptance",
         "tags": ["channel:test"]
       }
     ],
     "async": false
   }
   ```

6. POST this body to `/v1/default/banks/discord-test/memories/recall`.
   Confirm `results` includes the cobalt otter fact.

   ```json
   {
     "query": "What is the acceptance test channel mascot?",
     "tags": ["channel:test"],
     "tags_match": "all_strict"
   }
   ```

7. Repeat recall with `tags: ["channel:other"]`. Confirm `results` is empty.
8. From a debug pod in `factory-r-homelab`, attempt the same service's
   `/health` endpoint with a short connection timeout. It must not connect.
   Do not copy the tenant key into that namespace.
9. Record the deployed revision and results on HOME-163. Remove the debug pods.

`keys_test.py` renders both Kustomize directories and exercises the key Job
against the rendered RBAC, including reruns and stale copies. It also checks
that both Jobs mount the generated script ConfigMap. `boundary_test.py` runs
the pinned image in PR CI with dummy credentials and LLM verification disabled
only in the test process.
It checks REST authentication, the live `/mcp/` recall binding (`HINDSIGHT_API_MCP_ENABLED_TOOLS=recall`) and bank or tool refusals.
It also checks the LLM data policy and that no model call leaves a trace.

### Validate image retention after rollout

With the pinned Hindsight 1.2.1 deployment Ready, Garage credentials reconciled,
and the vision model available, run this from the repository root with scoped
cluster access:

```sh
kubectl -n hindsight-discord exec -i deploy/hindsight -c api -- /app/api/.venv/bin/python - < projects/hindsight-discord/validation/image_probe.py
```

The probe writes a synthetic sign in a fresh bank. It compares the Garage object
with the submitted PNG and checks recalled facts for the random code shown only
in the pixels. It prints the bank ID for cleanup if interrupted, and deletes the
probe bank at the end, also after a failure.

The single API replica uses the fixed worker ID `hindsight-discord` so its replacement
can recover tasks left in `processing` after a restart. The Deployment uses
`Recreate` to keep two workers from using that ID during a rollout.

After Argo CD syncs the revision and Deployment `hindsight` finishes rolling out
in namespace `hindsight-discord`, inspect the replacement API container's startup log.
Confirm it reports worker ID `hindsight-discord` from `HINDSIGHT_API_WORKER_ID`
and contains no `HINDSIGHT_API_WORKER_ID is not set` warning. Record the
deployed revision, pod name and result.
