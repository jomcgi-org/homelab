# `cloudflare` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryEgressIPChanged` | The egress IP that Cloudflare sees differs from an address of the last hour. It fires at the first scrape of the new address, names both addresses and clears 1 h later |
| `CloudflareCredentialRefused` | Cloudflare refuses a factory API token with HTTP 401 or 403 for 5 min. The message names the token and the current egress IP. The R2 keys are not tested |
