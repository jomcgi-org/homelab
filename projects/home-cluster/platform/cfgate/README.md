The factory tunnel Gateway and its Secrets live in `cfgate-system`.
cfgate v0.2.0-alpha.11 starts a cluster-wide Secret informer. The factory
source patch `secret-cache.patch` scopes that informer to `cfgate-system`.
It leaves Gateway and HTTPRoute watches at their existing scope.

The `cfgate factory image` workflow
(`.github/workflows/cfgate-factory-image.yml`) applies the patch to upstream
commit `d5bebc42cc27f606ca84aa3d3681071e5f991fcd`, runs
`go test ./cmd/manager ./internal/controller` and builds the controller image.
A pull request discards the image. A push to main that changes the patch
publishes it to `ghcr.io/jomcgi-org/homelab/cfgate-factory`, and the job
summary prints its digest.

`resources/kustomization.yaml` pins that digest and removes the Secret rule
from the ClusterRole. The controller has Secret access only in
`cfgate-system`; `resources:secret_rbac_test` checks the rendered bindings.
To upgrade cfgate, update the commit in the workflow, check that the patch
applies, and pin the new digest.
