# Collector alerts

| Alert | Fires when |
| --- | --- |
| `OtelExportFailing` | A collector exporter has failed deliveries for 15 minutes. Check the exporter logs for backend errors and rejected batches. |
| `OtelExportVolumeHigh` | Collectors sent over 400,000 log records in 24 hours. Compare sent log records by exporter and pod to locate the increase. The alert clears after 15 minutes at or below the limit. |
| `OtelSpansDiscarded` | The collector allowlist has discarded spans for 30 minutes. Check which clients are sending spans and compare their service names with the configured allowlist. |
