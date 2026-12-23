# Substrate isolation audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-invariants-substrate-platform.md)._

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Findings describe repository behavior. Runtime enforcement and deployed versions are unverified.

## Fork selection, inheritance and retirement

The fork configuration selects a digest-addressed runtime. Pool selection and the absence of a class-default annotation have separate regression checks. Asset tests exercise rejection of changed members, unexpected members and a wrong archive hash. This establishes which bytes are requested. Isolation inside the packaged runtime requires separate guest observations. [gvisor-fork/sandboxconfig-gvisor-fork.yaml:20–34](../../projects/home-cluster/platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml#L20-L34) [gvisor-fork/gvisor_fork_test.py:68–110](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L68-L110) [gvisor-fork/gvisor_fork_test.py:318–428](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L318-L428) [gvisor-fork/gvisor_fork_test.py:429–445](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L429-L445)

The active composition includes the conformance job, X5 probe and code-runner provisioner. The serving template configures a single-use child and its entrypoint starts serving after restore. The conformance harness checks invalid templates, cross-atespace create, repeated resume and cleanup. Host-side mapping comparisons cover shared objects. A private copy can still contain data inherited at checkpoint. [gvisor-fork/kustomization.yaml:14–37](../../projects/home-cluster/platform/substrate/gvisor-fork/kustomization.yaml#L14-L37) [gvisor-fork/code-runner/provision/template.yaml:18–60](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.yaml#L18-L60) [gvisor-fork/code-runner/start.sh:2–8](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/start.sh#L2-L8) [gvisor-fork/conformance/conformance.py:230–249](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py#L230-L249) [gvisor-fork/conformance/conformance.py:390–442](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py#L390-L442) [gvisor-fork/xgates/collect.py:10–25](../../projects/home-cluster/platform/substrate/gvisor-fork/xgates/collect.py#L10-L25)

Pool network isolation depends on the union of applicable policies. The worker tests include an additional-policy negative control. X5 tests check the permitted service and the child's result. A passing static policy check leaves CNI enforcement unverified. [resources/worker_egress_test.py:40–97](../../projects/home-cluster/platform/substrate/resources/worker_egress_test.py#L40-L97) [gvisor-fork/gvisor_fork_test.py:522–569](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L522-L569) [gvisor-fork/gvisor_fork_test.py:1782–1822](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L1782-L1822) [gvisor-fork/gvisor_fork_test.py:1895–1910](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L1895-L1910)

## Egress authorization and scanner scope

Scanning applies to matching destination conditions. Selected routes deny on authorization failure and require a complete body. The manifest tests compare the changed routes, listener access and detector/gateway deadlines, including a deliberately short gateway timeout. A new route requires an explicit classification. [resources/egress-scan/gateway-policy.yaml:6–25](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml#L6-L25) [resources/egress-scan/gateway-policy.yaml:33–41](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml#L33-L41) [resources/egress-scan/gateway-policy-tls.yaml:18–24](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy-tls.yaml#L18-L24) [resources/resources_test.py:245–290](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L245-L290) [resources/resources_test.py:317–352](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L317-L352) [resources/resources_test.py:1602–1633](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L1602-L1633)

The handler rejects saturated capacity, incomplete input, unsupported encodings and malformed JSON before returning its verdict. Detector errors and time exhaustion have explicit host outcomes. Authorization depends on the selected mode and failure settings. The application selects Betterleaks and overrides a route deadline. Tests cover the gRPC entry point, dense matches releasing capacity and rendered enforcement settings. Pattern coverage remains bounded by the detector corpus. [egress-scan/scan.go:54–99](../../projects/home-cluster/platform/substrate/egress-scan/scan.go#L54-L99) [egress-scan/scan.go:122–185](../../projects/home-cluster/platform/substrate/egress-scan/scan.go#L122-L185) [egress-scan/detect/host.go:100–146](../../projects/home-cluster/platform/substrate/egress-scan/detect/host.go#L100-L146) [egress-scan/deploy/application.yaml:33–44](../../projects/home-cluster/platform/substrate/egress-scan/deploy/application.yaml#L33-L44) [egress-scan/scan_test.go:147–155](../../projects/home-cluster/platform/substrate/egress-scan/scan_test.go#L147-L155) [egress-scan/scan_test.go:234–244](../../projects/home-cluster/platform/substrate/egress-scan/scan_test.go#L234-L244) [resources/resources_test.py:1634–1651](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L1634-L1651)

The engine-gate tests cover one request per child, caller-supplied actor identity, cancellation and suppression of request bodies in logs. The integration tests explicitly check that the engine gate is staged. Its workload admission policy binds an identity check with Deny and has controller exceptions. These controls describe a distinct deployment path from the active scanner. [egress-scan/gate/gate_test.go:95–158](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go#L95-L158) [egress-scan/gate/gate_test.go:228–249](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go#L228-L249) [egress-scan/gate/gate_test.go:439–479](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go#L439-L479) [resources/resources_test.py:1251–1320](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L1251-L1320) [egress-scan/gate/guard/admission.yaml:96–135](../../projects/home-cluster/platform/substrate/egress-scan/gate/guard/admission.yaml#L96-L135)

Chart defaults set enforce, deny, a 75 ms deadline and a 524288-byte input limit. Both detector adapters enter conformance tests. Betterleaks also tests chunk boundaries. Route labels have an allowlist and the source dimension uses atespace identity. Regression fixtures check that request content stays out of labels. [egress-scan/chart/values.yaml:9–19](../../projects/home-cluster/platform/substrate/egress-scan/chart/values.yaml#L9-L19) [egress-scan/chart/values.yaml:29–40](../../projects/home-cluster/platform/substrate/egress-scan/chart/values.yaml#L29-L40) [egress-scan/detect/gitleaks/gitleaks_test.go:19–24](../../projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/gitleaks_test.go#L19-L24) [egress-scan/detect/betterleaks/betterleaks_test.go:25–44](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/betterleaks_test.go#L25-L44) [egress-scan/detect/betterleaks/betterleaks_test.go:127–134](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/betterleaks_test.go#L127-L134) [egress-scan/labels_test.go:84–96](../../projects/home-cluster/platform/substrate/egress-scan/labels_test.go#L84-L96) [egress-scan/labels_test.go:133–148](../../projects/home-cluster/platform/substrate/egress-scan/labels_test.go#L133-L148)

Provisioning also participates in isolation. The code-runner suite rejects secret environment sources and disallowed volumes and exercises refusal on template drift. The gate tests require an attached policy on resume. The staged engine provisioner separately checks that its template names no secret or token and exercises teardown with surviving seeds. Those fixtures establish expected handling at the controller interface. They leave reclamation on an interrupted worker unverified. [gvisor-fork/code-runner/provision/provision_test.py:185–198](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision_test.py#L185-L198) [gvisor-fork/code-runner/provision/provision_test.py:320–335](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision_test.py#L320-L335) [gvisor-fork/code-runner/gate/main_test.go:19–29](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main_test.go#L19-L29) [egress-scan/gate/provision/provision_test.py:237–249](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision_test.py#L237-L249) [egress-scan/gate/provision/provision_test.py:631–645](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision_test.py#L631-L645)

## Credential boundaries

The image plugin accepts a versioned request and returns at most one registry entry. Missing entries yield an empty auth map. Registry-level caching shares the answer across repositories on that host. Invalid config JSON and credential decode failures use fixed error strings. Tests cover a different registry, malformed requests, error redaction and the cache duration. [credential-provider/main.go:69–119](../../projects/home-cluster/platform/substrate/credential-provider/main.go#L69-L119) [credential-provider/main.go:121–151](../../projects/home-cluster/platform/substrate/credential-provider/main.go#L121-L151) [credential-provider/main_test.go:40–111](../../projects/home-cluster/platform/substrate/credential-provider/main_test.go#L40-L111) [credential-provider/main_test.go:126–158](../../projects/home-cluster/platform/substrate/credential-provider/main_test.go#L126-L158)

The atelet patch stages the executable into an emptyDir from a pinned init image. Only atelet gets the read-only pull-secret mount. Credentials and the image must be available for startup. The integration tests inspect plugin storage, mounts and configuration. A running guest's mount namespace is outside those assertions. [resources/patches/atelet-image-credentials.yaml:15–29](../../projects/home-cluster/platform/substrate/resources/patches/atelet-image-credentials.yaml#L15-L29) [resources/patches/atelet-image-credentials.yaml:36–54](../../projects/home-cluster/platform/substrate/resources/patches/atelet-image-credentials.yaml#L36-L54) [resources/resources_test.py:169–205](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L169-L205)

The separate gateway provider restricts ingress to the gateway selector on its gRPC port. Its configuration maps atespaces to namespaces and requires an injectable label. Although the upstream manifest defines a cluster-wide `ClusterRoleBinding`, the deployed Substrate overlay deletes that binding and the factory chart supplies namespaced `RoleBinding`s instead. RBAC therefore limits Secret reads to the bound namespaces, while the `substrate.ate.dev/injectable=true` label filter and atespace-to-namespace mapping remain provider-side checks. The test verifies the configured mapping. [resources/upstream/substrate/k8s-credential-provider.yaml:14–27](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/k8s-credential-provider.yaml#L14-L27) [resources/upstream/substrate/k8s-credential-provider.yaml:39–69](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/k8s-credential-provider.yaml#L39-L69) [resources/kustomization.yaml:130–138](../../projects/home-cluster/platform/substrate/resources/kustomization.yaml#L130-L138) [substrate-credentials.yaml:1–24](../../projects/factory/chart/templates/substrate-credentials.yaml#L1-L24) [_binding.tpl:149–166](../../projects/factory/chart/templates/_binding.tpl#L149-L166) [resources/resources_test.py:751–778](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L751-L778)

## Prioritized follow-ups

1. **P1 · Repeat guest isolation checks across child lifetimes.** On a disposable worker use synthetic per-child memory and tmpfs markers with known seed lineage. Require a successful own-marker read and zero sibling or successor reads, including after forced retirement. Record the runtime digest. [gvisor-fork/xgates/collect.py:10–25](../../projects/home-cluster/platform/substrate/gvisor-fork/xgates/collect.py#L10-L25) [gvisor-fork/conformance/conformance.py:390–442](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py#L390-L442) [gvisor-fork/sandboxconfig-gvisor-fork.yaml:28–34](../../projects/home-cluster/platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml#L28-L34)
2. **P1 · Verify the provider policy and namespaced RBAC with synthetic Secrets.** Confirm the deleted `ClusterRoleBinding` stays absent and that the factory-chart namespaced `RoleBinding`s restrict RBAC Secret reads to the intended namespaces. Independently require successful resolution of a labelled same-atespace fixture and denial for both an unlabelled fixture and a labelled fixture in another atespace. Check the second namespace remains inaccessible after rotation. [resources/kustomization.yaml:130–138](../../projects/home-cluster/platform/substrate/resources/kustomization.yaml#L130-L138) [substrate-credentials.yaml:1–24](../../projects/factory/chart/templates/substrate-credentials.yaml#L1-L24) [_binding.tpl:149–166](../../projects/factory/chart/templates/_binding.tpl#L149-L166) [resources/resources_test.py:751–778](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L751-L778)
3. **P1 · Exercise the composed gateway and scanner.** For each selected destination require a clean fixture to reach a test upstream once. Require zero upstream deliveries for a synthetic finding, partial body, scanner outage and timeout. Include an intentionally unscanned route as a routing control. [resources/egress-scan/gateway-policy.yaml:6–25](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml#L6-L25) [resources/egress-scan/gateway-policy-tls.yaml:18–24](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy-tls.yaml#L18-L24) [egress-scan/scan.go:164–185](../../projects/home-cluster/platform/substrate/egress-scan/scan.go#L164-L185) [resources/resources_test.py:245–290](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L245-L290)
4. **P2 · Verify guest mount isolation across credential rotation.** Use a disposable registry login. Require an authorized pull to succeed, an unrelated registry to receive no authorization and both init and guest mount inventories to exclude the login. Repeat after cache expiry. [credential-provider/main.go:85–105](../../projects/home-cluster/platform/substrate/credential-provider/main.go#L85-L105) [resources/patches/atelet-image-credentials.yaml:36–54](../../projects/home-cluster/platform/substrate/resources/patches/atelet-image-credentials.yaml#L36-L54) [credential-provider/main_test.go:66–78](../../projects/home-cluster/platform/substrate/credential-provider/main_test.go#L66-L78)

## File inventory

Paths below are relative to the substrate directory. The inventory includes shared deployment inputs, generated files and staged experiments so their presence alone does not imply deployment. The composition roots identify the selected resources. [gvisor-fork/kustomization.yaml:14–37](../../projects/home-cluster/platform/substrate/gvisor-fork/kustomization.yaml#L14-L37) [egress-scan/deploy/application.yaml:33–44](../../projects/home-cluster/platform/substrate/egress-scan/deploy/application.yaml#L33-L44)

### Substrate root

- [kustomization.yaml:1–5](../../projects/home-cluster/platform/substrate/kustomization.yaml#L1-L5)
- [render-upstream.sh:1–169](../../projects/home-cluster/platform/substrate/render-upstream.sh#L1-L169)

### credential-provider

- [credential-provider/BUILD:1–38](../../projects/home-cluster/platform/substrate/credential-provider/BUILD#L1-L38)
- [credential-provider/main.go:1–183](../../projects/home-cluster/platform/substrate/credential-provider/main.go#L1-L183)
- [credential-provider/main_test.go:1–164](../../projects/home-cluster/platform/substrate/credential-provider/main_test.go#L1-L164)

### egress-scan

- [egress-scan/ARCHITECTURE.md:1–579](../../projects/home-cluster/platform/substrate/egress-scan/ARCHITECTURE.md#L1-L579)
- [egress-scan/BUILD:1–65](../../projects/home-cluster/platform/substrate/egress-scan/BUILD#L1-L65)
- [egress-scan/DESIGN-detectors.md:1–295](../../projects/home-cluster/platform/substrate/egress-scan/DESIGN-detectors.md#L1-L295)
- [egress-scan/DESIGN-large-bodies.md:1–200](../../projects/home-cluster/platform/substrate/egress-scan/DESIGN-large-bodies.md#L1-L200)
- [egress-scan/DESIGN-prior-art.md:1–151](../../projects/home-cluster/platform/substrate/egress-scan/DESIGN-prior-art.md#L1-L151)
- [egress-scan/README.md:1–178](../../projects/home-cluster/platform/substrate/egress-scan/README.md#L1-L178)
- [egress-scan/detectors.go:1–10](../../projects/home-cluster/platform/substrate/egress-scan/detectors.go#L1-L10)
- [egress-scan/labels.go:1–171](../../projects/home-cluster/platform/substrate/egress-scan/labels.go#L1-L171)
- [egress-scan/labels_test.go:1–206](../../projects/home-cluster/platform/substrate/egress-scan/labels_test.go#L1-L206)
- [egress-scan/llm_body_test.go:1–202](../../projects/home-cluster/platform/substrate/egress-scan/llm_body_test.go#L1-L202)
- [egress-scan/main.go:1–139](../../projects/home-cluster/platform/substrate/egress-scan/main.go#L1-L139)
- [egress-scan/metrics.go:1–134](../../projects/home-cluster/platform/substrate/egress-scan/metrics.go#L1-L134)
- [egress-scan/scan.go:1–220](../../projects/home-cluster/platform/substrate/egress-scan/scan.go#L1-L220)
- [egress-scan/scan_test.go:1–283](../../projects/home-cluster/platform/substrate/egress-scan/scan_test.go#L1-L283)

### egress-scan/chart

- [egress-scan/chart/BUILD:1–48](../../projects/home-cluster/platform/substrate/egress-scan/chart/BUILD#L1-L48)
- [egress-scan/chart/Chart.yaml:1–5](../../projects/home-cluster/platform/substrate/egress-scan/chart/Chart.yaml#L1-L5)
- [egress-scan/chart/chart_test.py:1–124](../../projects/home-cluster/platform/substrate/egress-scan/chart/chart_test.py#L1-L124)
- [egress-scan/chart/values.yaml:1–40](../../projects/home-cluster/platform/substrate/egress-scan/chart/values.yaml#L1-L40)

### egress-scan/chart/templates

- [egress-scan/chart/templates/deployment.yaml:1–91](../../projects/home-cluster/platform/substrate/egress-scan/chart/templates/deployment.yaml#L1-L91)

### egress-scan/deploy

- [egress-scan/deploy/BUILD:1–18](../../projects/home-cluster/platform/substrate/egress-scan/deploy/BUILD#L1-L18)
- [egress-scan/deploy/application.yaml:1–73](../../projects/home-cluster/platform/substrate/egress-scan/deploy/application.yaml#L1-L73)

### egress-scan/detect

- [egress-scan/detect/BUILD:1–18](../../projects/home-cluster/platform/substrate/egress-scan/detect/BUILD#L1-L18)
- [egress-scan/detect/detect.go:1–201](../../projects/home-cluster/platform/substrate/egress-scan/detect/detect.go#L1-L201)
- [egress-scan/detect/detect_test.go:1–284](../../projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go#L1-L284)
- [egress-scan/detect/doc.go:1–57](../../projects/home-cluster/platform/substrate/egress-scan/detect/doc.go#L1-L57)
- [egress-scan/detect/host.go:1–223](../../projects/home-cluster/platform/substrate/egress-scan/detect/host.go#L1-L223)

### egress-scan/detect/betterleaks

- [egress-scan/detect/betterleaks/BUILD:1–28](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/BUILD#L1-L28)
- [egress-scan/detect/betterleaks/betterleaks.go:1–122](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/betterleaks.go#L1-L122)
- [egress-scan/detect/betterleaks/betterleaks_test.go:1–213](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/betterleaks_test.go#L1-L213)
- [egress-scan/detect/betterleaks/extra_rules.toml:1–45](../../projects/home-cluster/platform/substrate/egress-scan/detect/betterleaks/extra_rules.toml#L1-L45)

### egress-scan/detect/detecttest

- [egress-scan/detect/detecttest/BUILD:1–13](../../projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/BUILD#L1-L13)
- [egress-scan/detect/detecttest/conformance.go:1–205](../../projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/conformance.go#L1-L205)
- [egress-scan/detect/detecttest/corpus.go:1–135](../../projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/corpus.go#L1-L135)

### egress-scan/detect/gitleaks

- [egress-scan/detect/gitleaks/BUILD:1–27](../../projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/BUILD#L1-L27)
- [egress-scan/detect/gitleaks/gitleaks.go:1–86](../../projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/gitleaks.go#L1-L86)
- [egress-scan/detect/gitleaks/gitleaks_test.go:1–122](../../projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/gitleaks_test.go#L1-L122)
- [egress-scan/detect/gitleaks/matcher.go:1–235](../../projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/matcher.go#L1-L235)

### egress-scan/gate

- [egress-scan/gate/BUILD:1–75](../../projects/home-cluster/platform/substrate/egress-scan/gate/BUILD#L1-L75)
- [egress-scan/gate/README.md:1–643](../../projects/home-cluster/platform/substrate/egress-scan/gate/README.md#L1-L643)
- [egress-scan/gate/ateclient.go:1–181](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateclient.go#L1-L181)
- [egress-scan/gate/bench_test.go:1–121](../../projects/home-cluster/platform/substrate/egress-scan/gate/bench_test.go#L1-L121)
- [egress-scan/gate/config.go:1–148](../../projects/home-cluster/platform/substrate/egress-scan/gate/config.go#L1-L148)
- [egress-scan/gate/fake_test.go:1–502](../../projects/home-cluster/platform/substrate/egress-scan/gate/fake_test.go#L1-L502)
- [egress-scan/gate/gate.go:1–254](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate.go#L1-L254)
- [egress-scan/gate/gate_test.go:1–687](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go#L1-L687)
- [egress-scan/gate/main.go:1–108](../../projects/home-cluster/platform/substrate/egress-scan/gate/main.go#L1-L108)
- [egress-scan/gate/metrics.go:1–114](../../projects/home-cluster/platform/substrate/egress-scan/gate/metrics.go#L1-L114)
- [egress-scan/gate/pool.go:1–569](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool.go#L1-L569)
- [egress-scan/gate/pool_replay_test.go:1–178](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool_replay_test.go#L1-L178)
- [egress-scan/gate/pool_test.go:1–431](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go#L1-L431)
- [egress-scan/gate/router.go:1–177](../../projects/home-cluster/platform/substrate/egress-scan/gate/router.go#L1-L177)
- [egress-scan/gate/tls.go:1–121](../../projects/home-cluster/platform/substrate/egress-scan/gate/tls.go#L1-L121)
- [egress-scan/gate/tls_test.go:1–427](../../projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go#L1-L427)

### egress-scan/gate/ateapi

- [egress-scan/gate/ateapi/BUILD:1–31](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateapi/BUILD#L1-L31)
- [egress-scan/gate/ateapi/ateapi.pb.go:1–1083](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateapi/ateapi.pb.go#L1-L1083)
- [egress-scan/gate/ateapi/ateapi.proto:1–118](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateapi/ateapi.proto#L1-L118)
- [egress-scan/gate/ateapi/ateapi_grpc.pb.go:1–290](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateapi/ateapi_grpc.pb.go#L1-L290)
- [egress-scan/gate/ateapi/generate.sh:1–12](../../projects/home-cluster/platform/substrate/egress-scan/gate/ateapi/generate.sh#L1-L12)

### egress-scan/gate/guard

- [egress-scan/gate/guard/BUILD:1–10](../../projects/home-cluster/platform/substrate/egress-scan/gate/guard/BUILD#L1-L10)
- [egress-scan/gate/guard/admission.yaml:1–135](../../projects/home-cluster/platform/substrate/egress-scan/gate/guard/admission.yaml#L1-L135)
- [egress-scan/gate/guard/kustomization.yaml:1–10](../../projects/home-cluster/platform/substrate/egress-scan/gate/guard/kustomization.yaml#L1-L10)

### egress-scan/gate/image

- [egress-scan/gate/image/BUILD:1–50](../../projects/home-cluster/platform/substrate/egress-scan/gate/image/BUILD#L1-L50)
- [egress-scan/gate/image/apko.lock.json:1–198](../../projects/home-cluster/platform/substrate/egress-scan/gate/image/apko.lock.json#L1-L198)
- [egress-scan/gate/image/apko.yaml:1–23](../../projects/home-cluster/platform/substrate/egress-scan/gate/image/apko.yaml#L1-L23)

### egress-scan/gate/manifests

- [egress-scan/gate/manifests/BUILD:1–24](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/BUILD#L1-L24)
- [egress-scan/gate/manifests/kustomization.yaml:1–23](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/kustomization.yaml#L1-L23)
- [egress-scan/gate/manifests/manifests_test.py:1–304](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/manifests_test.py#L1-L304)
- [egress-scan/gate/manifests/networkpolicy.yaml:1–111](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/networkpolicy.yaml#L1-L111)
- [egress-scan/gate/manifests/statefulset.yaml:1–164](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/statefulset.yaml#L1-L164)

### egress-scan/gate/provision

- [egress-scan/gate/provision/BUILD:1–33](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/BUILD#L1-L33)
- [egress-scan/gate/provision/job.yaml:1–128](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/job.yaml#L1-L128)
- [egress-scan/gate/provision/kustomization.yaml:1–21](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/kustomization.yaml#L1-L21)
- [egress-scan/gate/provision/network-policy.yaml:1–44](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/network-policy.yaml#L1-L44)
- [egress-scan/gate/provision/provision.py:1–569](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py#L1-L569)
- [egress-scan/gate/provision/provision_test.py:1–943](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision_test.py#L1-L943)
- [egress-scan/gate/provision/teardown-job.yaml:1–112](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/teardown-job.yaml#L1-L112)
- [egress-scan/gate/provision/template.json:1–50](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/template.json#L1-L50)
- [egress-scan/gate/provision/template.yaml:1–77](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/template.yaml#L1-L77)

### egress-scan/gate/specs

- [egress-scan/gate/specs/BUILD:1–79](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/BUILD#L1-L79)
- [egress-scan/gate/specs/README.md:1–110](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/README.md#L1-L110)
- [egress-scan/gate/specs/pool_sweep.cfg:1–11](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep.cfg#L1-L11)
- [egress-scan/gate/specs/pool_sweep.tla:1–103](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep.tla#L1-L103)
- [egress-scan/gate/specs/pool_sweep_bug_prune_without_grace.cfg:1–10](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep_bug_prune_without_grace.cfg#L1-L10)
- [egress-scan/gate/specs/pool_sweep_bug_prune_without_grace_swept.cfg:1–11](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep_bug_prune_without_grace_swept.cfg#L1-L11)
- [egress-scan/gate/specs/pool_sweep_bug_short_grace.cfg:1–10](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep_bug_short_grace.cfg#L1-L10)
- [egress-scan/gate/specs/pool_sweep_witness.cfg:1–9](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/pool_sweep_witness.cfg#L1-L9)
- [egress-scan/gate/specs/tla-manifest.lock.json:1–132](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/tla-manifest.lock.json#L1-L132)
- [egress-scan/gate/specs/tla-manifest.toml:1–67](../../projects/home-cluster/platform/substrate/egress-scan/gate/specs/tla-manifest.toml#L1-L67)

### gvisor-fork

- [gvisor-fork/BUILD:1–56](../../projects/home-cluster/platform/substrate/gvisor-fork/BUILD#L1-L56)
- [gvisor-fork/code-runner-pool.yaml:1–97](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner-pool.yaml#L1-L97)
- [gvisor-fork/conformance-job.yaml:1–179](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance-job.yaml#L1-L179)
- [gvisor-fork/gvisor-assets-job.yaml:1–223](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor-assets-job.yaml#L1-L223)
- [gvisor-fork/gvisor_fork_test.py:1–1937](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L1-L1937)
- [gvisor-fork/kustomization.yaml:1–37](../../projects/home-cluster/platform/substrate/gvisor-fork/kustomization.yaml#L1-L37)
- [gvisor-fork/kvm-pool.yaml:1–149](../../projects/home-cluster/platform/substrate/gvisor-fork/kvm-pool.yaml#L1-L149)
- [gvisor-fork/sandboxconfig-gvisor-fork.yaml:1–34](../../projects/home-cluster/platform/substrate/gvisor-fork/sandboxconfig-gvisor-fork.yaml#L1-L34)

### gvisor-fork/assets

- [gvisor-fork/assets/assets.json:1–27](../../projects/home-cluster/platform/substrate/gvisor-fork/assets/assets.json#L1-L27)
- [gvisor-fork/assets/stage.py:1–166](../../projects/home-cluster/platform/substrate/gvisor-fork/assets/stage.py#L1-L166)

### gvisor-fork/code-runner

- [gvisor-fork/code-runner/BUILD:1–115](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/BUILD#L1-L115)
- [gvisor-fork/code-runner/README.md:1–34](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/README.md#L1-L34)
- [gvisor-fork/code-runner/apko.lock.json:1–293](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/apko.lock.json#L1-L293)
- [gvisor-fork/code-runner/apko.yaml:1–28](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/apko.yaml#L1-L28)
- [gvisor-fork/code-runner/conformance.kustomization.yaml:1–36](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/conformance.kustomization.yaml#L1-L36)
- [gvisor-fork/code-runner/package.json:1–17](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/package.json#L1-L17)
- [gvisor-fork/code-runner/pool.args:1–11](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/pool.args#L1-L11)
- [gvisor-fork/code-runner/runner.test.mjs:1–204](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/runner.test.mjs#L1-L204)
- [gvisor-fork/code-runner/sandbox.mjs:1–81](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/sandbox.mjs#L1-L81)
- [gvisor-fork/code-runner/server.mjs:1–72](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/server.mjs#L1-L72)
- [gvisor-fork/code-runner/start.sh:1–8](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/start.sh#L1-L8)
- [gvisor-fork/code-runner/template.yaml.in:1–33](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/template.yaml.in#L1-L33)
- [gvisor-fork/code-runner/test_run.mjs:1–5](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/test_run.mjs#L1-L5)
- [gvisor-fork/code-runner/worker.mjs:1–189](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/worker.mjs#L1-L189)

### gvisor-fork/code-runner/gate

- [gvisor-fork/code-runner/gate/BUILD:1–44](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/BUILD#L1-L44)
- [gvisor-fork/code-runner/gate/ateclient.go:1–181](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/ateclient.go#L1-L181)
- [gvisor-fork/code-runner/gate/config.go:1–148](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/config.go#L1-L148)
- [gvisor-fork/code-runner/gate/gate.go:1–254](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/gate.go#L1-L254)
- [gvisor-fork/code-runner/gate/main.go:1–123](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go#L1-L123)
- [gvisor-fork/code-runner/gate/main_test.go:1–35](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main_test.go#L1-L35)
- [gvisor-fork/code-runner/gate/metrics.go:1–114](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/metrics.go#L1-L114)
- [gvisor-fork/code-runner/gate/pool.go:1–569](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go#L1-L569)
- [gvisor-fork/code-runner/gate/router.go:1–177](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/router.go#L1-L177)
- [gvisor-fork/code-runner/gate/tls.go:1–121](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/tls.go#L1-L121)

### gvisor-fork/code-runner/gate/image

- [gvisor-fork/code-runner/gate/image/BUILD:1–33](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/image/BUILD#L1-L33)

### gvisor-fork/code-runner/provision

- [gvisor-fork/code-runner/provision/BUILD:1–50](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/BUILD#L1-L50)
- [gvisor-fork/code-runner/provision/job.yaml:1–109](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/job.yaml#L1-L109)
- [gvisor-fork/code-runner/provision/kustomization.yaml:1–32](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/kustomization.yaml#L1-L32)
- [gvisor-fork/code-runner/provision/legacy-job.yaml:1–109](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-job.yaml#L1-L109)
- [gvisor-fork/code-runner/provision/legacy-provision.py:1–557](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py#L1-L557)
- [gvisor-fork/code-runner/provision/legacy-template.json:1–77](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-template.json#L1-L77)
- [gvisor-fork/code-runner/provision/legacy-template.yaml:1–60](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-template.yaml#L1-L60)
- [gvisor-fork/code-runner/provision/network-policy.yaml:1–44](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/network-policy.yaml#L1-L44)
- [gvisor-fork/code-runner/provision/provision.py:1–557](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py#L1-L557)
- [gvisor-fork/code-runner/provision/provision_test.py:1–396](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision_test.py#L1-L396)
- [gvisor-fork/code-runner/provision/template.json:1–77](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.json#L1-L77)
- [gvisor-fork/code-runner/provision/template.yaml:1–60](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.yaml#L1-L60)
- [gvisor-fork/code-runner/provision/v3-job.yaml:1–109](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-job.yaml#L1-L109)
- [gvisor-fork/code-runner/provision/v3-provision.py:1–557](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py#L1-L557)
- [gvisor-fork/code-runner/provision/v3-template.json:1–77](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-template.json#L1-L77)
- [gvisor-fork/code-runner/provision/v3-template.yaml:1–60](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-template.yaml#L1-L60)

### gvisor-fork/conformance

- [gvisor-fork/conformance/conformance.py:1–477](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py#L1-L477)
- [gvisor-fork/conformance/template.yaml:1–60](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/template.yaml#L1-L60)

### gvisor-fork/engine

- [gvisor-fork/engine/BUILD:1–37](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/BUILD#L1-L37)
- [gvisor-fork/engine/README.md:1–99](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/README.md#L1-L99)
- [gvisor-fork/engine/build.sh:1–59](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/build.sh#L1-L59)
- [gvisor-fork/engine/compile.sh:1–13](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/compile.sh#L1-L13)
- [gvisor-fork/engine/edge.py:1–154](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/edge.py#L1-L154)
- [gvisor-fork/engine/engine_test.py:1–237](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/engine_test.py#L1-L237)
- [gvisor-fork/engine/forksrv-net.c:1–37](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/forksrv-net.c#L1-L37)
- [gvisor-fork/engine/forksrv-shim.c:1–295](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/forksrv-shim.c#L1-L295)
- [gvisor-fork/engine/make-layer.py:1–129](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/make-layer.py#L1-L129)
- [gvisor-fork/engine/pins.env:1–23](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/pins.env#L1-L23)
- [gvisor-fork/engine/rules.json:1–284](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/rules.json#L1-L284)
- [gvisor-fork/engine/smoke.py:1–124](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/smoke.py#L1-L124)
- [gvisor-fork/engine/targets.json:1–13](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/targets.json#L1-L13)
- [gvisor-fork/engine/uname.c:1–19](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/uname.c#L1-L19)

### gvisor-fork/engine-pro

- [gvisor-fork/engine-pro/BUILD:1–25](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/BUILD#L1-L25)
- [gvisor-fork/engine-pro/README.md:1–348](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/README.md#L1-L348)
- [gvisor-fork/engine-pro/build.sh:1–80](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/build.sh#L1-L80)
- [gvisor-fork/engine-pro/canary.sh:1–24](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/canary.sh#L1-L24)
- [gvisor-fork/engine-pro/check-private.sh:1–114](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/check-private.sh#L1-L114)
- [gvisor-fork/engine-pro/compile.sh:1–15](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/compile.sh#L1-L15)
- [gvisor-fork/engine-pro/engine_pro_test.py:1–1751](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/engine_pro_test.py#L1-L1751)
- [gvisor-fork/engine-pro/fetch-pro.py:1–239](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/fetch-pro.py#L1-L239)
- [gvisor-fork/engine-pro/forksrv-net.c:1–67](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/forksrv-net.c#L1-L67)
- [gvisor-fork/engine-pro/make-layer.py:1–177](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/make-layer.py#L1-L177)
- [gvisor-fork/engine-pro/pins.env:1–27](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/pins.env#L1-L27)
- [gvisor-fork/engine-pro/smoke-pro.py:1–261](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/smoke-pro.py#L1-L261)
- [gvisor-fork/engine-pro/targets.json:1–13](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/targets.json#L1-L13)
- [gvisor-fork/engine-pro/token-scan.py:1–186](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/token-scan.py#L1-L186)

### gvisor-fork/gates

- [gvisor-fork/gates/pool.yaml:1–6](../../projects/home-cluster/platform/substrate/gvisor-fork/gates/pool.yaml#L1-L6)

### gvisor-fork/latency

- [gvisor-fork/latency/job.yaml:1–339](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/job.yaml#L1-L339)
- [gvisor-fork/latency/kustomization.yaml:1–19](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/kustomization.yaml#L1-L19)
- [gvisor-fork/latency/latency.py:1–719](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/latency.py#L1-L719)
- [gvisor-fork/latency/template.yaml:1–63](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/template.yaml#L1-L63)

### gvisor-fork/x5

- [gvisor-fork/x5/job.yaml:1–179](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/job.yaml#L1-L179)
- [gvisor-fork/x5/kustomization.yaml:1–17](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/kustomization.yaml#L1-L17)
- [gvisor-fork/x5/policy.yaml:1–12](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/policy.yaml#L1-L12)
- [gvisor-fork/x5/probe.py:1–182](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/probe.py#L1-L182)
- [gvisor-fork/x5/template.yaml:1–52](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/template.yaml#L1-L52)
- [gvisor-fork/x5/x5.py:1–455](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/x5.py#L1-L455)

### gvisor-fork/xgates

- [gvisor-fork/xgates/collect.py:1–308](../../projects/home-cluster/platform/substrate/gvisor-fork/xgates/collect.py#L1-L308)

### resources

- [resources/BUILD:1–106](../../projects/home-cluster/platform/substrate/resources/BUILD#L1-L106)
- [resources/api-server-config.yaml:1–18](../../projects/home-cluster/platform/substrate/resources/api-server-config.yaml#L1-L18)
- [resources/atenet-egress-config.yaml:1–137](../../projects/home-cluster/platform/substrate/resources/atenet-egress-config.yaml#L1-L137)
- [resources/garage-snapshots.yaml:1–81](../../projects/home-cluster/platform/substrate/resources/garage-snapshots.yaml#L1-L81)
- [resources/ghcr-pull-secret.yaml:1–12](../../projects/home-cluster/platform/substrate/resources/ghcr-pull-secret.yaml#L1-L12)
- [resources/kagent-identity-guard.yaml:1–132](../../projects/home-cluster/platform/substrate/resources/kagent-identity-guard.yaml#L1-L132)
- [resources/kustomization.yaml:1–532](../../projects/home-cluster/platform/substrate/resources/kustomization.yaml#L1-L532)
- [resources/microvm-actor-spike.yaml:1–205](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike.yaml#L1-L205)
- [resources/microvm-assets.yaml:1–221](../../projects/home-cluster/platform/substrate/resources/microvm-assets.yaml#L1-L221)
- [resources/microvm-spike.yaml:1–96](../../projects/home-cluster/platform/substrate/resources/microvm-spike.yaml#L1-L96)
- [resources/network-policy.yaml:1–643](../../projects/home-cluster/platform/substrate/resources/network-policy.yaml#L1-L643)
- [resources/render_egress_gateway.py:1–90](../../projects/home-cluster/platform/substrate/resources/render_egress_gateway.py#L1-L90)
- [resources/resources_test.py:1–1706](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L1-L1706)
- [resources/sandboxconfig-microvm.yaml:1–44](../../projects/home-cluster/platform/substrate/resources/sandboxconfig-microvm.yaml#L1-L44)
- [resources/snapshot-store-copy.yaml:1–128](../../projects/home-cluster/platform/substrate/resources/snapshot-store-copy.yaml#L1-L128)
- [resources/snapshot-store.yaml:1–175](../../projects/home-cluster/platform/substrate/resources/snapshot-store.yaml#L1-L175)
- [resources/worker_egress_test.py:1–127](../../projects/home-cluster/platform/substrate/resources/worker_egress_test.py#L1-L127)

### resources/egress-scan

- [resources/egress-scan/gateway-patch.yaml:1–177](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-patch.yaml#L1-L177)
- [resources/egress-scan/gateway-policy-tls.yaml:1–28](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy-tls.yaml#L1-L28)
- [resources/egress-scan/gateway-policy.yaml:1–45](../../projects/home-cluster/platform/substrate/resources/egress-scan/gateway-policy.yaml#L1-L45)
- [resources/egress-scan/kustomization.yaml:1–16](../../projects/home-cluster/platform/substrate/resources/egress-scan/kustomization.yaml#L1-L16)
- [resources/egress-scan/scanner.yaml:1–63](../../projects/home-cluster/platform/substrate/resources/egress-scan/scanner.yaml#L1-L63)

### resources/microvm-actor-spike

- [resources/microvm-actor-spike/spike.py:1–262](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike/spike.py#L1-L262)
- [resources/microvm-actor-spike/template.yaml:1–39](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike/template.yaml#L1-L39)

### resources/microvm-assets

- [resources/microvm-assets/assets.json:1–32](../../projects/home-cluster/platform/substrate/resources/microvm-assets/assets.json#L1-L32)
- [resources/microvm-assets/stage.py:1–136](../../projects/home-cluster/platform/substrate/resources/microvm-assets/stage.py#L1-L136)

### resources/patches

- [resources/patches/atelet-image-credentials.yaml:1–54](../../projects/home-cluster/platform/substrate/resources/patches/atelet-image-credentials.yaml#L1-L54)
- [resources/patches/postgres.yaml:1–78](../../projects/home-cluster/platform/substrate/resources/patches/postgres.yaml#L1-L78)

### resources/upstream

- [resources/upstream/postgres-setup.sql:1–84](../../projects/home-cluster/platform/substrate/resources/upstream/postgres-setup.sql#L1-L84)
- [resources/upstream/postgres.yaml:1–260](../../projects/home-cluster/platform/substrate/resources/upstream/postgres.yaml#L1-L260)

### resources/upstream/substrate

- [resources/upstream/substrate/ate-api-config.yaml:1–11](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-config.yaml#L1-L11)
- [resources/upstream/substrate/ate-api-server-envvars.yaml:1–13](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-server-envvars.yaml#L1-L13)
- [resources/upstream/substrate/ate-api-server.yaml:1–352](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-server.yaml#L1-L352)
- [resources/upstream/substrate/ate-client.yaml:1–10](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-client.yaml#L1-L10)
- [resources/upstream/substrate/ate-controller.yaml:1–145](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-controller.yaml#L1-L145)
- [resources/upstream/substrate/ate-idp-server.yaml:1–125](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-idp-server.yaml#L1-L125)
- [resources/upstream/substrate/ate-system-networkpolicies.yaml:1–249](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-system-networkpolicies.yaml#L1-L249)
- [resources/upstream/substrate/atenet-egress.yaml:1–239](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/atenet-egress.yaml#L1-L239)
- [resources/upstream/substrate/atenet-router.yaml:1–268](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/atenet-router.yaml#L1-L268)
- [resources/upstream/substrate/k8s-credential-provider.yaml:1–190](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/k8s-credential-provider.yaml#L1-L190)
- [resources/upstream/substrate/namespace.yaml:1–7](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/namespace.yaml#L1-L7)
- [resources/upstream/substrate/role.yaml:1–155](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/role.yaml#L1-L155)
- [resources/upstream/substrate/sandboxconfig-gvisor.yaml:1–53](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/sandboxconfig-gvisor.yaml#L1-L53)
- [resources/upstream/substrate/sandboxconfig-validation.yaml:1–47](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/sandboxconfig-validation.yaml#L1-L47)

### resources/upstream/substrate-atelet

- [resources/upstream/substrate-atelet/atelet.yaml:1–364](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-atelet/atelet.yaml#L1-L364)

### resources/upstream/substrate-crds

- [resources/upstream/substrate-crds/ate.dev_csidriverconfigs.yaml:1–121](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-crds/ate.dev_csidriverconfigs.yaml#L1-L121)
- [resources/upstream/substrate-crds/ate.dev_sandboxconfigs.yaml:1–181](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-crds/ate.dev_sandboxconfigs.yaml#L1-L181)
- [resources/upstream/substrate-crds/ate.dev_workerpools.yaml:1–655](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-crds/ate.dev_workerpools.yaml#L1-L655)

### resources/upstream/substrate-podcert

- [resources/upstream/substrate-podcert/pod-certificate-controller.yaml:1–213](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-podcert/pod-certificate-controller.yaml#L1-L213)

### values

- [values/atelet.yaml:1–29](../../projects/home-cluster/platform/substrate/values/atelet.yaml#L1-L29)
- [values/common.yaml:1–29](../../projects/home-cluster/platform/substrate/values/common.yaml#L1-L29)
- [values/podcert.yaml:1–3](../../projects/home-cluster/platform/substrate/values/podcert.yaml#L1-L3)
- [values/substrate.yaml:1–158](../../projects/home-cluster/platform/substrate/values/substrate.yaml#L1-L158)

### worker-retirement

- [worker-retirement/build.sh:1–30](../../projects/home-cluster/platform/substrate/worker-retirement/build.sh#L1-L30)
- [worker-retirement/install.sh:1–14](../../projects/home-cluster/platform/substrate/worker-retirement/install.sh#L1-L14)
- [worker-retirement/retirement.go.src:1–87](../../projects/home-cluster/platform/substrate/worker-retirement/retirement.go.src#L1-L87)
- [worker-retirement/retirement_test.go.src:1–76](../../projects/home-cluster/platform/substrate/worker-retirement/retirement_test.go.src#L1-L76)
- [worker-retirement/syncer.patch:1–15](../../projects/home-cluster/platform/substrate/worker-retirement/syncer.patch#L1-L15)

### worker-retirement/selection

- [worker-retirement/selection/BUILD:1–13](../../projects/home-cluster/platform/substrate/worker-retirement/selection/BUILD#L1-L13)
- [worker-retirement/selection/selection.go:1–27](../../projects/home-cluster/platform/substrate/worker-retirement/selection/selection.go#L1-L27)
