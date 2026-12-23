# personal-mcp

Cluster-internal, read-only MCP service that gives authenticated Substrate agents the heating status, battery levels and device faults of Home Assistant. All other entities stay private: [policy.go](policy.go) lists what the service shares. It deploys into namespace `personal-mcp` on the home cluster with zero external ingress.
Design and trust boundaries: [ARCHITECTURE.md](ARCHITECTURE.md).

## Quickstart

```bash
helm template personal-mcp projects/personal-mcp/chart/ -n personal-mcp --set-string image.digest=sha256:$(printf '%064d' 0)  # render manifests locally
ci test -- //projects/personal-mcp/...  # run Go unit tests, image build, and Helm checks
```

## Inputs

| Input | Where it comes from | Used for |
| --- | --- | --- |
| `ghcr-imagepull-secret` | 1Password vault `k8s-homelab`, item `ghcr-read-permissions` | Pulls the private GHCR image |
| `personal-mcp-home-assistant` | 1Password vault `k8s-homelab`, item `personal-mcp-home-assistant` (field `token`) | Authenticates `GET /api/states` calls to Home Assistant |
| `actorJwt.atespaces` | [deploy/application.yaml](deploy/application.yaml) (Bosun's homelab atespace); the [chart default](chart/values.yaml#L50-L56) is an empty list | Allowlists Substrate atespaces that may call `POST /mcp` |
| `homeAssistant.url` | `projects/personal-mcp/chart/values.yaml` | In-cluster Home Assistant API base URL |
| `GRIMOIRE_DATABASE_URL` | Not set by the chart yet ([HOME-1937](https://factory-plan.jomcgi.dev/factory/issue/HOME-1937)) | Turns on `campaign_sessions`. Its login can select from the view `reporting.campaign_sessions` and nothing else |

## Operate

The chart stages off by default (`replicas: 0`, `homeAssistant.onepassword.enabled: false`, `actorJwt.atespaces: []`). The deployment changes only the allowlist. Argo CD creates the namespace, ClusterIP Service, and CiliumNetworkPolicy without starting pods.

### Activate after review

[HOME-2502](https://factory-plan.jomcgi.dev/factory/issue/HOME-2502) tracks these steps. Start when Bosun's v2 turn agent has an MCP client ([HOME-2501](https://factory-plan.jomcgi.dev/factory/issue/HOME-2501)).

1. In Home Assistant, create a long-lived access token for a read-only or dedicated account.
2. In 1Password vault `k8s-homelab`, create item `personal-mcp-home-assistant` with field `token` set to that token.
3. In [deploy/application.yaml](deploy/application.yaml), add `homeAssistant.onepassword.enabled: true` and `replicas: 1` to `spec.source.helm.valuesObject`. Keep `actorJwt.atespaces`: it admits only Bosun's homelab atespace (`HOME-1936-1`). Check that CI published the chart in `targetRevision` after the last change of [policy.go](policy.go): the pods run the policy of that chart.
4. In `projects/bosun/deploy/values.yaml`, set `bridge.policy.serverAgents` to route the homelab server to `discord-1501965852042330302/homelab`.
5. Merge the PR and wait for Argo CD to sync `personal-mcp`, `home-assistant` and `bosun`.
6. Confirm `personal-mcp` pods pass `/readyz` on port 9090. Then ask Bosun about the heating in the homelab server.

### Roll back

1. Set `replicas: 0` in `projects/personal-mcp/deploy/application.yaml`.
2. Merge the PR and verify Argo CD scales the Deployment to zero.

Lower `targetRevision` only to a chart that CI published after [policy.go](policy.go) entered the repository. A pod of an older chart has no sharing policy.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Pod exits with `ACTOR_JWT_ATESPACES is required` | `actorJwt.atespaces` is empty | Set at least one Substrate atespace in `deploy/application.yaml` |
| Pod fails `CreateContainerConfigError` on secret `personal-mcp-home-assistant` | 1Password item is missing or `homeAssistant.onepassword.enabled` is false | Create the 1Password item and enable `homeAssistant.onepassword.enabled` |
| Pod is not ready, and its log repeats `no actor JWT keys yet` | The pod cannot read the signing keys of the actor JWT issuer | Check `ate-system/ate-idp-server`. The pod asks again 5 seconds after each failure |
| Tool returns `No answer in time; try again later.` | Home Assistant took more than 15 seconds, or other calls used it until the 30-second deadline of this call. Calls take turns | Check the response time of Home Assistant |
| Tool returns `Backend error; try again.`, and the pod log shows `Home Assistant response exceeded 4 MiB limit` | `GET /api/states` returns more than the reader accepts | Raise `maxHABody` in [ha.go](ha.go), and measure the memory of the pod with a body of that size |
| Tool returns `Home Assistant HTTP 401` | Long-lived token is invalid or revoked | Rotate the token in Home Assistant and update 1Password item `personal-mcp-home-assistant` |
| `home_faults` does not list a dead Zigbee device | Zigbee2MQTT does not check availability by default, so Home Assistant keeps the last state | Turn on `availability` in the Zigbee2MQTT web UI. A battery device then becomes unavailable after 25 silent hours |
| An answer omits a radiator valve or a battery | No row of [policy.go](policy.go) matches its entity. Most rows need an entity ID that starts with the Zigbee address, such as `sensor.0xa4c13805e32c55b5_battery` | Restore the entity ID in Home Assistant, or add a row to the policy and update `policy_test.go` |
| Caller receives `401` on `/mcp` | The actor JWT has another audience, or its atespace is not in `actorJwt.atespaces` | Read the `reason` field of `caller rejected` in the pod log: `audience` or `atespace` |
| Caller receives `403` on `/mcp` | Request included an `Origin` header | Call through Substrate's egress gateway without browser `Origin` headers |
