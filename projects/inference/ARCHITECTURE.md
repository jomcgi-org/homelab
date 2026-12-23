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

The NetworkPolicy accepts port 8080 from the `grimoire` namespace and allows no egress. The cluster's baseline policy still allows DNS. Grimoire's own egress policies open the port to its API and worker pods only.

## Vectors

The server uses the Q8_0 file in the model image with bidirectional attention, mean pooling and no projection. `chart/golden.json` holds four vectors from these settings. Use the same model file, attention mode and pooling for questions and passages. A bidirectional question can still find a causal passage, but less often.

**Attention.** `voyage-4-nano` reads the words before and after each token. The model file does not say so, and llama.cpp then reads only the words before it (causal attention). In the bidirectional mode, the vectors plus the official projection match the official model: the cosine was 0.9994 or more for each of 1,915 passages. It also finds the right passage more often:

| Right passage comes first | 99 questions, 1,015 D&D passages | 900 questions, 900 SQuAD passages |
| --- | --- | --- |
| Causal | 59% | 66% |
| Bidirectional questions, causal passages | 71% | 80% |
| Bidirectional | 82% | 86% |
| Official model with its prompts, 1,024 of its 2,048 numbers | 79% | 86% |

**Stored vectors.** The retired hub cluster made [Grimoire's stored vectors](../grimoire/ARCHITECTURE.md#services-and-boundaries) in the causal mode, on llama.cpp b8643. New vectors of the same passages need a new model name in Grimoire. Its loader skips a passage that has a vector under the same name, and a search reads one name only. If both kinds share a name, a question finds a new passage less often than an old one. With 5% new passages in the D&D set, the rates were 51% and 71%.

Some stored vectors can also be wrong, because the hub's server had four slots. With its settings, 2 of 22 passages got a wrong vector (cosine 0.96 and 0.99), even with one request at a time.

**Voyage's API.** The vectors are not in the Voyage 4 space, because the model file has no projection. The cosine to a vector from the official model is about 0. A question from this server therefore finds nothing among documents that Voyage's API embedded. The official model file has the projection, and it also needs a new vector for every passage.

## Startup check

A pod gets requests only after its server gives the four vectors in `chart/golden.json`, each with a cosine of 0.999 or more. The startup probe runs `golden_check.py` in the pod. `serving_check.py` runs the same command in the container on a hosted runner.

**Why in the pod.** The server image holds 14 builds of llama.cpp's CPU code, and the server picks one when it starts. The cluster's Intel nodes get the build `alderlake`, which the hosted AMD runner of `serving_check.py` cannot start.

The original probe tests used causal vectors as the reference. The lowest cosine between the causal and bidirectional vectors is 0.691 in either direction.

| Server | Lowest cosine to the causal reference |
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
| Memory: 2 GiB | The peak was 1,474 MiB, with the longest input and then 12 requests at once. In 26 minutes of mixed load, memory rose to 1,101 MiB, and the last third of that time added 23 MiB an hour. The request equals the limit, because idle use is far below the peak. A request that Grimoire's client never sends, such as 40,000 inputs at once, still exceeds the limit. The server then restarts. |
| No prompt cache | An embedding server does not reuse prompts, and the cache can grow to 8 GiB. |
| CPU: 4 threads, 2 requested | The request is the pod's share of a busy node. The pod has no CPU limit, so all four threads run on an idle node. |
| Liveness: one minute | `/health` answered in 100 ms or less under full load with half a CPU. A restart drops every queued request. |

## Speed

Grimoire's bulk jobs put up to 64 passages and 12,000 characters in one batch, and wait 180 seconds for the reply. A hosted AMD runner needed these times for five times as much text. AVX-512 was off, because the cluster's processors do not have it.

| Batch of 60,000 characters | Tokens | 4 CPUs | 2 CPUs |
| --- | --- | --- | --- |
| 64 passages | 17,685 | 30 s | 62 s |
| 5 passages of prose | 18,307 | 74 s | 144 s |
| 5 tables | 39,854 | 285 s | not measured |

One long table alone can take a minute. After a timeout the jobs split the batch. At this speed, 40,000 passages need 5 to 11 hours, and the time grows with their length. The cluster's own times are not measured.

**Search during a load.** The server handles one request at a time, in the order of arrival. A player's search waits for each batch in front of it. These times are for 4 CPUs:

| Batches of the load | Median wait | Longest wait | Searches above 15 s |
| --- | --- | --- | --- |
| 64 passages, 60,000 characters | 18 s | 137 s | 62 of 101 |
| 8 passages, 7,500 characters | 2 s | 41 s | 15 of 101 |

Small batches load as fast, because the server computes one passage at a time. Search and chat now wait 4 seconds for the vector of a question ([HOME-2584](https://factory-plan.jomcgi.dev/factory/issue/HOME-2584)).

## Replacement

An upgrade starts the new pod, waits until it passes the startup check, and then stops the old one. Both versions answer for some seconds, so an upgrade that changes the vectors can mix two kinds in one load. A request that the old pod still works on fails. Grimoire's bulk jobs send it again, and a search answers without the vector.

The namespace quota holds three pods: the two of an upgrade, and the replacement for a pod on a lost node, which still counts. On 2026-12-21 the quota held one pod when a node failed. It refused the replacement 12 times in 23 seconds, and the replacement started 46 minutes later.

The parent protects child Applications from pruning. To retire the service, remove its Application by hand. Grimoire's vectors and the registry images stay.

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| Embed the stored passages again | [HOME-2576](https://factory-plan.jomcgi.dev/factory/issue/HOME-2576) | `designed`: before Grimoire's client goes on |
