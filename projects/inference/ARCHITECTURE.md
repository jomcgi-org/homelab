# Inference

```mermaid
flowchart LR
  Grimoire -->|POST /v1/embeddings| Service --> llama[llama-server]
  model[GGUF image volume] --> llama
```

## Direction

The inference Application installs one CPU llama-server replica. Its ClusterIP accepts TCP port 8080 from the Grimoire namespace. The pod needs two available CPUs, 12 GiB of allocatable memory, OCI image volume support and the GHCR pull credential reconciled by the 1Password operator.

The server reads the GGUF from a read-only model image. Recreate upgrades release the previous replica's memory before starting its replacement. After sync, check readiness and POST a short input with model `voyage-4-nano` to `/v1/embeddings` from Grimoire. Expect one vector with 1024 entries. The [stored vectors of Grimoire](../grimoire/ARCHITECTURE.md#services-and-boundaries) need this model and this size.

The chart owns no persistent data. The parent protects child Applications from pruning, so retiring the service requires explicit removal of its Application. Existing Grimoire vectors and registry artifacts survive retirement.

| Component | Untrusted input | Credentials held |
| --- | --- | --- |
| llama-server | Embedding requests from Grimoire | None |
| Kubelet | Server and model images | Namespace registry pull credential |
