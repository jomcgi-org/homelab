# Inference

The factory cluster serves embeddings for Grimoire with llama.cpp on CPU.
Design and reasons: [architecture](ARCHITECTURE.md).

## Operate

### Check a change to the server

Run this check before you change the server image, the model or a server argument. It takes about five minutes. It starts the chart's container under the chart's limits on a hosted runner, and prints one `PASS` or `FAIL` line for each rule.

```bash
source bazel/tools/ci/runner-resources.env
bb remote --os=linux --arch=amd64 --container_image="$CI_RUNNER_IMAGE" \
  --runner_exec_properties=include-secrets=true \
  --runner_exec_properties=init-dockerd=true \
  --runner_exec_properties=EstimatedFreeDiskBytes=40GB \
  --runner_exec_properties=EstimatedCPU=8 \
  --script='
    printf "%s\n" "$GHCR_TOKEN" | ./bazel/tools/ci/registry-login.sh ghcr.io jomcgi
    ./bazel/sync/sync-all.sh
    bazel run --config=ci //projects/inference:serving_check'
```

### Accept new vectors

A failure of `check_golden_vectors` means that the server's vectors differ from those in `chart/golden.json`. The startup probe keeps the pod out of service until its vectors match.

1. Run the check with `-- --print-golden` after the target.
2. Replace `chart/golden.json` with the output, and roll the change out.
3. Before Grimoire uses the new server, embed every stored passage again under a [new model name](ARCHITECTURE.md#vectors).

### Check a rollout

1. Run `kubectl -n inference rollout status deployment/inference-embeddings`. The rollout finishes only when the new pod passes the [startup check](ARCHITECTURE.md#startup-check).
2. If it does not finish, run `kubectl -n inference get events --field-selector reason=Unhealthy`. The event gives the reason, for example `cosine 0.83916 to the golden vector of 'Which spell lets a wizard see through wa'`. The old pod still answers. Lower the chart pin to go back.
3. Read the start of the log: `kubectl -n inference logs deployment/inference-embeddings`. Expect `n_slots = 1` and no error.
4. Read the arguments: `kubectl -n inference get deployment inference-embeddings -o jsonpath='{.spec.template.spec.containers[0].args}'`. Expect `qwen3.attention.causal=bool:false`, because no log line shows the attention mode.
5. To test the network path too, send a request from a `grimoire-campaign` API pod. Only Grimoire's API and worker pods can reach the server, and this step needs exec access. POST `{"input": ["test"], "model": "voyage-4-nano"}` to `http://inference-embeddings.inference:8080/v1/embeddings`. Expect one vector with 1,024 numbers.
