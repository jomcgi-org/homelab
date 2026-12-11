# personal-mcp

Cluster-internal, read-only MCP service that exposes Home Assistant state, heating status, and device faults to authenticated Substrate agents. It deploys into namespace `personal-mcp` on the home cluster with zero external ingress.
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
| `actorJwt.atespaces` | [Chart defaults](chart/values.yaml#L50-L56) (empty list) | Allowlists Substrate atespaces that may call `POST /mcp` |
| `homeAssistant.url` | `projects/personal-mcp/chart/values.yaml` | In-cluster Home Assistant API base URL |

## Operate

The chart stages off by default (`replicas: 0`, `homeAssistant.onepassword.enabled: false`, `actorJwt.atespaces: []`). Argo CD creates the namespace, ClusterIP Service, and CiliumNetworkPolicy without starting pods.

### Activate after review

1. In Home Assistant, create a long-lived access token for a read-only or dedicated account.
2. In 1Password vault `k8s-homelab`, create item `personal-mcp-home-assistant` with field `token` set to that token.
3. In [deploy/application.yaml](deploy/application.yaml), add `spec.source.helm.valuesObject` alongside `releaseName`. In that object, set `homeAssistant.onepassword.enabled: true`, `replicas: 1`, and `actorJwt.atespaces` to the list of permitted Substrate atespaces.
4. Merge the PR and wait for Argo CD to sync `personal-mcp` and `home-assistant`.
5. Confirm `personal-mcp` pods pass `/readyz` on port 9090.

### Roll back

1. Set `replicas: 0` in `projects/personal-mcp/deploy/application.yaml`, or lower `targetRevision` to a previous chart version.
2. Merge the PR and verify Argo CD scales the Deployment to zero.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| Pod exits with `ACTOR_JWT_ATESPACES is required` | `actorJwt.atespaces` is empty | Set at least one Substrate atespace in `deploy/application.yaml` |
| Pod fails `CreateContainerConfigError` on secret `personal-mcp-home-assistant` | 1Password item is missing or `homeAssistant.onepassword.enabled` is false | Create the 1Password item and enable `homeAssistant.onepassword.enabled` |
| Tool returns `Home Assistant HTTP 401` | Long-lived token is invalid or revoked | Rotate the token in Home Assistant and update 1Password item `personal-mcp-home-assistant` |
| Caller receives `403` on `/mcp` | Request included an `Origin` header | Call through Substrate's egress gateway without browser `Origin` headers |
