# Cancellation and resource ownership in factory-run and factory-observe

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `a9c69256f6`](https://github.com/jomcgi-org/homelab/blob/a9c69256f6c3d138fedb5911c98d0c89043bcde8/docs/audits/2026-12-12-w8-concurrency-goroutines-run-observe.md)._

Source review at `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Test references describe assertions in the checkout. Runtime outcomes were not measured.

## Request and process lifetimes

**Run admission and RPCs.** HTTP verification and dispatch inherit the request context. Run derives one deadline for Create, Resume and router execution. Call starts its budget before discovery. The actor adapter forwards the context into unary RPCs and the preview interceptor derives metadata from it. [projects/factory/run/mcp.go:261-304](../../projects/factory/run/mcp.go#L261-L304) [projects/factory/run/mcp.go:448-449](../../projects/factory/run/mcp.go#L448-L449) [projects/factory/run/mcp.go:484-512](../../projects/factory/run/mcp.go#L484-L512) [projects/factory/run/mcp.go:567-572](../../projects/factory/run/mcp.go#L567-L572) [projects/factory/run/ateclient.go:63-98](../../projects/factory/run/ateclient.go#L63-L98) [projects/factory/run/ateclient.go:140-142](../../projects/factory/run/ateclient.go#L140-L142)

**Child ownership.** Run and forked call each defer one Delete after a successful Create. Delete gets a fresh ten-second budget even after caller cancellation. Missing children are tolerated. Other delete failures are recorded without retry. The active gauge decrements on handler exit even if deletion failed. An ambiguous Create result can leave a child whose name the handler knows but never deletes. [projects/factory/run/mcp.go:49](../../projects/factory/run/mcp.go#L49) [projects/factory/run/mcp.go:451-454](../../projects/factory/run/mcp.go#L451-L454) [projects/factory/run/mcp.go:484-510](../../projects/factory/run/mcp.go#L484-L510) [projects/factory/run/mcp.go:687-718](../../projects/factory/run/mcp.go#L687-L718) [projects/factory/run/run_test.go:492-580](../../projects/factory/run/run_test.go#L492-L580) [projects/factory/run/run_test.go:621-679](../../projects/factory/run/run_test.go#L621-L679) [projects/factory/run/run_test.go:1115-1214](../../projects/factory/run/run_test.go#L1115-L1214)

**HTTP clients and shared state.** Discovery and router HTTP requests carry the caller context and defer body closure. Cache lookup and publication copy slices under the mutex. Concurrent misses can perform duplicate probes, and a failed probe can publish static fallback until expiry. TLS callbacks share a locked file cache. Existing tests exercise bounded output, tenant isolation and stable advertised tools. [projects/factory/run/discover.go:114-132](../../projects/factory/run/discover.go#L114-L132) [projects/factory/run/discover.go:362-415](../../projects/factory/run/discover.go#L362-L415) [projects/factory/run/router.go:116-131](../../projects/factory/run/router.go#L116-L131) [projects/factory/run/tls.go:28-48](../../projects/factory/run/tls.go#L28-L48) [projects/factory/run/tls.go:88-120](../../projects/factory/run/tls.go#L88-L120) [projects/factory/run/run_test.go:821-893](../../projects/factory/run/run_test.go#L821-L893) [projects/factory/run/run_test.go:974-1114](../../projects/factory/run/run_test.go#L974-L1114)

**Run process exit.** Verifier refresh follows the signal context. Two listeners report to a channel sized for both sends. An unexpected listener error returns before shutting down the sibling. Signal exit shares a fifteen-second drain budget across both servers and ignores drain errors before deferred gRPC close. The command test covers flags. [projects/factory/run/cmd/factory-run/main.go:117-135](../../projects/factory/run/cmd/factory-run/main.go#L117-L135) [projects/factory/run/cmd/factory-run/main.go:165-172](../../projects/factory/run/cmd/factory-run/main.go#L165-L172) [projects/factory/run/cmd/factory-run/main.go:225-250](../../projects/factory/run/cmd/factory-run/main.go#L225-L250) [projects/factory/run/cmd/factory-run/main_test.go:8](../../projects/factory/run/cmd/factory-run/main_test.go#L8)

**Observe process exit.** Verifier loops receive the signal context. Shutdown starts in a goroutine. Closing the listener lets ListenAndServe return before Shutdown finishes waiting for handlers. The owner can consequently close database handles and exit during an active read. Repository admission coverage does not coordinate a draining handler. [projects/factory/observe/cmd/factory-observe/main.go:60-62](../../projects/factory/observe/cmd/factory-observe/main.go#L60-L62) [projects/factory/observe/cmd/factory-observe/main.go:121](../../projects/factory/observe/cmd/factory-observe/main.go#L121) [projects/factory/observe/cmd/factory-observe/main.go:146-156](../../projects/factory/observe/cmd/factory-observe/main.go#L146-L156) [projects/factory/observe/cmd/factory-observe/main.go:182-207](../../projects/factory/observe/cmd/factory-observe/main.go#L182-L207) [projects/factory/observe/cmd/factory-observe/main.go:233](../../projects/factory/observe/cmd/factory-observe/main.go#L233) [projects/factory/observe/cmd/factory-observe/main_test.go:24](../../projects/factory/observe/cmd/factory-observe/main_test.go#L24)

**Observe network reads.** Tool dispatch derives a thirty-second timeout. Kubernetes, Prometheus and CI log reads attach the supplied context and close response bodies. This includes sequential rollout lookups and paginated requests. Honeycomb passes the same context through creation and polling, and selects on cancellation between polls. Stopping local polling does not establish remote query termination. [projects/factory/observe/mcp.go:226-246](../../projects/factory/observe/mcp.go#L226-L246) [projects/factory/observe/kube.go:76-85](../../projects/factory/observe/kube.go#L76-L85) [projects/factory/observe/prom.go:36-45](../../projects/factory/observe/prom.go#L36-L45) [projects/factory/observe/ci.go:67-135](../../projects/factory/observe/ci.go#L67-L135) [projects/factory/observe/rollout.go:29-60](../../projects/factory/observe/rollout.go#L29-L60) [projects/factory/observe/rollout.go:138-170](../../projects/factory/observe/rollout.go#L138-L170) [projects/factory/observe/honeycomb.go:83-118](../../projects/factory/observe/honeycomb.go#L83-L118) [projects/factory/observe/honeycomb.go:131-142](../../projects/factory/observe/honeycomb.go#L131-L142) [projects/factory/observe/observe_test.go:282-339](../../projects/factory/observe/observe_test.go#L282-L339) [projects/factory/observe/observe_test.go:575-595](../../projects/factory/observe/observe_test.go#L575-L595) [projects/factory/observe/ci_test.go:68-116](../../projects/factory/observe/ci_test.go#L68-L116) [projects/factory/observe/honeycomb_test.go:19](../../projects/factory/observe/honeycomb_test.go#L19)

**Database resources.** Pool initialization and close share a mutex. DialContext passes through cancellation, and the connection wrapper bounds individual reads. Factory SQL begins a context-bound read-only transaction, defers rollback and sets a local statement timeout. Triage passes the context through successive queries and closes rows between them. The SQL suite exercises statement expiry and recovery with a new connection after a broken connection, leaving connection reuse after cancellation for the follow-up below. Replica and probe settings alone provide no evidence of handler drainage. [projects/factory/observe/sql.go:75-112](../../projects/factory/observe/sql.go#L75-L112) [projects/factory/observe/sql.go:120-162](../../projects/factory/observe/sql.go#L120-L162) [projects/factory/observe/sql.go:251-277](../../projects/factory/observe/sql.go#L251-L277) [projects/factory/observe/sql.go:350-375](../../projects/factory/observe/sql.go#L350-L375) [projects/factory/observe/triage.go:163-194](../../projects/factory/observe/triage.go#L163-L194) [projects/factory/observe/triage.go:210-266](../../projects/factory/observe/triage.go#L210-L266) [projects/factory/observe/sql_test.go:224-236](../../projects/factory/observe/sql_test.go#L224-L236) [projects/factory/chart/templates/factory-run.yaml:182-183](../../projects/factory/chart/templates/factory-run.yaml#L182-L183) [projects/factory/chart/templates/factory-run.yaml:209-214](../../projects/factory/chart/templates/factory-run.yaml#L209-L214) [projects/factory/chart/templates/observe.yaml:235](../../projects/factory/chart/templates/observe.yaml#L235) [projects/factory/chart/templates/observe.yaml:332-337](../../projects/factory/chart/templates/observe.yaml#L332-L337)

## Prioritized follow-ups

**P1 · Establish child disposition after uncertain RPC results.** Exercise both entry points with a fake that persists Create then loses its reply. Inject transient Delete failure separately. Require eventual removal of the owned child and preservation of unrelated children. Cancel during Resume and router execution and assert Delete arrives with a live, bounded context. Current error tests check acknowledged creation followed by downstream failure. [projects/factory/run/mcp.go:484-512](../../projects/factory/run/mcp.go#L484-L512) [projects/factory/run/mcp.go:694-710](../../projects/factory/run/mcp.go#L694-L710) [projects/factory/run/run_test.go:621-679](../../projects/factory/run/run_test.go#L621-L679)

**P1 · Join shutdown before releasing dependencies.** Block an active handler, initiate signal shutdown, and assert database and gRPC handles remain usable until it finishes or the drain deadline expires. Force either run listener to fail and verify its sibling stops accepting requests. Assert expired drains produce an observable error. [projects/factory/observe/cmd/factory-observe/main.go:197-207](../../projects/factory/observe/cmd/factory-observe/main.go#L197-L207) [projects/factory/run/cmd/factory-run/main.go:238-250](../../projects/factory/run/cmd/factory-run/main.go#L238-L250)

**P2 · Verify cancellation across real transport boundaries.** Use synchronized blocking HTTP and gRPC test servers. Disconnect the MCP caller during direct call, router execution, CI pagination and Honeycomb polling. Require downstream contexts to finish, no further pages or polls, and subsequent requests to succeed. Separately cancel an active SQL query and verify pool reuse. [projects/factory/run/run_test.go:302-312](../../projects/factory/run/run_test.go#L302-L312) [projects/factory/run/run_test.go:734-820](../../projects/factory/run/run_test.go#L734-L820) [projects/factory/run/router.go:116-131](../../projects/factory/run/router.go#L116-L131) [projects/factory/observe/ci.go:67-135](../../projects/factory/observe/ci.go#L67-L135) [projects/factory/observe/honeycomb.go:95-118](../../projects/factory/observe/honeycomb.go#L95-L118) [projects/factory/observe/sql_test.go:224-236](../../projects/factory/observe/sql_test.go#L224-L236)

**P2 · Stress shared caches.** Race concurrent expiry and refresh across two atespaces while rotating TLS files. Verify tenant isolation, valid certificates and absence of data races. Count probes on simultaneous misses to determine whether per-key coalescing is warranted. [projects/factory/run/discover.go:362-415](../../projects/factory/run/discover.go#L362-L415) [projects/factory/run/tls.go:28-48](../../projects/factory/run/tls.go#L28-L48) [projects/factory/run/run_test.go:1034-1114](../../projects/factory/run/run_test.go#L1034-L1114)

## File inventory

The index includes supporting inputs and test fixtures. Line ranges identify the reviewed file extent.

- [projects/factory/observe/BUILD:1-46](../../projects/factory/observe/BUILD#L1-L46)
- [projects/factory/observe/ci.go:1-220](../../projects/factory/observe/ci.go#L1-L220)
- [projects/factory/observe/ci_test.go:1-195](../../projects/factory/observe/ci_test.go#L1-L195)
- [projects/factory/observe/cmd/factory-observe/BUILD:1-27](../../projects/factory/observe/cmd/factory-observe/BUILD#L1-L27)
- [projects/factory/observe/cmd/factory-observe/main.go:1-238](../../projects/factory/observe/cmd/factory-observe/main.go#L1-L238)
- [projects/factory/observe/cmd/factory-observe/main_test.go:1-88](../../projects/factory/observe/cmd/factory-observe/main_test.go#L1-L88)
- [projects/factory/observe/factory_agents_test.go:1-899](../../projects/factory/observe/factory_agents_test.go#L1-L899)
- [projects/factory/observe/honeycomb.go:1-154](../../projects/factory/observe/honeycomb.go#L1-L154)
- [projects/factory/observe/honeycomb_test.go:1-90](../../projects/factory/observe/honeycomb_test.go#L1-L90)
- [projects/factory/observe/k8s.go:1-427](../../projects/factory/observe/k8s.go#L1-L427)
- [projects/factory/observe/kube.go:1-178](../../projects/factory/observe/kube.go#L1-L178)
- [projects/factory/observe/mcp.go:1-679](../../projects/factory/observe/mcp.go#L1-L679)
- [projects/factory/observe/observe_test.go:1-768](../../projects/factory/observe/observe_test.go#L1-L768)
- [projects/factory/observe/prom.go:1-305](../../projects/factory/observe/prom.go#L1-L305)
- [projects/factory/observe/redact.go:1-167](../../projects/factory/observe/redact.go#L1-L167)
- [projects/factory/observe/repository-reads.md:1-45](../../projects/factory/observe/repository-reads.md#L1-L45)
- [projects/factory/observe/rollout.go:1-222](../../projects/factory/observe/rollout.go#L1-L222)
- [projects/factory/observe/sanitize.go:1-212](../../projects/factory/observe/sanitize.go#L1-L212)
- [projects/factory/observe/sql.go:1-558](../../projects/factory/observe/sql.go#L1-L558)
- [projects/factory/observe/sql_test.go:1-440](../../projects/factory/observe/sql_test.go#L1-L440)
- [projects/factory/observe/triage.go:1-290](../../projects/factory/observe/triage.go#L1-L290)
- [projects/factory/observe/triage_test.go:1-295](../../projects/factory/observe/triage_test.go#L1-L295)
- [projects/factory/run/BUILD:1-54](../../projects/factory/run/BUILD#L1-L54)
- [projects/factory/run/README.md:1-19](../../projects/factory/run/README.md#L1-L19)
- [projects/factory/run/ateapi/BUILD:1-30](../../projects/factory/run/ateapi/BUILD#L1-L30)
- [projects/factory/run/ateapi/ateapi.pb.go:1-1119](../../projects/factory/run/ateapi/ateapi.pb.go#L1-L1119)
- [projects/factory/run/ateapi/ateapi.proto:1-120](../../projects/factory/run/ateapi/ateapi.proto#L1-L120)
- [projects/factory/run/ateapi/ateapi_grpc.pb.go:1-288](../../projects/factory/run/ateapi/ateapi_grpc.pb.go#L1-L288)
- [projects/factory/run/ateapi/generate.sh:1-12](../../projects/factory/run/ateapi/generate.sh#L1-L12)
- [projects/factory/run/ateclient.go:1-142](../../projects/factory/run/ateclient.go#L1-L142)
- [projects/factory/run/catalog.go:1-230](../../projects/factory/run/catalog.go#L1-L230)
- [projects/factory/run/cmd/factory-run/BUILD:1-30](../../projects/factory/run/cmd/factory-run/BUILD#L1-L30)
- [projects/factory/run/cmd/factory-run/main.go:1-251](../../projects/factory/run/cmd/factory-run/main.go#L1-L251)
- [projects/factory/run/cmd/factory-run/main_test.go:1-28](../../projects/factory/run/cmd/factory-run/main_test.go#L1-L28)
- [projects/factory/run/discover.go:1-417](../../projects/factory/run/discover.go#L1-L417)
- [projects/factory/run/image/BUILD:1-34](../../projects/factory/run/image/BUILD#L1-L34)
- [projects/factory/run/image/apko.lock.json:1-198](../../projects/factory/run/image/apko.lock.json#L1-L198)
- [projects/factory/run/image/apko.yaml:1-23](../../projects/factory/run/image/apko.yaml#L1-L23)
- [projects/factory/run/mcp.go:1-785](../../projects/factory/run/mcp.go#L1-L785)
- [projects/factory/run/metrics.go:1-60](../../projects/factory/run/metrics.go#L1-L60)
- [projects/factory/run/router.go:1-177](../../projects/factory/run/router.go#L1-L177)
- [projects/factory/run/run_test.go:1-1348](../../projects/factory/run/run_test.go#L1-L1348)
- [projects/factory/run/search.go:1-415](../../projects/factory/run/search.go#L1-L415)
- [projects/factory/run/tls.go:1-122](../../projects/factory/run/tls.go#L1-L122)
