# Hindsight

Agents' shared long-term memory (HOME-130). The Application runs Hindsight
1.2.1 with its database in the factory's CNPG Cluster
([../factory/db/](../factory/db/)). `application-agents.yaml` binds the
agent tenants. Discord memory is a separate instance:
[../hindsight-discord/](../hindsight-discord/).

MCP takes only the binding tokens of `MCP_BINDINGS` in
`resources/hindsight.yaml`. `resources/bindings.py` gives each token its bank
and tools. The server keeps no MCP session, so each request uses its own token.
An MCP retain adds a document and changes no other: `document_id`,
`update_mode` and `strategy` are refused. The connector's REST route accepts
them. Consolidation builds each observation from all facts with the same
`app:` tag, whatever their `trust:` tag.

The `hindsight-agents` PostSync Job copies each token to the Secrets that
`resources/keys.py` lists. If one is missing for 15 minutes, the sync fails and
Argo CD starts it again. Remove a Secret from that list before its namespace
goes away.

The single API replica uses the fixed worker ID `hindsight` so its replacement
can recover tasks left in `processing` after a restart. The Deployment uses
`Recreate` to keep two workers from using that ID during a rollout.

After Argo CD syncs the revision and Deployment `hindsight` finishes rolling out
in namespace `hindsight`, inspect the replacement API container's startup log.
Confirm it reports worker ID `hindsight` from `HINDSIGHT_API_WORKER_ID`
and contains no `HINDSIGHT_API_WORKER_ID is not set` warning. Record the
deployed revision, pod name and result.

## Models and rollback

OpenRouter serves the embeddings (1,024 dimensions) and the decision model, so
no model loads in the pod. Two break-glass patches in `resources/patches/` put
the image's local models in their place:

| What fails | Patches | Steps |
| --- | --- | --- |
| The decision model | `local-ranking.yaml` | 1 |
| OpenRouter, or only the embeddings | `local-ranking.yaml` and `local-embeddings.yaml` | 1 to 3 |

The local embedding model has 384 dimensions, so every stored memory needs a new
vector. After you start step 2, do all the steps, also if OpenRouter answers
again. Then go back. Steps 2 and 3 need an operator's
[kubectl login](../home-cluster/README.md#kubectl-through-authentik).

1. Merge a PR that lists the patches in `resources/kustomization.yaml`:

   ```yaml
   patches:
     - path: patches/local-ranking.yaml
     # Only if the embeddings fail.
     - path: patches/local-embeddings.yaml
   ```

   With `local-embeddings.yaml`, the preflight stops each sync until step 2 is
   done. The running pod stays, and Argo CD tries again every few minutes.

2. Embed every memory again with the local model. No API pod has to run.

   ```sh
   kubectl -n hindsight delete job hindsight-reembed-local --ignore-not-found
   kubectl -n hindsight apply -f projects/hindsight/recovery/reembed-local.yaml
   kubectl -n hindsight logs -f job/hindsight-reembed-local
   ```

   Run the last command again until the pod has started. The log must say
   `public: swapped`. If the Job fails before that, run all the commands again:
   it continues where it stopped. After `public: swapped`, do not run them again,
   because the Job then embeds every memory again.

   The next sync then starts the new pod. Until it is Ready, recall and retain
   fail. An old pod that restarts in this time stops, and its log says to delete
   the memories. Do not delete them.

3. When the new pod is Ready, remove the write guard. The variable keeps the
   pod's settings out of the output if the command fails.

   ```sh
   kubectl -n hindsight exec deploy/hindsight -- \
     env _TYPER_STANDARD_TRACEBACK=1 \
     /app/api/.venv/bin/hindsight-admin reembed --all-schemas --finish
   ```

To go back, merge a PR that removes the patches. If `local-embeddings.yaml` was
one of them, the preflight stops each sync until you run this in the pod:

```sh
kubectl -n hindsight exec deploy/hindsight -- \
  env _TYPER_STANDARD_TRACEBACK=1 HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter \
  /app/api/.venv/bin/hindsight-admin reembed --all-schemas
```

It must say `public: swapped`. If the connection breaks, run it again. If it then
says `already swapped`, the first run did the work. If the first run says
`already swapped`, a write guard is still there: do step 3, then run it again.
When the new pod is Ready, do step 3.

`rollback_test` runs these steps in the deployed image. `recovery_test` checks
what the patches change.

## Rotate a key

The key Jobs fill only a field that Secret `hindsight-keys` does not have. To
rotate a key, remove its field. With an operator's kubectl login, and
`retain-token` as the example:

1. Remove the field, then restart the API. The new pod waits for the field.

   ```sh
   kubectl -n hindsight patch secret hindsight-keys --type=json \
     -p '[{"op":"remove","path":"/data/retain-token"}]'
   kubectl -n hindsight rollout restart deployment/hindsight
   ```

2. Start a full sync of Application `hindsight` in Argo CD. The
   `hindsight-keys-init` Job writes a new value, the API pod starts with it, and
   the `hindsight-agents` Job copies it to its consumers.

Only a full sync runs these Jobs. A deleted Job does not run again, and a sync of
selected resources runs no hook. Until the full sync ends, the API is down or a
consumer has the old key.
