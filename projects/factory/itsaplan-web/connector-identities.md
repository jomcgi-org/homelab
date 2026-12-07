# itsaplan

The connector uses separate identities to claim coding work and coordinate issue updates.

- **Data.** PostgreSQL is the CNPG Cluster `factory-db` in its own namespace
  (`projects/factory/db`): two instances, WAL and daily
  base backups to Garage bucket `factory-db-backups`. Its roles and databases
  are declared (managed roles, a `Database` object), so it has no superuser
  login; a setup Job writes `DATABASE_URL` Secrets `factory-itsaplan-db` and
  `factory-connector-db` into `factory`. Attachments use Garage bucket
  `factory-itsaplan` (`factory-itsaplan-s3`).
- **Migrations** run in the api pod's init container, as upstream's chart
  does, under itsaplan's advisory lock; the worker waits for them. The
  pre-migration `pg_dump` is skipped (`SKIP_PRE_MIGRATION_BACKUP=1`): the dump
  would live in an `emptyDir`, and WAL archiving already restores to any point
  before a migration.

- **Human sign-in.** itsaplan's own OIDC client `factory-itsaplan` in
  Authentik (blueprint `factory-blueprints/factory-itsaplan.yaml`), open to `authentik Admins` and `factory-operators` with a second factor. Authentik's secret-init generates its client secret and
  copies it into `factory/factory-itsaplan-oidc`, which `factory-buckets`
  declares so it exists before the chart enables itsaplan. Registration is
  invite-only, so a person is invited by an admin before their first OIDC
  sign-in. The break-glass admin (`factory-itsaplan-admin`) handles bootstrap and recovery.
- **Joe's sessions.** Claude and Codex sessions on Joe's account use
  `joe-sessions@jomcgi.dev`, displayed as "Joe (sessions)". itsaplan's
  human username validator excludes hyphens, so its handle is `@joesessions`.
  The bootstrap invites it into the bound project on the default member role,
  which permits issue edits and comments, and checks that it is neither an
  agent nor an admin of the factory workspace. Before signing it up, bootstrap
  generates and saves its password in `factory/factory-itsaplan-joe-sessions`
  (`email`, `password`). Reruns reuse the account and password, finish a pending
  invitation, and refuse to replace a lost password for an existing account.
  The chart keeps the Secret and ArgoCD ignores its data. The bootstrap Job
  reads it through its RoleBinding, and the connector mounts the password for
  decision writes. The Secret has
  no sandbox injection label and its namespace has no credential-provider
  grant. Joe's sessions read it with the factory kubeconfig
  (`docs/agents/reference.md`, "Tracker"). This separates Joe's recorded
  decisions from bootstrap activity ([HOME-59](https://factory-plan.jomcgi.dev/factory/issue/HOME-59),
  [Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-57#comment-292)).
- **Bootstrap** (PostSync, `files/itsaplan/bootstrap.py`) signs in as that
  admin, creating it on an empty database (the first account is itsaplan's
  instance admin); sets invite-only registration and the OIDC provider; and
  creates team `factory`, project `HOME` and the external agents
  `task-agent` (claims runs, assignment and mention triggers; the delegate
  for coder work, whatever the provider), `homelab-codex` (retired:
  both triggers off, kept for run history, HOME-898; a `drain` connector
  agent, so it claims nothing but its held runs can still heartbeat, report
  and close) and
  `factory-coordinator` (coordinates issue updates). The `readOnly` agents
  `factory-reviewer` and `factory-storyboard` get no triggers and only
  `work_items read` in HOME. The bootstrap proves that access with each
  agent's own key, then writes the key to `factory-itsaplan-agent-<username>`
  ([HOME-543](https://factory-plan.jomcgi.dev/factory/issue/HOME-543)).
  In HOME it also creates the `Area` label group with its labels and the
  `Factory page` url field from `itsaplan.bootstrap.areaLabels` and
  `factoryPageField`. It adds only what is missing and never renames,
  moves or deletes a label or field
  ([HOME-965](https://factory-plan.jomcgi.dev/factory/issue/HOME-965)).
- **Public api surface.** The route answers 404 for MCP and for the runner
  feeds (`claim`, `heartbeat`, `events`, `result` of runs and chats), so
  claiming and reporting runs happens only inside the cluster. An agent key
  still authenticates on the api's other routes through the public origin,
  for anyone past the edge's sign-in. God mode stays,
  since the web app calls it for the instance admin.
