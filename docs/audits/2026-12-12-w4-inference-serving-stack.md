# Inference serving stack

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `ad4ac3eddf`](https://github.com/jomcgi-org/homelab/blob/ad4ac3eddfca5b80d69c690ba56832f806229cb8/docs/audits/2026-12-12-w4-inference-serving-stack.md)._

## Grimoire campaign wiring and intended request path

```mermaid
flowchart LR
    C[Campaign play embedder] -->|EMBEDDING_URL unset| E[Skip run]
    C -.->|if configured for the inference Service| A[EmbeddingClient]
    A -->|POST /v1/embeddings| S[inference-embeddings]
    S -->|forward TCP 8080| L[llama-server]
    M[GGUF image volume] -->|supply model file| L
```

The campaign chart leaves `EMBEDDING_URL` unset. The client defaults to an empty base URL, so the play embedder skips the run before making a request. The Grimoire architecture names the inference Service on port 8080 as the intended destination once configured. [Campaign values](../../projects/grimoire/campaign/chart/values.yaml#L193-L203), [rendered environment test](../../projects/grimoire/campaign/chart/campaign_chart_test.py#L349-L351), [client default](../../projects/grimoire/api/grimoire/inference.py#L129), [worker guard](../../projects/grimoire/api/grimoire/jobs.py#L275-L279), [intended destination](../../projects/grimoire/ARCHITECTURE.md#L43).

With that base URL configured, the client posts texts and a model alias, raises on HTTP errors and sorts returned vectors by index. The ClusterIP selects the embeddings pod. The namespace policy permits ingress from Grimoire on TCP 8080 and supplies no egress allowance. The server mounts the model read-only. [Client](../../projects/grimoire/api/grimoire/inference.py#L148-L163), [Service](../../projects/inference/chart/templates/service.yaml#L10-L20), [policy](../../projects/inference/chart/templates/networkpolicy.yaml#L7-L17), [mounts](../../projects/inference/chart/templates/deployment.yaml#L91-L105).

## Placement, startup and recovery

Argo CD installs chart 0.1.3 in a restricted namespace and retries sync indefinitely with backoff from five seconds to three minutes. A fresh install needs the parent application’s registry item reference, operator-reconciled pull secret, OCI image volume support and enough allocatable resources on one node. The chart owns no persistent data. Retiring the service requires explicit Application removal and leaves existing vectors and registry artifacts. [Application](../../projects/inference/deploy/application.yaml#L11-L40), [parent replacement](../../projects/home-cluster/platform/kustomization.yaml#L71-L83), [pull item](../../projects/inference/chart/templates/onepassworditem.yaml#L1-L14), [lifecycle](../../projects/inference/ARCHITECTURE.md#L11-L20).

One replica requests two CPUs and 12 GiB with a 12 GiB memory limit and a 256 MiB memory-backed shared volume. The digest-pinned CUDA image runs four threads with zero GPU layers. The pod specifies neither a GPU request nor node placement constraints. The namespace CPU request quota and both memory quotas fit exactly one replica. Recreate releases the old pod first, so scheduling, image pulls and model load extend the interval without a ready endpoint. [Pod](../../projects/inference/chart/templates/deployment.yaml#L10-L61), [resources](../../projects/inference/chart/templates/deployment.yaml#L85-L105), [library defaults](../../projects/shared/helm/factory-library/chart/values.yaml#L1-L12), [overrides](../../projects/inference/chart/values.yaml#L1-L5), [quota rendering](../../projects/shared/helm/factory-library/chart/templates/_helpers.tpl#L113-L138).

Model discovery sorts GGUF files within two levels, excludes mmproj files and picks the first match. An empty result logs an error and exits. Several matches can silently change model selection. The model image uses a tag and IfNotPresent, so different node caches could supply different content. [Discovery](../../projects/inference/chart/templates/deployment.yaml#L46-L56), [image volume](../../projects/inference/chart/templates/deployment.yaml#L97-L105).

## Health and observability

Startup permits 60 failed checks five seconds apart after a ten-second initial delay. Readiness and liveness then both use three failures ten seconds apart on the same health path, with no explicit timeout. A sustained slow response can withdraw the endpoint and restart the sole replica. The render test checks probe paths and ports. The documented functional check goes further by posting a short input and checking for one 1,024-entry vector. [Probes](../../projects/inference/chart/templates/deployment.yaml#L66-L84), [test](../../projects/inference/chart/chart_render_test.py#L28-L50), [functional check](../../projects/inference/ARCHITECTURE.md#L11-L13).

The server enables metrics. The tested resource inventory contains neither a monitor nor an alert, and only Grimoire has an ingress allowance in this chart. Live scrape coverage remains unverified. Container output identifies the selected model or missing file. Client warnings record attempt, delay and error. [Server](../../projects/inference/chart/templates/deployment.yaml#L49-L65), [inventory and ingress](../../projects/inference/chart/chart_render_test.py#L53-L82), [client logging](../../projects/grimoire/api/grimoire/inference.py#L165-L182).

## Request bounds and cancellation
Interactive chat retrieval and batch extraction share this client. Chat skips blank queries and an unconfigured endpoint. A configured but unavailable endpoint can hold the turn through retries before retrieval logs an exception and returns no grounding passages. Extraction awaits each batch before passing its vectors to storage, so a slow request delays that write. [Chat retrieval](../../projects/grimoire/api/grimoire_chat/retrieval.py#L409-L451), [entity extraction](../../projects/grimoire/api/grimoire/extract.py#L1954-L1975), [job client](../../projects/grimoire/api/grimoire/jobs.py#L190-L192).

Each attempt opens an async client with a five-second connect timeout and a configurable timeout for other phases (default 60 seconds). Network errors, read timeouts and HTTP 5xx can retry. HTTP 429 and write timeouts fall outside the predicate. Awaited requests release their client before backoff. Asyncio cancellation propagates through POST or sleep because the loop catches Exception. There is no separate cancellation message or explicit server deadline in the launch arguments. Whether compute stops on disconnect is unverified. [Predicate](../../projects/grimoire/api/grimoire/inference.py#L49-L63), [retry loop](../../projects/grimoire/api/grimoire/inference.py#L83-L110), [configuration and request](../../projects/grimoire/api/grimoire/inference.py#L129-L163), [async sleep](../../projects/grimoire/api/grimoire/inference.py#L174-L183), [server flags](../../projects/inference/chart/templates/deployment.yaml#L55-L61).

Twelve failures can sleep for 2, 4, 8, 16 and then eight intervals of 30 seconds, totaling 270 seconds within the default 300-second sleep budget. The last sleep delays the error without another attempt. Twelve attempts spending 60 seconds each waiting for a response would take 990 seconds including backoff, before other phases. This illustrates why the sleep budget cannot bound wall time. Existing tests cover recovery from 503, terminal 401, malformed structure and prospective sleep accounting. [Accounting](../../projects/grimoire/api/grimoire/inference.py#L83-L110), [defaults](../../projects/grimoire/api/grimoire/inference.py#L129-L133), [retry parameters](../../projects/grimoire/api/grimoire/inference.py#L174-L183), [tests](../../projects/grimoire/api/grimoire/inference_test.py#L75-L137).

## Ranked follow-up findings

Impact and effort are engineering estimates. Ranking prioritizes caller availability and correctness.

| Rank | Impact / effort | Failure and proposed verification |
| --- | --- | --- |
| 1 | High / medium | Requests can outlive the intended wait. Apply one monotonic deadline across attempts and sleeps, skip the terminal sleep and test cancellation during both phases. [Retry loop](../../projects/grimoire/api/grimoire/inference.py#L83-L101), [transport](../../projects/grimoire/api/grimoire/inference.py#L148-L156). |
| 2 | High / medium | Replacement interrupts service. Measure time to first valid vector after a cold start. If uninterrupted upgrades are required, reserve capacity and quota for two pods before testing rolling replacement under traffic. [Strategy](../../projects/inference/chart/templates/deployment.yaml#L10-L14), [reservation](../../projects/inference/chart/templates/deployment.yaml#L85-L90), [quota](../../projects/inference/chart/values.yaml#L1-L5). |
| 3 | High / small | The client accepts missing or duplicate indices and unchecked vector sizes. Check cardinality, index coverage and dimensions before returning results. Add duplicate-index and truncated-response fixtures. [Client](../../projects/grimoire/api/grimoire/inference.py#L138-L163), [sorting test](../../projects/grimoire/api/grimoire/inference_test.py#L29-L55), [dimensions](../../projects/inference/ARCHITECTURE.md#L11-L13). |
| 4 | Medium / small | First-match discovery and node caching can conceal model drift. Pin the model digest, require one intended GGUF and test empty and ambiguous volumes. [Discovery](../../projects/inference/chart/templates/deployment.yaml#L46-L56), [volume](../../projects/inference/chart/templates/deployment.yaml#L97-L105). |
| 5 | Medium / medium | Slow health responses can trigger withdrawal and restart together. Exercise concurrent embeddings under CPU contention, set explicit probe timeouts and test that readiness can recover before liveness restarts the server. [Thread count](../../projects/inference/chart/templates/deployment.yaml#L55-L61), [probe thresholds](../../projects/inference/chart/templates/deployment.yaml#L66-L90). |
| 6 | Medium / small | Metrics collection from a separate namespace needs a permitted network path. Verify scrape success from the intended collector and test an alert during a controlled readiness failure. [Metrics flag](../../projects/inference/chart/templates/deployment.yaml#L55-L65), [ingress](../../projects/inference/chart/templates/networkpolicy.yaml#L7-L17). |
