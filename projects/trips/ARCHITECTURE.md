# Trips architecture

```mermaid
flowchart LR
  Camera --> Gateway --> Ingest
  Ingest --> Originals
  Ingest --> Postgres
  Originals --> Export
  Postgres --> Export
  Export --> Garage --> R2
```

| Component | Untrusted input | Credentials held |
| --- | --- | --- |
| ingest | Authenticated multipart uploads | Private originals volume and Trips database writer |
| export | Trip metadata and approved photo bytes | Read access to private state and the public Garage claim's read and write key |

## Direction

Trips is not deployed on the factory cluster, and the hub retired on 2026-11-25
(no live hub routing or uploads remain to quiesce).
[HOME-560](https://factory-plan.jomcgi.dev/factory/issue/HOME-560) staged the
factory chart, and [HOME-554](https://factory-plan.jomcgi.dev/factory/issue/HOME-554)
tracks any future restoration from the retained backups and Garage buckets.
