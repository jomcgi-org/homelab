# Hindsight

Agents' shared long-term memory (HOME-130). The Application runs Hindsight
1.2.1 with its database in the factory's CNPG Cluster
([../factory/db/](../factory/db/)). `application-agents.yaml` binds the
agent tenants. Discord memory is a separate instance:
[../hindsight-discord/](../hindsight-discord/).

The single API replica uses the fixed worker ID `hindsight` so its replacement
can recover tasks left in `processing` after a restart. The Deployment uses
`Recreate` to keep two workers from using that ID during a rollout.

After Argo CD syncs the revision and Deployment `hindsight` finishes rolling out
in namespace `hindsight`, inspect the replacement API container's startup log.
Confirm it reports worker ID `hindsight` from `HINDSIGHT_API_WORKER_ID`
and contains no `HINDSIGHT_API_WORKER_ID is not set` warning. Record the
deployed revision, pod name and result.
