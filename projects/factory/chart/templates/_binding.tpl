{{- define "factory.pushGuardOrigin" -}}https://factory-push-guard.{{ .namespace }}.svc.{{ .clusterDomain }}{{- end -}}
{{- /* invariant: FACT-1 */ -}}
{{- /* invariant: FACT-2 */ -}}
{{- define "factory.liveObserveReads" -}}
{{- if and .root.Values.observe.enabled .root.Values.discord.bridge.enabled (ne .binding.agent "planner") (index (.root.Values.observe.repositoryReads | default dict) (.binding.name | default "")) (or .coder (eq .binding.agent "reviewer")) -}}true{{- end -}}
{{- end -}}
{{/* Shared coding and review binding resources. Keep the caller's source file stable. */}}
{{- define "factory.bindingResources" -}}
{{- $r := .binding }}
{{- $description := .description }}
{{- $ := .root }}
{{- $a := index $.Values.agents $r.agent }}
{{- $ns := $r.namespace }}
{{- $active := include "factory.bindingAgentName" $r }}
{{- $pools := list $active }}
{{- if .coder }}
{{- if has $active ($r.drainPools | default list) }}{{ fail "active pool cannot also be a drain pool" }}{{ end }}
{{- $pools = concat $pools ($r.drainPools | default list) }}
{{- end }}
{{- $ctx := . }}
{{- $toolchain := eq ($r.toolchain | default "") "homelab" }}
{{- $guard := and .coder $r.guardedPush }}
{{- /* The Workers AI item and policy (HOME-926) render for the homelab coding
binding, and for each binding whose agent lists `workers-ai` in
agents.<agent>.egress (HOME-1458). A binding has its namespace alone
(validate.yaml), so they render once in a namespace. */}}
{{- $workersAI := or (and .coder (eq $ns "factory-r-homelab")) (has "workers-ai" $a.egress) }}
{{- $mandoline := regexMatch "^ghcr[.]io/jomcgi/homelab/projects/factory/(harness/(codex|claude)|reviewer/harness)@" ($r.harnessImage | default "") }}
{{- if and .coder $mandoline (not $guard) }}
{{- fail "Mandoline coding images require guardedPush" }}
{{- end }}
{{- if and $guard (or (not $.Values.pushGuard.enabled) (ne $ns "factory-r-homelab") (ne $r.owner "jomcgi-org") (ne $r.repo "homelab")) }}
{{- fail "guarded homelab pushes require the private receiver in factory-r-homelab" }}
{{- end }}
{{- $receiver := include "factory.pushGuardOrigin" (dict "namespace" $ns "clusterDomain" $.Values.clusterDomain) }}
{{- $gitOrigin := ternary $receiver "https://github.com" (not (empty $guard)) }}
{{- $servers := list }}
{{- $cutover := and (not (empty $r.memory)) (eq $r.name "homelab") (has $r.memory.secret (list "hindsight-coder" "hindsight-mcp")) }}
{{- if $r.memory }}
{{- $roleMemory := eq (include "factory.retainEnabled" $r) "true" }}
{{- $secret := ternary "hindsight-recall" $r.memory.secret (and $cutover (eq $r.memory.secret "hindsight-mcp")) }}
{{- if and $roleMemory (eq $r.namespace "factory-r-homelab") }}
{{- $secret = "hindsight-coder" }}
{{- end }}
{{- $servers = append $servers (dict "name" "memory" "hindsight" true "url" $r.memory.url "secret" $secret "tools" (ternary $r.memory.tools (list "recall") $roleMemory)) }}
{{- end }}
{{- range $r.mcpServers }}
{{- if or (not (hasKey . "enabled")) .enabled }}
{{- if eq .name "tracker" }}
{{- $url := printf "http://%s-api.%s.svc.%s:3000/mcp/reader" (include "factory.itsaplanName" $) $.Values.itsaplan.namespace $.Values.clusterDomain }}
{{- $servers = append $servers (merge (dict "url" $url) .) }}
{{- else }}
{{- $servers = append $servers . }}
{{- end }}
{{- end }}
{{- end }}
{{- $roleSecrets := list "hindsight-coder" "hindsight-reviewer" "hindsight-planner" "hindsight-fable" "hindsight-arbiter" }}
{{- range $server := $servers }}
{{- if has ($server.secret | default "") $roleSecrets }}
{{- if or (not $server.hindsight) (ne $server.url (printf "http://hindsight-api.hindsight.svc.%s:8888/mcp/homelab/" $.Values.clusterDomain)) }}
{{- fail "homelab retain credentials require the homelab Hindsight endpoint" }}
{{- end }}
{{- end }}
{{- end }}
{{- $observed := and $.Values.observe.enabled $.Values.discord.bridge.enabled }}
{{- $repoReads := and (ne $r.agent "planner") (index ($.Values.observe.repositoryReads | default dict) ($r.name | default "")) }}
{{- $reads := list }}
{{- if include "factory.liveObserveReads" . }}
{{- $reads = list "metrics" "alerts" "rollout_status" "k8s_get" "logs" }}
{{- end }}
{{- if and $observed .coder $r.ciLog ($.Values.observe.buildbuddy | default dict).enabled (or $repoReads (include "factory.discordToolAtespaces" $ | fromJsonArray)) }}
{{- $reads = append $reads "ci_log" }}
{{- end }}
{{- if and $reads $repoReads }}
{{- $servers = append $servers (dict "name" "observe" "url" (printf "http://factory-observe.%s.svc.%s:8080/repository/mcp" $.Values.discord.bridge.namespace $.Values.clusterDomain) "actorJwt" (dict "audiences" (list "factory-observe-repository")) "tools" $reads) }}
{{- end }}
{{- if and $reads (not $repoReads) }}
{{- $servers = append $servers (dict "name" "observe" "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $.Values.discord.bridge.namespace $.Values.clusterDomain) "actorJwt" (dict "audiences" (list "factory-observe")) "tools" $reads) }}
{{- end }}
{{- /* factory_sql for every coder, reviewer and planner binding (HOME-1163, templates/_factory_sql.tpl). */}}
{{- if and (not $repoReads) (ne $ns "factory-memory-audit") }}
{{- with include "factory.factorySQLServer" $ }}
{{- $servers = append $servers (fromJson .) }}
{{- end }}
{{- end }}
{{- $bindingHasFR := "" }}
{{- if .coder }}
{{- $bindingHasFR = include "factory.factoryRunForCoderBinding" (dict "root" $ "repo" $r.name) }}
{{- else if eq $r.agent "reviewer" }}
{{- $bindingHasFR = include "factory.factoryRunForReviewer" (dict "root" $ "repo" $r.name) }}
{{- else if eq $ns "factory-memory-audit" }}
{{- $bindingHasFR = include "factory.factoryRunForMemoryAudit" $ }}
{{- else if eq $r.agent "planner" }}
{{- $bindingHasFR = include "factory.factoryRunForPlanner" $ }}
{{- end }}
{{- $names := dict }}
{{- if ne $ns "factory-memory-audit" }}
---
# Kept: deleting it would take the Agent's WorkerPool and the git token with
# it; removing a binding is a deliberate cleanup.
apiVersion: v1
kind: Namespace
metadata:
  name: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    factory.jomcgi.dev/repository: {{ $r.name }}
    # Substrate's worker egress policy selects worker pods only in namespaces
    # with this label (projects/home-cluster/platform/substrate).
    factory.jomcgi.dev/substrate-workers: "true"
    # gVisor workers need SYS_ADMIN and no seccomp profile, which the cluster
    # default (projects/home-cluster/nodes/pod-security.yaml) forbids.
    pod-security.kubernetes.io/enforce: privileged
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
    {{- include "factory.keep" $ | nindent 4 }}
{{- end }}
{{- range $agent := $pools }}
{{- $retain := and $r.drainPools (ne $agent (printf "%s-%s" $r.name $r.agent)) }}
---
# Worker pods run as this account, with no API token.
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ $agent }}-worker
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    {{- if $retain }}
    argocd.argoproj.io/sync-options: Prune=false
    {{- end }}
    argocd.argoproj.io/sync-wave: "-2"
automountServiceAccountToken: false
{{- end }}
{{- if $.Values.substrate.credentialProvider.secretReaderBinding }}
{{- $reader := ternary "factory-binding-secret-reader" "substrate-credential-provider" $cutover }}
{{- if $cutover }}
{{- $secrets := list }}
{{- if $workersAI }}{{- $secrets = append $secrets "factory-workers-ai" }}{{- end }}
{{- if has "github-git" $a.egress }}{{- $secrets = append $secrets "github-git" }}{{- end }}
{{- range $server := $servers }}
{{- if eq $server.secret "hindsight-mcp" }}{{ fail "the legacy hindsight-mcp credential is unavailable to this binding" }}{{ end }}
{{- with $server.secret }}{{- $secrets = append $secrets . }}{{- end }}
{{- end }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{ $reader }}
  namespace: {{ $ns }}
  annotations:
    argocd.argoproj.io/sync-wave: "-1"
rules:
  - apiGroups: [""]
    resources: [secrets]
    resourceNames: {{ $secrets | uniq | toJson }}
    verbs: [get]
{{- end }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: {{ $reader }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "-1"
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: {{ ternary "Role" "ClusterRole" $cutover }}
  name: {{ ternary $reader $.Values.substrate.credentialProvider.clusterRole $cutover }}
subjects:
  - kind: ServiceAccount
    name: {{ $.Values.substrate.credentialProvider.serviceAccount }}
    namespace: {{ $.Values.substrate.namespace }}
{{- end }}
{{- range $agent := $pools }}
{{- $retain := and $r.drainPools (ne $agent (printf "%s-%s" $r.name $r.agent)) }}
---
# One worker per concurrent actor. The placement labels keep this Agent's
# actors on this pool (kagent matches them; Substrate copies pool labels to
# its workers).
apiVersion: ate.dev/v1
kind: WorkerPool
metadata:
  name: {{ $agent }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    kagent.dev/worker-pool-name: {{ $agent }}
    kagent.dev/worker-pool-namespace: {{ $ns }}
  annotations:
    {{- if $retain }}
    argocd.argoproj.io/sync-options: Prune=false
    {{- end }}
    {{- if and $.Values.workers.drainBeforeScaleDown (eq (toString ($a.autoscaling | default dict).enabled) "true") }}
    factory.jomcgi.dev/drain-before-scale-down: "true"
    {{- end }}
    argocd.argoproj.io/sync-wave: "2"
spec:
  replicas: {{ $a.concurrency }}
  workerImage: {{ $.Values.workers.image | quote }}
  sandboxClasses:
    - name: gvisor
      configRef:
        name: {{ $.Values.workers.sandboxConfig }}
  template:
    serviceAccountName: {{ $agent }}-worker
    {{- with include "factory.bindingNodeAffinity" (dict "root" $ "agent" $a) }}
    nodeAffinity:
      {{- . | nindent 6 }}
    {{- end }}
    resources:
      {{- toYaml $a.worker.resources | nindent 6 }}
{{- include "factory.workerPoolAutoscaler" (dict "root" $ "agent" $a "key" $r.agent "binding" $r.name "namespace" $ns "pool" $agent "retain" $retain) }}
---
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: {{ include "factory.poolHarness" (dict "pool" $agent "binding" $r "harness" $a.harness) }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    {{- if $retain }}
    argocd.argoproj.io/sync-options: Prune=false
    {{- end }}
    argocd.argoproj.io/sync-wave: "2"
spec:
  {{ $a.harness }}: {}
  {{- if hasKey $r "codexCodeMode" }}
  {{- if or (ne $a.harness "codex") (ne $a.model "gpt-6.2-astra") }}
  {{- fail "codexCodeMode requires the gpt-6.2-astra Codex trial model" }}
  {{- end }}
  workload:
    image: {{ printf "%s@%s" $.Values.codexTrial.image.repository (required "codexCodeMode requires a published trial image digest" $.Values.codexTrial.image.digest) | quote }}
  {{- end }}
  {{- /* reviewer.harnessImage, repositories[].harnessImage or planner.harnessImage (HOME-530, HOME-652, HOME-40); never with codexCodeMode. */}}
  {{- with $r.workloadImage }}
  workload:
    image: {{ . | quote }}
  {{- end }}
  {{- if and $a.effort (ne $a.harness "claude") }}
  {{- fail (printf "agents.%s.effort requires harness claude" $r.agent) }}
  {{- end }}
  env:
    {{- if and (eq $a.harness "claude") $a.effort }}
    - name: CLAUDE_CODE_EFFORT_LEVEL
      value: {{ $a.effort | quote }}
    {{- end }}
    {{- if and $ctx.coder $.Values.coderExplorer.enabled }}
    - name: FACTORY_EXPLORER_URL
      value: {{ required "coderExplorer.url is required when enabled" $.Values.coderExplorer.url | quote }}
    {{- end }}
    {{- if hasKey $r "codexCodeMode" }}
    - name: FACTORY_CODE_MODE
      value: {{ $r.codexCodeMode | quote }}
    {{- end }}
    # git sends a placeholder Authorization to GitHub; the egress gateway
    # replaces it from github-git (EgressPolicy github-git). No credential
    # helper or prompt can hand git anything else.
    - name: GIT_TERMINAL_PROMPT
      value: "0"
    - name: GIT_CONFIG_COUNT
      value: {{ ternary "3" "2" (not (empty $guard)) | quote }}
    - name: GIT_CONFIG_KEY_0
      value: http.{{ $gitOrigin }}/.extraHeader
    - name: GIT_CONFIG_VALUE_0
      value: "Authorization: Basic factory-placeholder"
    - name: GIT_CONFIG_KEY_1
      value: credential.helper
    - name: GIT_CONFIG_VALUE_1
      value: ""
    {{- if $guard }}
    - name: GIT_CONFIG_KEY_2
      value: url.{{ $receiver }}/.pushInsteadOf
    - name: GIT_CONFIG_VALUE_2
      value: "https://github.com/"
    {{- end }}
  substrate:
    workerPoolRef:
      name: {{ $agent }}
    snapshotPolicy:
      location: {{ printf "%s%s/" $.Values.workers.snapshotLocationPrefix $ns | quote }}
{{- end }}
{{- if has "github-git" $a.egress }}
---
# git over HTTPS to GitHub, authenticated with the binding's installation
# token: key `basic` is base64 of x-access-token:<token>, minted by the broker.
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: github-git
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  destinations:
    - origin: https://github.com
    {{- if $guard }}
    - origin: {{ $receiver }}
    {{- end }}
      authentication:
        header: Authorization
        prefix: "Basic "
        secretKeyRef:
          name: github-git
          key: basic
{{- end }}
{{- if $workersAI }}
{{ include "factory.workersAIEgress" (dict "root" $ "namespace" $ns "granted" (has "workers-ai" $a.egress)) }}
{{- end }}
{{- if $toolchain }}
---
# Public tool downloads for this binding only. GitHub itself remains in
# github-git; no credential is attached to any download origin here.
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: homelab-tools
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  destinations:
    - origin: https://dl-cdn.alpinelinux.org
    - origin: https://get.helm.sh
    - origin: https://release-assets.githubusercontent.com
    - origin: https://registry.npmjs.org
    - origin: https://pypi.org
    - origin: https://files.pythonhosted.org
{{- end }}
{{- $directServers := $servers }}
{{- $delegatedServers := list }}
{{- $hideDirect := and $bindingHasFR $.Values.factoryRun.hideDirectMCP (not $guard) }}
{{- if $hideDirect }}
{{- $frEpNames := include "factory.factoryRunCatalogEndpointNames" (dict "root" $ "namespace" $ns) | fromJsonArray }}
{{- $directServers = list }}
{{- range $server := $servers }}
{{- if or $server.secret (not (has $server.name $frEpNames)) }}
{{- $directServers = append $directServers $server }}
{{- else }}
{{- $delegatedServers = append $delegatedServers $server }}
{{- end }}
{{- end }}
{{- end }}
{{- $mcpEgressDests := include "factory.factoryRunMCPEgressDestinations" (dict "direct" $directServers "delegated" $delegatedServers) | fromJsonArray }}
{{- $arms := list (dict "name" "control" "model" $a.model) }}
{{- if .coder }}
{{- with (index ($.Values.connector.bindings | default dict) $r.name) }}
{{- if .arms }}{{- $arms = .arms }}{{- end }}
{{- end }}
{{- end }}
{{- if and (eq $r.agent "reviewer") (ne $a.harness "claude") (eq ($.Values.broker.config.codex | default dict).reasoningEffort "xhigh") }}
{{- $arms = append $arms (dict "name" "interdiff" "model" $a.model "reasoningEffort" "high") }}
{{- end }}
{{- $anyArmWithoutFR := false }}
{{- range $arm := $arms }}
{{- $armFR := false }}
{{- if $ctx.coder }}
{{- $armFR = not (empty (include "factory.factoryRunForCoder" (dict "root" $ "repo" $r.name "arm" $arm.name))) }}
{{- else }}
{{- $armFR = not (empty $bindingHasFR) }}
{{- end }}
{{- if not $armFR }}{{- $anyArmWithoutFR = true }}{{- end }}
{{- end }}
{{- $renderServers := ternary $servers $directServers (or $anyArmWithoutFR (not $hideDirect)) }}
{{- range $server := $renderServers }}
{{- if hasKey $names $server.name }}{{ fail (printf "duplicate MCP server %s" $server.name) }}{{ end }}
{{- $_ := set $names $server.name true }}
---
{{- if $server.hindsight }}
# Shared long-term memory (projects/hindsight). The egress
# gateway injects the token from the Secret; the actor holds a placeholder.
# The controller cannot reach Hindsight, so the agent lists tools at run time.
{{- end }}
apiVersion: api.kagent.dev/v1alpha3
kind: RemoteMCPServer
metadata:
  name: {{ ternary "memory" ($server.name | quote) (eq $server.name "memory") }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    kagent.dev/discovery: disabled
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  description: {{ printf "%s for %s/%s" (ternary "Hindsight memory" $server.name (not (empty $server.hindsight))) $r.owner $r.repo | quote }}
  url: {{ $server.url | quote }}
  protocol: STREAMABLE_HTTP
  {{- with $server.actorJwt }}
  # The gateway injects an actor JWT for these audiences.
  actorJwt:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with $server.secret }}
  headersFrom:
    - name: Authorization
      valueFrom:
        type: Secret
        name: {{ . | quote }}
        key: token
  {{- end }}
{{- end }}
{{- if $bindingHasFR }}
{{- if hasKey $names "factory-run" }}{{ fail "duplicate MCP server factory-run" }}{{ end }}
{{- $_ := set $names "factory-run" true }}
{{- include "factory.factoryRunRemoteMCPServer" (dict "root" $ "namespace" $ns "description" (printf "factory-run for %s/%s" $r.owner $r.repo)) }}
{{- if $mcpEgressDests }}
{{- include "factory.factoryRunMCPEgressPolicy" (dict "root" $ "namespace" $ns "direct" $directServers "delegated" $delegatedServers) }}
{{- end }}
{{- end }}
{{- range $arm := $arms }}
{{- $url := include "factory.brokerRelayURL" $ }}
{{- if $arm.reasoningEffort }}{{- $url = printf "%s/effort/%s" $url $arm.reasoningEffort }}{{- end }}
{{- $suffix := ternary "" (printf "-%s" $arm.name) (eq $arm.name "control") }}
{{- if eq $a.harness "claude" }}
{{- if or $suffix $arm.reasoningEffort }}
{{- fail (printf "agents.%s: harness claude takes no trial arms or reasoning effort; those are Codex relay options" $r.agent) }}
{{- end }}
---
# The broker's Claude relay (HOME-232). kagent binds the base URL's x-api-key
# header to an actor JWT for audience factory-broker; Claude Code holds only
# a placeholder ANTHROPIC_API_KEY.
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata:
  name: {{ $r.agent }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  provider: Anthropic
  model: {{ $arm.model | quote }}
  anthropic:
    baseUrl: {{ include "factory.brokerClaudeRelayURL" $ | quote }}
  actorJwt:
    audiences: [factory-broker]
{{- else }}
---
# The broker's Codex relay. kagent binds the origin's Authorization header
# (prefix "Bearer ") to an actor JWT for audience factory-broker; Codex holds
# only a placeholder.
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata:
  name: {{ $r.agent }}{{ $suffix }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
    {{- if and $suffix (ne $r.agent "reviewer") }}
    {{- include "factory.keep" $ | nindent 4 }}
    {{- end }}
spec:
  provider: OpenAI
  model: {{ $arm.model | quote }}
  openAI:
    baseUrl: {{ $url | quote }}
    apiFormat: responses
  actorJwt:
    audiences: [factory-broker]
{{- end }}
{{- range $agent := $pools }}
{{- $retain := and $r.drainPools (ne $agent (printf "%s-%s" $r.name $r.agent)) }}
{{- $armHasFR := false }}
{{- if $ctx.coder }}
{{- $armHasFR = not (empty (include "factory.factoryRunForCoder" (dict "root" $ "repo" $r.name "arm" $arm.name))) }}
{{- else }}
{{- $armHasFR = not (empty $bindingHasFR) }}
{{- end }}
{{- $armServers := $servers }}
{{- $armUseMCPEgress := false }}
{{- if $armHasFR }}
{{- if $hideDirect }}
{{- $armServers = $directServers }}
{{- $armUseMCPEgress = not (empty $mcpEgressDests) }}
{{- end }}
{{- $armServers = append $armServers (include "factory.factoryRunServer" $ | fromJson) }}
{{- end }}
{{- $promptCtx := dict "root" $ "binding" $r "coder" $ctx.coder "description" $ctx.description "factoryRun" $armHasFR }}
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: {{ $agent }}{{ $suffix }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    factory.jomcgi.dev/repository: {{ $r.name }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
    {{- if and $suffix (ne $r.agent "reviewer") }}
    {{- include "factory.keep" $ | nindent 4 }}
    {{- else if $retain }}
    argocd.argoproj.io/sync-options: Prune=false
    {{- end }}
spec:
  template:
    inline:
      description: {{ printf "%s %s/%s" $description $r.owner $r.repo | quote }}
      modelConfig:
        name: {{ $r.agent }}{{ $suffix }}
      systemPrompt: {{ include "factory.bindingPrompt" $promptCtx | quote }}
      {{- if $armServers }}
      tools:
        {{- range $server := $armServers }}
        - mcp:
            server:
              kind: RemoteMCPServer
              name: {{ ternary "memory" ($server.name | quote) (eq $server.name "memory") }}
            tools: {{ $server.tools | toJson }}
        {{- end }}
      {{- end }}
  harnessRef:
    name: {{ include "factory.poolHarness" (dict "pool" $agent "binding" $r "harness" $a.harness) }}
  {{- if or $a.egress $toolchain $armUseMCPEgress }}
  egressPolicyRefs:
    {{- range $a.egress }}
    - name: {{ . }}
    {{- end }}
    {{- if $toolchain }}
    - name: homelab-tools
    {{- end }}
    {{- if $armUseMCPEgress }}
    - name: factory-run-mcp
    {{- end }}
  {{- end }}
{{- end }}
{{- end }}
{{- if $.Values.networkPolicy.cilium }}
---
# Worker pods: actor traffic arrives only from Substrate's router and leaves
# only through its egress gateway (the cluster-wide substrate-workers policy
# says the same for egress). Nothing else in this namespace has any access.
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: substrate-workers
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
spec:
  endpointSelector:
    matchExpressions:
      - key: ate.dev/worker-pool
        operator: Exists
  ingress:
    - fromEndpoints:
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: {{ $.Values.substrate.namespace }}
            app: atenet-router
      toPorts:
        - ports:
            - port: "8443"
              protocol: TCP
  egress:
    - toEndpoints:
        - matchLabels:
            k8s:io.kubernetes.pod.namespace: {{ $.Values.substrate.namespace }}
            app: atenet-egress
      toPorts:
        - ports:
            - port: "8443"
              protocol: TCP
{{- end }}

{{- end }}

{{/*
The Workers AI token item and its EgressPolicy for one namespace (HOME-926).
Takes root, namespace and granted: true when an Agent in the namespace
references the policy. The caller grants Substrate's credential provider the
read of Secret factory-workers-ai.
*/}}
{{- define "factory.workersAIEgress" -}}
{{- $ := .root }}
---
# The Workers AI token for Clef and Clairic calls (HOME-926). The label lets
# Substrate's credential provider inject its `api-token` field at the egress
# gateway; no pod mounts the Secret. The item is in the vault that holds the
# image pull secret.
apiVersion: onepassword.com/v1
kind: OnePasswordItem
metadata:
  name: factory-workers-ai
  namespace: {{ .namespace }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    substrate.ate.dev/injectable: "true"
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
spec:
  itemPath: {{ printf "%s/factory-workers-ai" (dir $.Values.imagePullSecret.itemPath) | quote }}
---
{{- if .granted }}
# Only an Agent in this namespace that lists `workers-ai` in its
# egressPolicyRefs has the route (HOME-1458). The gateway refuses every
# request to this origin except a POST to a Clef or Clairic run path
# (projects/home-cluster/platform/substrate/resources/atenet-egress-config.yaml).
{{- else }}
# No Agent references this policy: an actor gets the route only when a later
# change adds `workers-ai` to its egressPolicyRefs. The gateway refuses every
# request to this origin except a POST to a Clef or Clairic run path
# (projects/home-cluster/platform/substrate/resources/atenet-egress-config.yaml).
{{- end }}
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: workers-ai
  namespace: {{ .namespace }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  destinations:
    - origin: https://api.cloudflare.com
      authentication:
        header: Authorization
        prefix: "Bearer "
        secretKeyRef:
          name: factory-workers-ai
          key: api-token
{{- end }}
