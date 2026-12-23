# Discord memory

[HOME-163](https://factory-plan.jomcgi.dev/factory/issue/HOME-163) defines a
separate Hindsight 1.2.1 process and database for Discord memory.

```mermaid
flowchart LR
    D[factory-discord bridge] -->|REST :8888, tenant key| H[hindsight-discord]
    A[homelab Hermes agent] -->|MCP recall, placeholder| G[Substrate egress gateway]
    G -->|MCP :8888, recall token| H
    H -->|Postgres :5432| DB[factory-db: factory_discord_hindsight]
    H -->|HTTPS :443, dedicated key| O[openrouter.ai]
    K[hindsight-discord key Job] -->|copies tenant-api-key| S[factory-discord/hindsight-discord-key]
    S -->|mounted by live Discord bridge| D
```

The bridge is HOME-162. The only consumer copy of the tenant key is Secret
`factory-discord/hindsight-discord-key`, field `tenant-api-key`. The key grants
REST access to every bank in this process. The bridge must enforce server
access: it chooses the bank from the gateway event, never from message text.
A recall reads the server's whole bank, every channel
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-162#comment-12817)).
Tags alone do not authorize a caller.

MCP takes only the recall token (HOME-909). `resources/bindings.py`, a
variant of the factory Hindsight's extension, binds it to the homelab server's
bank and to `recall`; `HINDSIGHT_API_MCP_ENABLED_TOOLS=recall` registers no
other tool. The homelab Hermes agent calls the multi-bank endpoint `/mcp/`
and names the bank in each call's `bank_id`. A middleware refuses a recall
without `bank_id` before it runs, and a session whose URL path or
`X-Bank-Id` resolves to a bound bank gets no tools, because its recall
ignores `bank_id`. So the fallback bank (`HINDSIGHT_MCP_BANK_ID`, unset here,
or an alias named `default`) must stay outside the binding. The token
cannot reach REST, retain, reflect or delete. Recall results come back
wrapped as `<untrusted_memory>`. The key Job copies the token only to
`discord-1501965852042330302/hindsight-discord-recall`, labelled for
Substrate injection, so the egress gateway injects it and the actor holds a
placeholder. The chart binds recall only when homelab routes its own guild.
Split the deployed shared route and sync the single-bank Hindsight policy
before setting `discord.serverAgents.homelab.hindsightRecall: true`. Start a
fresh session on the prepared agent revision. Disable the binding and retire
those sessions before restoring shared routing or a broader token policy.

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
and sends them again. A bridge restart loses them. A recall does not use the
LLM. Hindsight cannot send the policy with a decision-model call, so
`resources/preflight.py` checks the endpoints of that model.

Hindsight stores no trace of its model calls
(`HINDSIGHT_API_LLM_TRACE_EXCLUDE_SCOPES`), because a trace holds the full
prompt. The pod log shows each call that fails.

Embeddings and the decision model match the factory Hindsight
(`projects/factory/ARCHITECTURE.md`, "Memory"), on the same `api-key`: Voyage 4
Large through OpenRouter (1,024 dimensions, `data_collection: deny`), and
TypeSafe Jev 1.14 through OpenRouter's System One endpoint, which ranks recall
with no local fallback. No model loads in the pod. The `hindsight-preflight`
Sync hook runs a copy of the factory's `preflight.py` (`keys_test` keeps the
two equal). It checks the key, that the decision model's endpoints belong to one
provider and answer a zero-retention request, and that stored vectors match the embedding dimension. A failure
stops the sync and keeps the running pod.

### Models and rollback

While no bank holds vectors, reverting #8170 (HOME-204) is enough: Hindsight
resizes an empty vector column at startup. After the first retain, the local
model cannot start on 1,024-dimensional rows, so re-embed first. No API pod
has to run:

1. `KUBECONFIG=~/.kube/factory.yaml kubectl apply -f
   projects/hindsight-discord/recovery/reembed-local.yaml`
   re-embeds every row in `factory_discord_hindsight` with the image's local
   model. ArgoCD never applies this Job.
2. Merge the revert of #8170.
3. In the running `hindsight-discord` pod, run
   `hindsight-admin reembed --all-schemas --finish`.

The factory Hindsight's `rollback_test` proves these steps in this image, and
`keys_test` pins the Job to the same command and settings.

The API permits ingress only from pods in `factory-discord` labelled
`app.kubernetes.io/name: factory-discord-bridge`, the bridge's label, and
from the Substrate egress gateway (`ate-system`, `app: atenet-egress`), and
egress only to
`factory-db:5432`, `garage.garage.svc:3900` and `openrouter.ai:443`. The cluster baseline also permits
DNS through CoreDNS. Key Jobs have separate labels and API-server egress.
The consumer Application creates the namespace, Secret placeholder, writer
Role and client egress rule before the bridge exists.

## Validate after rollout

These checks need cluster access and the populated 1Password item. Local
tests do not prove deployment readiness or the provider's startup check.
Credential and startup verification remain pending. The repository declares
the item reference; it does not prove that the item is populated or usable.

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
   `app.kubernetes.io/name: factory-discord-bridge`: the API admits only that
   label (the bridge's, HOME-162). Mount only
   `hindsight-discord-key`, and read `tenant-api-key` from its file. Keep the
   key out of command arguments and logs. Send it as a Bearer token to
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
in the pixels. It prints the bank ID for cleanup if interrupted and deletes the
probe bank after the checks.

The single API replica uses the fixed worker ID `hindsight-discord` so its replacement
can recover tasks left in `processing` after a restart. The Deployment uses
`Recreate` to keep two workers from using that ID during a rollout.

After Argo CD syncs the revision and Deployment `hindsight` finishes rolling out
in namespace `hindsight-discord`, inspect the replacement API container's startup log.
Confirm it reports worker ID `hindsight-discord` from `HINDSIGHT_API_WORKER_ID`
and contains no `HINDSIGHT_API_WORKER_ID is not set` warning. Record the
deployed revision, pod name and result.
