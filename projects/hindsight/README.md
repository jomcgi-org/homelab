# Hindsight

Agents' shared long-term memory (HOME-130). The Application runs Hindsight
1.2.1 with its database in the factory's CNPG Cluster
([../factory/db/](../factory/db/)). `application-agents.yaml` binds the
agent tenants. Discord memory is a separate instance:
[../hindsight-discord/](../hindsight-discord/).

The single API replica uses the fixed worker ID `hindsight` so its replacement
can recover tasks left in `processing` after a restart. The Deployment uses
`Recreate` to keep two workers from using that ID during a rollout.
