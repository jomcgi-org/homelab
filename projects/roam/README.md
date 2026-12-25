# Pi Roam (`projects/roam`)

Isolated Stage R0 deployment of `@earendil-works/pi-roam` (`1.11.0`, pinned) behind Authentik and Envoy Gateway on `roam.jomcgi.dev`.
See [ARCHITECTURE.md](ARCHITECTURE.md) for trust boundaries and component roles.

## Stage R0 scope

- Runs a single-replica Deployment (`strategy: Recreate`) with a SQLite PVC, Wolfi `nodejs-26` (`26.15.1`), `runAsNonRoot: true`, `readOnlyRootFilesystem: true`, `automountServiceAccountToken: false`, and zero egress.
- Connects zero model providers and disables `pi.radius`, `pi.ssh`, `pi.ports`, `pi.terminals`, `pi.coding`, `pi.mcp`, `pi.git`, `pi.vcs`, `pi.shell-env`, `pi.agent-to-agent`, `pi.subagents`, `pi.onboarding`, and `pi.debug`.
- Authenticates browsers from Envoy Gateway's verified Authentik headers via the bundled `homelab.edgeauth` plugin (`authentik Admins` only in R0).
- Tightens `/x/pi.html-widgets/frame/*` CSP to `connect-src 'none'` and allows pinned assets only from `https://artifact.jomcgi.dev/_lib/`.

## Local validation

```bash
ci test -- //projects/roam/...
```

`//projects/roam:backup_test` starts the pinned host on Node 26, copies its stores, starts a second host from the copy and reads the state back.

## Widget tokens

The colours and font stacks in `roam-agents.md`, the `multiplayer-widget` skill and the proof widget are copies of the Survey files in [the token source](../shared/design-system/README.md). Each copy stands between two `design-tokens` comments. Do not edit it there. After a change of the token source, run this from the repository root:

```bash
node projects/roam/tokens.mjs --write
```

`//projects/roam:tokens_test` fails when a copy differs, and when a guidance file, a prompt or the proof widget has a colour outside a marked block.

## Backup and restore

The host keeps one SQLite store for the server and one for each session. Three CronJobs in [backup.yaml](chart/templates/backup.yaml) copy them to the private Garage bucket `roam-backups` and back. Garage runs on the dedicated storage node, so a copy survives the loss of the node that has the volume.

| CronJob | When (UTC) | What it does |
| --- | --- | --- |
| `roam-backup` | Daily, 03:45 | Copies the stores to `roam/roam-<time>.tar.gz`. After the upload it deletes the archives older than 30 days. |
| `roam-restore-drill` | Sunday, 07:15 | Reads the newest archive back and checks each store in it. It starts no host. |
| `roam-restore` | Only by hand | Puts an archive on the volume. The host takes it at its next start. |

```mermaid
flowchart LR
  Volume[("roam-data")] -->|"read-only, SQLite backup API"| Snapshot["snapshot (no key)"]
  Snapshot --> Backup["backup (read-write key)"]
  Backup --> Garage[("Garage: roam-backups")]
  Garage --> Restore["restore (read-only key)"]
  Restore --> Verify["verify (drill)"]
  Restore --> Stage["stage (by hand)"]
  Stage -->|"taken at the next start"| Volume
```

`RoamBackupStale` fires after 48 hours without a copy. `CronJobNotSucceeding` fires when a drill fails.

The weekly drill proves that the newest archive can be read and that each store in it is sound. It does not check the age or the content of the archive, so an archive of an empty host passes. The test `backup_test` in CI starts the pinned host from a copy and reads the state of a widget.

An archive does not hold:

- The search index and the logs. The host makes the index again.
- The key that seals the host's secrets. The host stores no sealed value now. A value that it seals later is lost with the volume.

Garage has the only copy. The [off-site mirror](../home-cluster/platform/backup-mirror/README.md) does not read this bucket.

### Restore

You need an operator kubeconfig. A restore drops the changes that people made after the copy.

A staged restore stays armed. After `stage ok`, each start of the host applies the archive: a restart by hand, a new chart version or a moved pod. The host then deletes its old stores and keeps no copy of them. Do steps 3 to 5 in one sitting, or cancel the restore as shown below.

1. If the volume still works, copy its state first: `kubectl -n roam create job --from=cronjob/roam-backup roam-backup-before`. Wait for the line `uploaded:` in `kubectl -n roam logs job/roam-backup-before -c backup`. The upload can wait up to 10 hours for Garage, and step 5 deletes the state that it copies. Then restore an older archive by its name, as shown below.
2. After a lost volume, let the Roam pod start once. The new volume binds to the node of that pod. After the loss of the node itself, the claim `roam-data` stays bound to that node and the Roam pod stays Pending. Then remove the claim first: delete the Jobs that use it (`kubectl -n roam delete jobs --all`), each pod that still names the lost node (`kubectl -n roam delete pod <name> --force`) and the claim (`kubectl -n roam delete pvc roam-data`). Argo CD makes the claim again. These steps for a lost node are not proven on the cluster.
3. Start the restore of the newest archive: `kubectl -n roam create job --from=cronjob/roam-restore restore-1`.
4. Wait for `stage ok` in `kubectl -n roam logs job/restore-1 -c stage`. The host still runs on its old state.
5. Restart the host: `kubectl -n roam delete pod -l app.kubernetes.io/name=roam`. It replaces all its stores with those of the archive.
6. Open `roam.jomcgi.dev` and look for a session that you know.
7. Delete the Job: `kubectl -n roam delete job restore-1`.

To cancel a staged restore, remove the staged folder before the host starts again. The image has no shell, so use its Node:

```sh
kubectl -n roam exec deploy/roam -- /usr/bin/node -e \
  'require("node:fs").rmSync("/data/roam/data/pi/pis/default/staged", { recursive: true, force: true })'
```

The newest archive can hold the wrong state, for example after step 1 or after a start with an empty volume. The log of the newest `roam-backup` Job lists every archive. To restore one of them, replace step 3 with this command:

```sh
kubectl -n roam create job --from=cronjob/roam-restore restore-1 \
  --dry-run=client -o yaml |
  kubectl set env --local -f - -o yaml -c restore \
    ARCHIVE=roam-20261225T034500Z.tar.gz |
  kubectl -n roam create -f -
```

## Activation (two-step rollout)

1. PR 1 merges the image, plugin, chart (`replicas: 0`), Authentik redirect URI, and `edge-admission` rules so CI publishes `ghcr.io/jomcgi/homelab/projects/roam/image` and the `roam` chart.
2. After `chart-version-bot` writes back the published chart version, PR 2 sets `replicas: 1`, enables `roam` in `projects/home-cluster/platform/edge/chart/values.yaml`, and adds `roam.jomcgi.dev` to `projects/home-cluster/platform/edge-tunnel/resources/route.yaml`.
