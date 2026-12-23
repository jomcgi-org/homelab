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

A failure of `check_golden_vectors` means that the server gives other vectors than before. Grimoire must then embed every passage again under a new model name, before its client uses the new server ([reason](ARCHITECTURE.md#vectors)).

1. Run the check with `-- --print-golden` after the target.
2. Replace `golden.json` with the output.

### Check a rollout

1. Run `kubectl -n inference rollout status deployment/inference-embeddings`.
2. Read the start of the log: `kubectl -n inference logs deployment/inference-embeddings`. Expect `n_slots = 1` and no error.
3. Read the arguments: `kubectl -n inference get deployment inference-embeddings -o jsonpath='{.spec.template.spec.containers[0].args}'`. Expect `qwen3.attention.causal=bool:false`, because no log line shows the attention mode.
4. For a full test, send a request from a `grimoire-campaign` API pod. Only Grimoire's API and worker pods can reach the server, and this step needs exec access. POST `{"input": ["test"], "model": "voyage-4-nano"}` to `http://inference-embeddings.inference:8080/v1/embeddings`. Expect one vector with 1,024 numbers.
