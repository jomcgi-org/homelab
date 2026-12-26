# authentik

Authentik signs people in to the factory pages. It is also the OIDC issuer for
Argo CD, Grafana, itsaplan, Grimoire, Home Assistant and kubectl.
This chart wraps the official Helm chart and adds a CloudNativePG database and
the blueprints. Argo CD applies `values.yaml` first and `values-factory.yaml`
second. The second file pins the upstream image and wins over the first.

| Secret in `authentik` | Made by | Holds |
| --- | --- | --- |
| `authentik-secrets` | the Job `authentik-secret-init` | `AUTHENTIK_SECRET_KEY` and the secret of each OIDC client that has one |
| `authentik-pg-app` | CloudNativePG | the password of the database |
| `authentik-pg-s3` | the Job `garage-init` | the Garage key for the database backups |
| `factory-authentik-github`, `factory-authentik-google`, `factory-authentik-discord` | the 1Password Operator | the social sign-in keys |

The Job `authentik-secret-init` makes a value only when it is absent, so a sync
changes no value. The server and the worker read `authentik-secrets` only when
they start. To change a value and replace the pods, follow
[scenario 3 of the containment runbook](../../../../../docs/runbooks/security-containment.md#scenario-3-authentik-or-edge-compromise).

The worker looks for changed blueprints when it starts and once an hour. It
applies a blueprint when its file or one of its secret values changed, and it
tries a failed one again.

A new installation has no admin password. Set it in
[Authentik first run](../../../README.md#authentik-first-run). To replace a lost
one, use the
[command from the Authentik docs](https://github.com/goauthentik/authentik/blob/version/2026.11.1/website/docs/troubleshooting/login.mdx?plain=1#L43-L47):

```bash
kubectl -n authentik exec -it deploy/authentik-server -- ak changepassword akadmin
```

The edge Gateway publishes the Authentik login interface at
`https://factory-auth.jomcgi.dev` and blocks the admin interface and the
initial-setup flow (`projects/home-cluster/platform/edge/`). The blueprints in
`factory-blueprints/` define the factory providers, applications, groups and
social sources. The retired hub's blueprint set (`dev`, `kargo`, `preview`,
`moving`, `grimoire` and MCP) is at tag `hub-final`.

authentik serves discovery per application at
`/application/o/<slug>/.well-known/openid-configuration`.

Friend applications should use separate HTTPRoutes with Envoy OIDC policies.
Do not attach those policies to the Authentik route itself or the login flow
will recurse.

The login flow and the setup flow share the `/api/v3/flows/executor/` prefix,
so the login endpoint cannot be gated by path without breaking authentication
for everyone. `/api/v3` is authorized by authentik session or token, so MFA on
the account is the control that matters.

authentik ships no CRDs. Declarative configuration is done with blueprints,
mounted through `blueprints.configMaps` or `blueprints.secrets` and applied by
the worker, which is the GitOps path for adding providers and applications.

### Roll back factory operator access

1. Revert HOME-501 and sync the factory releases. Inspect the
   `authentik-mcp-blueprints` ConfigMap and the blueprints mounted in the
   Authentik worker. Confirm the reverted files contain no
   `factory-operators` bindings before deleting stored bindings. Authentik
   keeps bindings in its database when their entries disappear from a blueprint.
2. Use the [factory Authentik port-forward](../../../README.md#authentik-first-run)
   to sign in as the break-glass administrator. Under **Applications → Applications**,
   open each of `factory-edge`, `factory-argocd`, `factory-grafana`,
   `factory-itsaplan` and `factory-kubectl`. In each
   application's policy bindings, delete the binding whose group is
   `factory-operators`. Refresh each list and verify the operator binding is
   gone and the `authentik Admins` binding remains. Verify the kubectl viewer
   bindings also remain on that application.

The factory worker reads the social client keys from optional Secret volumes
when it applies the social blueprint. The server and worker can start while
1Password reconciles the items. If a field is missing or blank, Authentik
rejects the social blueprint transaction. The next hourly discovery applies it
again. A key that changes in 1Password reaches Authentik in the same way.

### Roll back Bosun applications

1. Before rollout, record the current parents of **authentik Admins**. To roll
   back, revert the Bosun blueprint and social flow changes in Git. Sync factory
   Authentik and confirm the worker now mounts the prior social blueprint and
   no longer mounts `bosun-apply.yaml`.
2. Use the [factory Authentik port-forward](../../../README.md#authentik-first-run)
   to sign in as a local administrator. Under **Flows and Stages → Flows**,
   delete `bosun-apply`. This closes the public entry point and removes its
   stage binding. Under **Stages**, delete `bosun-apply-discord`.
3. Edit the `factory-social-login` stage binding in the
   `factory-social-authentication` flow. Remove its `bosun-record-application`
   policy binding. Keep the login stage bound. Under **Policies**, delete
   `bosun-record-application` and `bosun-apply-intent`. Reapply **Factory social
   sign-in** and confirm the session-ready policy matches the reverted blueprint.
4. Under **Directory → Groups**, restore the recorded parents of **authentik
   Admins** and remove **bosun-member** from the parents of **discord-operators**.
   Keep the three Bosun-related groups, their direct memberships, users and
   Discord connections to preserve application records.
5. From a signed-out browser, confirm the apply link no longer starts Discord
   sign-in. Verify the two parent links are gone and existing direct applicant
   memberships are present. Revert the edge completion route after closing the flow.

### Factory social sign-in rollback

Revert the factory social configuration and wait for the worker to reconcile
the reverted ConfigMap. Using a local administrator account through the admin
port-forward, edit **Flows and Stages → Stages → default-authentication-identification**.
Remove GitHub, Google and Discord from Sources, clear **Passwordless flow** if
rolling back passkey sign-in, and save. Under **Directory →
Federation and Social login**, disable each of the three sources. Keeping the
disabled source records preserves existing account connections. Check that
the local sign-in page offers password login and the three source redirects
are unavailable before closing the administrator session.

### Passkey sign-in

`factory-auth.yaml` defines `factory-passkey-authentication`, bound as the
`passwordless_flow` of `default-authentication-identification`
(`factory-social.yaml`). Accounts with a registered discoverable passkey can
select **Use a security key** on the login page without a password or social
redirect. The validation stage requires WebAuthn user verification
(`webauthn_user_verification: required`) and sets `not_configured_action: deny`.
Accounts in any `discord-<server-id>` group are denied by
`factory-passkey-deny-discord-sync` (fail-closed) so Discord server membership
sync stays enforced. To roll back, revert the blueprint changes, clear
**Passwordless flow** on `default-authentication-identification`, and delete
`factory-passkey-authentication` in the admin UI.

### Factory social sign-in validation

In the pinned release, the source flow manager routes a new identity to
enrollment and an existing connection to authentication. Enrollment creates the account and saves its provider connection without issuing a session.
Direct signup returns to the same provider to begin authentication. The validate stage challenges
an enrolled device. A new user without a device sees a pending-access message.
An invitation whose fixed data holds `household_email` admits that
provider-verified email to MFA, then adds `household` and deletes the
invitation (`factory-social-household-invite`, HOME-1433).
After a group grant, a user without a device sets up a passkey or TOTP before receiving a session.
The validate stage keeps `not_configured_action: configure`, so social sign-in
keeps the second factor.
One exception: a Discord user ID listed in the `discord_ids` attribute of the
`factory-mfa-exempt` group skips the validate stage while every group of the
account is a `discord-<server-id>` group. Any other grant, or an error in the
policy, brings MFA back. Joe added one friend on 2026-11-29.
[Joe's MFA decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-312#comment-3910).
[Source flow routing](https://github.com/goauthentik/authentik/blob/version/2026.11.1/authentik/core/sources/flow_manager.py#L211-L235)
and [MFA stage behavior](https://github.com/goauthentik/authentik/blob/version/2026.11.1/authentik/stages/authenticator_validate/stage.py#L263-L295).

The factory_resources_test target checks the rendered stage order, executes
the GitHub mapping and duplicate-email gate, and checks the application grants.
A new GitHub or Google user receives no group. A new Discord user receives the
group of each allowlisted server, and `factory-edge` admits these groups: the
policy of each edge route decides who can open that page. The other applications
admit only the groups that their blueprints bind. Grimoire is the exception: its
policy also admits an account that a Grimoire invitation created.

The server contacts GitHub, Google and Discord for tokens and profiles.
The worker needs accounts.google.com and token.actions.githubusercontent.com
for discovery, plus www.googleapis.com and token.actions.githubusercontent.com
for signing keys. The namespace policy scopes both lists to TCP 443.
[Joe accepted the GitHub Actions host](https://factory-plan.jomcgi.dev/factory/issue/HOME-312#comment-4038).
[Source serializer](https://github.com/goauthentik/authentik/blob/version/2026.11.1/authentik/sources/oauth/api/source.py#L70-L148).

Required PR checks run the flow executor check when the factory Authentik
blueprints, values or runtime fixture change. To run it locally with Docker
Compose and yq, use the following command from the repository root.

```bash
projects/home-cluster/platform/authentik/chart/runtime/check.sh
```
