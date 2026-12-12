# Where Discord delivery can go quiet

Alertmanager can receive a successful webhook response even when the relay processes zero alerts. A Discord timeout has the opposite ambiguity. Discord may accept a message before the relay records success. The evidence below describes the main revision linked in each section.

```mermaid
flowchart LR
  P[Prometheus] -->|evaluates rules| A[Alertmanager]
  A -->|grouped webhook| R[alert-relay]
  R -->|polls scrape-down rule| P
  A -->|direct receiver| D[Discord]
  R -->|one embed per alert| D
  A -->|healer covering| S[silent receiver]
```

## Which alerts reach the relay?

The stack imports the base resources and generates the Alertmanager configuration. The default route groups by alertname and node. It waits 30 seconds initially, updates groups at five-minute intervals and repeats after 12 hours. Quota alerts extend the repeat interval to 120 hours. Semgrep and suspend-timeout routes group by all labels and omit resolutions. Connector-stalled notifications also omit resolutions and skip the initial wait. Guarded-push alerts go immediately to the delivery owner and continue to the relay. Notification failures and relay outages use direct Discord delivery. [Stack configuration][stack] and [route tree][route].

The healer covering alert uses an empty receiver and inhibits stuck alerts for the same application. Quota inhibition compares grants. Node rules compare nodes and filesystem rules compare node and mount. The no-writer rule suppresses writer-flapping without an equality condition. These decisions occur before relay counters increment. Direct Discord templates concatenate each alert's summary, action and runbook. They bypass relay formatting and delivery counters. [Inhibition and receivers][receivers].

## High priority: distinguish an empty notification from delivery

`ServeHTTP` limits the body to 8 MiB and rejects decoding errors and versions other than 4. Missing, null and empty alert lists all execute zero iterations and return 204. The decoder also ignores a sender's truncated-alert count. A partial batch can therefore look complete. Reject empty lists and count reported omissions separately. Rejecting a partial batch would also delay valid alerts. Test all three empty forms, then submit one valid alert with a positive omission count. Assert the response, Discord request count and omission counter independently. [ServeHTTP][handler].

## High priority: preserve delivery under rate limits

`deliver` rebuilds each request from the same multipart body. Only HTTP 429 triggers local retries, with at most four posts. `retryDelay` accepts fractional seconds and HTTP dates, caps waits at ten seconds and defaults to one second. A long cooldown can exhaust all attempts before Discord accepts traffic. Other non-2xx responses and transport errors fail immediately. The handler attempts later alerts sequentially and returns 502 if any delivery fails. [deliver and retryDelay][retry] and [ServeHTTP][handler].

Honor the cooldown across requests to the same destination. Waiting inside the handler delays later alerts. Deferring a batch to its sender reduces handler time but requires replay. With a fake clock, return 429 with a 60-second delay, then accept the batch. Check that concurrent requests respect the deadline and that cancellation releases waiting handlers.

## Medium priority: measure replay across restarts

`deliverWithKey` caches successes for 15 minutes and shares concurrent results. Ordinary keys include fingerprint, status and UTC start time. A resolution can follow a firing immediately. Missing fingerprints bypass both maps. Restarts discard both maps. If Discord accepts a post and its response is lost, the relay records failure and replay can post twice. Persisting confirmed successes would cover restarts at the cost of shared state. It would still leave ambiguous acknowledgments. Extend the partial-batch and overlap tests with a fresh relay instance and a lost response. Count Discord receipts separately from successful responses. [Delivery keys and counters][keys] and [retry and overlap tests][tests].

## Medium priority: check the scope of fallback suppression

`pollScrapeDown` checks Prometheus every minute and returns after the first firing scrape-down rule. It needs a parseable response date. The poll and webhook share a synthetic fingerprint and a 12-hour cache. A webhook start within the poll's observation interval matches the incident. If the rule gains another independent label set, the first match can hide the second. Poll failures only produce a log entry. Track poll success time and test two simultaneous label sets before expanding the rule. Per-instance keys require a stable identity common to both sources. [deliveryKey.matches][keys] and [pollScrapeDown and main][poll].

## Medium priority: quote labels where the expression is built

The connector rule uses printf with %q to produce a quoted PromQL label value. Workload rules put interpolated names inside literal quotes. Those Kubernetes names ordinarily have restricted characters. Copying that template to a free-form label would make quotes and backslashes change the expression. The relay URL-encodes the finished expression for the range query. `exploreURL` also JSON-encodes the pane before URL encoding. Neither transport encoding repairs a malformed PromQL string. Prefer quoted substitution in rule templates. It adds template syntax but preserves the original label value. Render a fixture with quotes and backslashes, parse the expression and compare the matcher value with the input. [Connector rule][quoted], [workload rules][raw], [graph][graph] and [exploreURL][format].

## Low priority: keep links usable when text grows

`message` falls back from summary to alertname. Critical firing alerts use red and other firing alerts use orange. Resolutions use a green title and rounded duration. `clip` counts UTF-16 units. The firing description reserves room for the start time and a fitting runbook, then prioritizes action over description. Factory runbook links encode label names and values with url.Values. Appending a literal question mark mishandles existing queries and fragments. Other runbook links pass directly into Markdown. Parse and merge the query before formatting the link. Define precedence for existing keys. Test a fragment, an existing key and a label containing an ampersand by decoding the final destination. [clip, exploreURL and message][format].

An Explore URL over 2048 bytes disappears. A failed graph query drops the image, logs the error and still posts the embed. A delivered counter therefore measures Discord acceptance even when diagnostic context disappears. Add a bounded graph outcome counter if operators need that distinction. It adds a metric series per outcome. Force an unusable query result and verify one text delivery and one graph failure. [graph][graph], [deliver][retry] and [delivery counters][keys].

The rendered installation needs distinct relay, direct and delivery-owner webhook keys. The cutover test checks the volume mappings and relay ordering. Reverting this report removes only the document. [test_receiver_cutover][cutover].

[stack]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/stack/kustomization.yaml#L4-L21
[route]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/stack/alertmanager.yml#L3-L41
[receivers]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/stack/alertmanager.yml#L43-L95
[cutover]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/stack/rollout_test.py#L42-L141
[handler]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main.go#L315-L350
[retry]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main.go#L138-L207
[keys]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main.go#L209-L313
[poll]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main.go#L353-L421
[tests]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main_test.go#L169-L265
[format]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/main.go#L39-L126
[graph]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/alert-relay/graph.go#L41-L105
[quoted]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L45
[raw]: https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L20-L35
