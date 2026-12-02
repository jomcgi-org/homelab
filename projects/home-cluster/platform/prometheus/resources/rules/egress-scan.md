# `egress-scan` alerts

| Alert | Fires when |
| --- | --- |
| `EgressScanDetectorFailing` | The egress scanner detector had a call with no verdict (timeout, budget, oversize, error or panic) in the last 5 min (warning). With enforce mode and failure mode deny, each one denied a request. See the [scanner alerts](../../../substrate/egress-scan/README.md#alerts) |
| `EgressScanBlockSpike` | The scanner found 5 or more credential block findings for one route in the last 5 min (warning). It counts in observe mode too |
| `EgressScanScrapeDown` | Fewer than 2 egress scanner pods (the chart replica count) answer the scrape for 5 min (warning) |
