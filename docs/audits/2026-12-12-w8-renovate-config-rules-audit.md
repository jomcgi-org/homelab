# Renovate configuration and update boundaries

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-renovate-config-rules-audit.md)._

Source snapshot `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Citations in the deployment inventory are relative to `projects/home-cluster/platform/renovate/`.

## Deployment and coverage inventory

- Factory render target and exported resources. [BUILD:1–42](../../projects/home-cluster/platform/renovate/BUILD#L1-L42).

- Argo applies base then factory values and the separate resources source, with namespace creation, prune and self-heal. [application.yaml:1–41](../../projects/home-cluster/platform/renovate/application.yaml#L1-L41).

- Includes the Application. [kustomization.yaml:1–4](../../projects/home-cluster/platform/renovate/kustomization.yaml#L1-L4).

- Includes namespace egress policy. [resources/kustomization.yaml:1–4](../../projects/home-cluster/platform/renovate/resources/kustomization.yaml#L1-L4).

- Pod selectors and port/host restrictions constrain registry and GitHub access. They cannot constrain the GitHub API operation. [resources/network-policy.yaml:1–127](../../projects/home-cluster/platform/renovate/resources/network-policy.yaml#L1-L127).

- Chart and application version metadata. [chart/Chart.yaml:1–15](../../projects/home-cluster/platform/renovate/chart/Chart.yaml#L1-L15).

- Chart render, tagged validator image, policy fixtures, factory deployment and maintenance review targets. [chart/BUILD:1–107](../../projects/home-cluster/platform/renovate/chart/BUILD#L1-L107).

- Default runner tag, daily 04:00 scan and Monday 01:00 maintenance use Vancouver time. [chart/values.yaml:1–44](../../projects/home-cluster/platform/renovate/chart/values.yaml#L1-L44).

- Daily job enabled with 2700-second deadline and an inline image digest. Weekly job suspended with 3300-second deadline. [chart/values-factory.yaml:1–23](../../projects/home-cluster/platform/renovate/chart/values-factory.yaml#L1-L23).

- Renders schedules, concurrency, deadlines, credential init and the two worker image forms. [chart/templates/cronjob.yaml:1–143](../../projects/home-cluster/platform/renovate/chart/templates/cronjob.yaml#L1-L143).

- Single repository, required config, scripts/plugins disabled, UV source builds disabled, one allowed Python update command and bazelModDeps exception. [chart/templates/_container.tpl:1–80](../../projects/home-cluster/platform/renovate/chart/templates/_container.tpl#L1-L80).

- Materializes the selected item into the named Secret. [chart/templates/onepassworditem.yaml:1–11](../../projects/home-cluster/platform/renovate/chart/templates/onepassworditem.yaml#L1-L11).

- Mints installation token, resolves bot identity and writes token and author for the worker. [chart/files/github-app-token.mjs:1–100](../../projects/home-cluster/platform/renovate/chart/files/github-app-token.mjs#L1-L100).

- Checks PR ownership before generation and push, uses a lease on an existing branch, then publishes. Only apko is invoked at entry. [chart/templates/apko-lock-script.yaml:1–108](../../projects/home-cluster/platform/renovate/chart/templates/apko-lock-script.yaml#L1-L108).

- Checks ownership, labels and merge state. Publish creates or reuses the PR and can enable auto-merge only through an explicit environment switch. [chart/files/pull-request.mjs:1–103](../../projects/home-cluster/platform/renovate/chart/files/pull-request.mjs#L1-L103).

- Origin checks, age filtering and per-platform replacement for optional custom lock modes. [chart/files/custom-pins.py.tpl:1–195](../../projects/home-cluster/platform/renovate/chart/files/custom-pins.py.tpl#L1-L195).

- Runs repository validator and requires rejection of an unknown option. [chart/config_validator_test.sh:1–15](../../projects/home-cluster/platform/renovate/chart/config_validator_test.sh#L1-L15).

- Rendered-job mutation and mocked publisher tests cover leaving the PR open and publishing changed locks. [chart/apko_review_test.py:1–148](../../projects/home-cluster/platform/renovate/chart/apko_review_test.py#L1-L148).

- Fixtures model rule selection, age, grouping and limits, exercise extraction, failure paths, token minting and gated publication. [chart/dependency_policy_test.py:1–1412](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L1-L1412).

- Follows deployment roots, renders jobs, checks credentials, deadlines, maintenance suspension and egress. [chart/factory_deployment_test.py:1–346](../../projects/home-cluster/platform/renovate/chart/factory_deployment_test.py#L1-L346).

- Operator verification procedure includes inspecting already queued or armed PRs. Live branch protection and App bypass settings are unverified here. [chart/README.md:1–212](../../projects/home-cluster/platform/renovate/chart/README.md#L1-L212).

- Manager and hold inventory distinguishes the historical hub evidence flow from factory deployment. [chart/COVERAGE.md:1–146](../../projects/home-cluster/platform/renovate/chart/COVERAGE.md#L1-L146).

## Repository policy in evaluation order

Daily invocation and ordinary PR eligibility have different clocks. Monday’s 04:00 scan falls inside the before-06:00 window. Ordinary creation has limits of five concurrent and two hourly, with three-day minimum age and strict internal checks. Security alerts request immediate PRs at any time with one-day age and explicit unlimited creation limits. A missed scan still delays discovery. [renovate.json:10–33](../../renovate.json#L10-L33), [chart/values.yaml:7–11](../../projects/home-cluster/platform/renovate/chart/values.yaml#L7-L11), [chart/factory_deployment_test.py:77–104](../../projects/home-cluster/platform/renovate/chart/factory_deployment_test.py#L77-L104).

Enabled managers cover Argo, Bazel, regex, Actions, Go, Helm, Kubernetes, npm and Python. Regex extraction covers the default runner tag, Node, pnpm, both Bazel selectors, paired release URLs/checksums, helper images, three 1Password roles and CNPG operands. The latter four patterns require an existing digest. Lock maintenance is enabled and the human label stops updates. [renovate.json:34–180](../../renovate.json#L34-L180), [renovate.json:369–390](../../renovate.json#L369-L390), [chart/dependency_policy_test.py:618–660](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L618-L660), [chart/dependency_policy_test.py:682–878](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L682-L878).

- Docker pinning requires a matching platform path and one of the listed image names. [renovate.json:182–213](../../renovate.json#L182-L213).

- Argo and Helm chart updates gain the upstream-chart label. [renovate.json:214–218](../../renovate.json#L214-L218).

- Helm updates regenerate committed subchart archives. [renovate.json:219–223](../../renovate.json#L219-L223).

- Root Python manifest and overrides invoke the branch-level lock compiler with three output filters. [renovate.json:224–237](../../renovate.json#L224-L237).

- Only the named first-party connector chart is excluded here. [renovate.json:238–242](../../renovate.json#L238-L242).

- Both canonical repository URL spellings are disabled as self-dependencies. [renovate.json:243–250](../../renovate.json#L243-L250).

- Cluster, module, workflow and BuildBuddy paths explicitly disable automerge. [renovate.json:251–261](../../renovate.json#L251-L261).

- Majors disable both merge switches and add a label. [renovate.json:262–268](../../renovate.json#L262-L268).

- First-party project and Bazel image namespaces under either owner are excluded. [renovate.json:269–279](../../renovate.json#L269-L279).

- pnpm declarations group together below version 11. [renovate.json:280–285](../../renovate.json#L280-L285).

- PyPI OpenTelemetry releases group across major/minor/patch boundaries at any scan. [renovate.json:286–295](../../renovate.json#L286-L295).

- Four OpenTelemetry package selectors accept unstable releases. [renovate.json:296–306](../../renovate.json#L296-L306).

- Pydantic and core share an anytime group across update types. [renovate.json:307–316](../../renovate.json#L307-L316).

- npm pnpm overrides stay within their declared ranges. [renovate.json:317–322](../../renovate.json#L317-L322).

- The Envoy hold disables the listed chart and image variants even where the pin rule matches. [renovate.json:323–338](../../renovate.json#L323-L338).

- Kata and k3s need dashboard approval and manual merge. [renovate.json:339–345](../../renovate.json#L339-L345).

- The Bazel offline schema dependency has the same approval and merge holds. [renovate.json:346–353](../../renovate.json#L346-L353).

- Codex custom downloads use rust-v semantic version capture. [renovate.json:354–359](../../renovate.json#L354-L359).

- Both cloudflared names share one group. [renovate.json:360–367](../../renovate.json#L360-L367).

## Prioritized follow-ups and acceptance checks

1. **Enforce immutable writer images.** The current factory tag includes a digest, but the worker assertion derives its expected image from the same value. Init and daily workers support a separate digest field while the maintenance worker interpolates only the tag. Render both jobs, require exactly one valid SHA-256 suffix on every container, and verify stripping the factory digest fails. Pin the validator image independently and check its version against the deployed runner. [chart/values-factory.yaml:17–23](../../projects/home-cluster/platform/renovate/chart/values-factory.yaml#L17-L23), [chart/templates/_container.tpl:1–4](../../projects/home-cluster/platform/renovate/chart/templates/_container.tpl#L1-L4), [chart/templates/cronjob.yaml:50–94](../../projects/home-cluster/platform/renovate/chart/templates/cronjob.yaml#L50-L94), [chart/factory_deployment_test.py:106–114](../../projects/home-cluster/platform/renovate/chart/factory_deployment_test.py#L106-L114), [chart/factory_deployment_test.py:179–189](../../projects/home-cluster/platform/renovate/chart/factory_deployment_test.py#L179-L189), [chart/BUILD:30–50](../../projects/home-cluster/platform/renovate/chart/BUILD#L30-L50).

2. **Verify merge authority independently.** Both global switches are off. PR strategy and dashboard defaults do not enforce GitHub review. Existing queue entries survive suspension. Exercise native and maintenance PRs against a protected test branch, verify required checks and absence of bypass, and confirm an already queued PR causes preflight to skip writing. Preserve the existing negative switch mutation as a regression test. [renovate.json:10–12](../../renovate.json#L10-L12), [renovate.json:369–371](../../renovate.json#L369-L371), [chart/files/pull-request.mjs:48–102](../../projects/home-cluster/platform/renovate/chart/files/pull-request.mjs#L48-L102), [chart/apko_review_test.py:62–110](../../projects/home-cluster/platform/renovate/chart/apko_review_test.py#L62-L110), [chart/README.md:99–119](../../projects/home-cluster/platform/renovate/chart/README.md#L99-L119), [chart/README.md:145–153](../../projects/home-cluster/platform/renovate/chart/README.md#L145-L153).

3. **Test effective schedules with the deployed engine.** Policy tests model selection and grouped limits in Python. Replay Monday and Tuesday fixtures with ordinary, security, and mixed Python groups. Assert branch decisions for both dependency orderings and one-day versus three-day age boundaries, including a Vancouver daylight-saving transition. [chart/dependency_policy_test.py:185–230](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L185-L230), [chart/dependency_policy_test.py:333–513](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L333-L513), [renovate.json:15–32](../../renovate.json#L15-L32), [renovate.json:286–316](../../renovate.json#L286-L316).

4. **Check extraction and rule overlap against real input.** The digest fixture tests synthetic already-pinned forms and samples two allowlist entries. Replay actual factory values through the deployed extractor, compare package, path, current digest and proposed replacement, and include missing-digest, disabled Envoy, self-source and unrelated-image controls. Assert only the intended image changes. [chart/dependency_policy_test.py:799–878](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L799-L878), [renovate.json:131–212](../../renovate.json#L131-L212), [renovate.json:323–338](../../renovate.json#L323-L338).

Installation of the writer requires the credential operator, App item and network policy described by the deployment. This audit adds only documentation. Reverting it removes the report. Reverting or suspending a writer deployment separately requires checking outstanding Jobs and PRs. [application.yaml:6–34](../../projects/home-cluster/platform/renovate/application.yaml#L6-L34), [chart/README.md:145–153](../../projects/home-cluster/platform/renovate/chart/README.md#L145-L153), [chart/README.md:170–183](../../projects/home-cluster/platform/renovate/chart/README.md#L170-L183).
