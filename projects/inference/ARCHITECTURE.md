# Inference architecture

One llama.cpp server makes vectors from Grimoire's text with the model `voyage-4-nano`. It runs on CPU in the factory cluster and stores no data. Grimoire has a client for it. The client is off today, because the campaign chart does not set `EMBEDDING_URL`.

```mermaid
flowchart LR
  G["Grimoire (untrusted text)"] -- "POST /v1/embeddings, port 8080" --> L[llama-server]
  R[GHCR] -- "server and model images, by digest" --> K
  subgraph T ["trusted: holds the registry pull credential"]
    K[kubelet]
  end
  K -- "read-only model volume" --> L
```

| Component | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- |
| llama-server | Returns one vector of 1,024 numbers for each input | Embedding requests from Grimoire | None |
| Kubelet | Pulls the server image and the model image | Server and model images | Namespace registry pull credential |
| `serving_check.py` | Runs the chart's container on a hosted runner and tests the rules on this page | Server and model images | The runner's registry credential |

The NetworkPolicy accepts port 8080 from the `grimoire` namespace and allows no egress. Grimoire's own egress policies open the port to its API and worker pods only.

## Vectors

Two vectors are comparable only if the same model file, attention mode and pooling made them. The server uses the Q8_0 file in the model image with causal attention, mean pooling and no projection. The retired hub cluster made [Grimoire's stored vectors](../grimoire/ARCHITECTURE.md#services-and-boundaries) with the same file and modes on llama.cpp b8643. `chart/golden.json` holds four vectors from that version. Versions b8643 and v1.2.0 gave a cosine of 0.9997 or more for each of 57 texts.

Some stored vectors can be wrong, because the hub's server had four slots. With its settings, 2 of 22 passages got a wrong vector (cosine 0.96 and 0.99), even with one request at a time.

The vectors are not in the Voyage 4 space. The model card asks for bidirectional attention and a projection. The cosine to a vector from the official model is about 0. A query from this server therefore finds nothing among documents that Voyage's API embedded. A change of attention mode needs a new vector for every stored passage.

## Startup check

A pod gets requests only after its server gives the four vectors in `chart/golden.json`, each with a cosine of 0.999 or more. The startup probe runs `golden_check.py` in the pod.

**Why in the pod.** The server image holds 14 builds of llama.cpp's CPU code, and the server picks one when it starts. The cluster's Intel nodes get the build `alderlake`, which the hosted AMD runner of `serving_check.py` cannot start.

| Server | Lowest cosine of the four texts |
| --- | --- |
| `alderlake` in Intel's emulator, and 12 builds on the hosted runner | 0.9999 |
| Another RoPE frequency base | 0.983 |
| Bidirectional attention | 0.691 |
| Vector of the last token, or of the first | 0.603 and 0.546 |

**A pod with wrong vectors** never becomes ready. An upgrade then stops, the old pod still answers, and `ArgoCDAppStuck` fires after about 70 minutes. After a node loss there is no old pod, and Grimoire gets an error. A wrong vector would give no error and would stay in Grimoire's database.

**What the check does not cover.** The four texts are short. The old version b8643 passed the check, and then gave 3 of 12 long inputs a wrong vector under load. `serving_check.py` tests long inputs and load.

**Cost.** The check took 0.3 seconds on an idle runner and up to 7 seconds on a full one. It uses the Python of the server image. An image without Python stops an upgrade, as wrong vectors do.

## Limits

| Setting | Reason |
| --- | --- |
| Longest input: 8,192 tokens | Pooling needs the whole input in one physical batch. A longer input gets HTTP 500. Grimoire's chunk loader then embeds the beginning of the text. |
| One slot | On b8643, four slots shared the context. Four requests at once overflowed it, and the server returned wrong vectors with HTTP 200 (cosine 0.66). On v1.2.0, `--parallel 4` gives each slot only 2,048 tokens, and a context for four long inputs does not fit in 2 GiB. Requests wait in a queue instead. |
| Flash attention | Without it, one input of 8,192 tokens needs about 5 GiB. |
| Memory: 2 GiB | The peak was 1,474 MiB, with the longest input and then 12 requests at once. The request equals the limit, because idle use is far below the peak. A request that Grimoire's client never sends, such as 40,000 inputs at once, still exceeds the limit. The server then restarts. |
| No prompt cache | An embedding server does not reuse prompts, and the cache can grow to 8 GiB. |
| CPU: 4 threads, 2 requested | The request is the pod's share of a busy node. The pod has no CPU limit, so all four threads run on an idle node. |
| Liveness: one minute | `/health` answered in 85 ms or less under full load with half a CPU. A restart drops every queued request. |

## Speed

Grimoire's bulk jobs put up to 64 passages and 12,000 characters in one batch, and wait 180 seconds for the reply. A hosted AMD runner needed these times for five times as much text. AVX-512 was off, because the cluster's processors do not have it.

| Batch of 60,000 characters | Tokens | 4 CPUs | 2 CPUs |
| --- | --- | --- | --- |
| 64 passages | 18,813 | 32 s | 61 s |
| 5 passages of prose | 18,387 | 59 s | 111 s |
| 5 tables | 39,854 | 208 s | 375 s |

With two CPUs, 12,000 characters of tables therefore take about 75 seconds. After a timeout the jobs split the batch. Search and chat wait 4 seconds for the vector of a question. The cluster's own times are not measured.

## Replacement

An upgrade starts the new pod, waits until it passes the startup check, and then stops the old one. Both versions answer for some seconds, so an upgrade that changes the vectors can mix two kinds in one load. A request that the old pod still works on fails. Grimoire's bulk jobs send it again, and a search answers without the vector.

The namespace quota holds three pods: the two of an upgrade, and the replacement for a pod on a lost node, which still counts. On 2026-12-21 the quota held one pod when a node failed. It refused the replacement 12 times in 23 seconds, and the replacement started 46 minutes later.

The parent protects child Applications from pruning. To retire the service, remove its Application by hand. Grimoire's vectors and the registry images stay.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Choose the attention mode and embed the stored passages again | [HOME-1853](https://factory-plan.jomcgi.dev/factory/issue/HOME-1853) | `designed`: Joe chooses the mode |
