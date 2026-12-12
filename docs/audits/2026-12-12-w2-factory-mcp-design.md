# Remote MCP access to factory observations

A remote client needs an identity that both the gateway and the tool server understand. The assigned main revision has two distinct trust paths.

```mermaid
flowchart LR
    Browser -->|session cookie| Edge[Edge operator policy]
    Edge -->|checks signing keys| Authentik
    Actor -->|through egress| Gateway[Egress gateway]
    Gateway -->|actor bearer token| Observe
    Observe -->|checks tool and namespace| Reader
```

The gateway targets operator sign-in by default. Observe accepts POST requests, rejects a nonempty Origin and verifies the bearer before parsing JSON-RPC. Its repository endpoint has a separate audience and namespace limits. [Gateway policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/security-policy.yaml#L22-L34). [Handler.ServeHTTP](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L96-L147). [Observe endpoint registration](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/cmd/factory-observe/main.go#L172-L235).

## High priority: validate a token issued for the MCP resource

`edge.oidc` configures the browser callback, client secret and scopes. `edge.operatorAuthorization` reads the ID-token cookie, checks issuer and client audience, and caches the issuer's signing keys for 300 seconds. It copies the subject into a header and evaluates group claims under a default deny rule. The Kubernetes API route offers a closer model for bearer clients. It binds its own audience and group policy to the route. [Browser flow](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/_oidc.tpl#L3-L40). [Operator authorization](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/_oidc.tpl#L44-L93). [Kubernetes API policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/kube-api-route.yaml#L44-L81).

Register a dedicated MCP resource audience in Authentik before publishing a route. Require a signed access token from its configured issuer at the gateway and at a separate remote handler. Check expiry, intended token use and read permission before dispatch. Use the verified issuer and subject to select permissions. Keep the actor endpoints on their existing verifier. Independent validation costs another key cache and requires coordinated key rotation. It also covers requests that reach the backend directly.

**Check.** Exercise the route and handler with fixture keys. Admit a current access token with the read grant. Reject expired, wrong-audience and wrong-issuer tokens, browser ID tokens and unsigned identity headers. Require a bearer challenge for missing credentials. Rotate the fixture key and verify acceptance after cache refresh.

## High priority: define the read surface before mapping identities

`RepositoryReads` selects five operational tools. `Handler.call` checks the tool name before dispatch and intersects namespace limits with the reader's configured namespaces. Listing also uses `Handler.allowed`. An absent entry in the atespace map permits every configured tool. The wider catalog includes SQL access to transcripts. A successful sign-in alone cannot establish which records a person may read. [RepositoryReads](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L48-L65). [Catalog description](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L86-L94). [Call admission](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L211-L249). [Listing and policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L474-L503).

Give remote subjects an explicit profile with permitted tools and resource bounds. Start with named rollout targets. Add logs and metrics only after checking their namespace and query visibility independently. Reject unmapped subjects before listing or dispatch. For future mutations, use a separate action service with its own audience, credentials and explicit operation grants. This adds deployment work but keeps a read credential incapable of authorizing a write.

**Check.** Use the same identity for discovery and a direct call. Verify an allowed target succeeds and an unlisted tool, an out-of-profile target and an action each fail before backend access. Add an unmapped identity case with an empty catalog.

## Medium priority: budget expensive calls separately

Observe limits request bodies to 64 KiB, rejects batches and sets a 30-second timeout on each admitted call. Those bounds still permit concurrent calls. Edge already uses a local quota of 30 requests per minute on the invitation route. Its target reference confines that quota to one route. [Size limits](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L32-L35). [Body checks](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L139-L148). [Call deadline](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L219-L227). [Invitation quota](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml#L219-L235).

Give the remote route a local burst limit before tool execution. Bound concurrent backend reads by verified subject and tool cost after authentication. A local counter needs no shared store, but each replica admits its own budget. A shared budget adds a dependency when a strict cluster ceiling matters. Select limits from measured backend latency and replica count.

**Check.** Send simultaneous fixture calls through two replicas. Count admitted backend operations and throttled requests for each subject. Confirm a second subject can still read within its budget and cancellation releases capacity.

## Medium priority: correlate edge admission with tool outcomes

The proxy writes route, status and request ID as JSON to stdout. Observe records verifier refusals by reason and successful calls by actor, tool and result size. A denied tool name returns before the normal outcome log. JSON-RPC errors can travel in HTTP 200 responses, so proxy status alone cannot establish success. [Proxy access log](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/edge/chart/templates/gateway.yaml#L30-L43). [Verifier refusal](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L109-L126). [Response status](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L158-L168). [Tool admission](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L211-L221). [Outcome fields](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/observe/mcp.go#L335-L368).

Generate or normalize a request ID at the trusted ingress. Pass it to the handler and emit one outcome per call with a verified subject identifier, bounded tool label, decision and duration. Use fixed reason codes for rejected inputs. Exclude arguments, tokens, result text and upstream error bodies. This limits forensic detail while keeping SQL and log content out of audit records.

**Check.** Join proxy and handler events for a successful call and a denied call by request ID. Verify the denied call has a distinct outcome. Insert a synthetic marker in the arguments and assert it is absent from both logs.

This report requires only the cited source revision. Reverting it removes the document. The proposed routes, credentials and policies require separate implementation.
