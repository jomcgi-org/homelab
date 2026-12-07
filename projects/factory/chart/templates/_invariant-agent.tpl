{{/* The Fable and Arbiter atespaces (docs/agents/invariant-agents.md). */}}
{{- define "factory.fableNamespace" -}}factory-fable{{- end }}
{{- define "factory.arbiterNamespace" -}}factory-arbiter{{- end }}

{{/*
factory.invariantAgent: one Claude Code Agent in its own namespace and
atespace, for templates/fable.yaml and templates/arbiter.yaml. Takes root,
key (the values key), namespace, name, description and values.

Its model calls go through the broker's Claude relay with an actor JWT, and
the broker must admit only `model` for this atespace. It reads the public repository from github.com without a git credential. Only Fable receives a Hindsight binding.

values.workersAI adds the Workers AI route for Clef and Clairic, as
intsecAudit.workersAI does (HOME-1458): the token item and EgressPolicy
`workers-ai` (factory.workersAIEgress), and a Role that lets Substrate's
credential provider read that Secret. The egress gateway injects the
token; the sandbox holds a placeholder.
*/}}
{{- define "factory.invariantAgent" -}}
{{- $ := .root }}
{{- $v := .values }}
{{- $ns := .namespace }}
{{- $worker := printf "%s-worker" .name }}
{{- $reader := printf "%s-secret-reader" $ns }}
{{- if not (and $.Values.broker.enabled $.Values.broker.claude.enabled) }}
{{- fail (printf "%s needs broker.enabled and broker.claude.enabled: its model calls go to the broker's Claude relay" .key) }}
{{- end }}
{{- if not (has $ns $.Values.kagent.rbac.namespaces) }}
{{- fail (printf "%s: add namespace %s to kagent.rbac.namespaces so the controller watches it" .key $ns) }}
{{- end }}
{{- if not (regexMatch "@sha256:[0-9a-f]{64}$" ($v.harnessImage | default "")) }}
{{- fail (printf "%s.harnessImage: set a digest-pinned Claude harness image" .key) }}
{{- end }}
{{- /*
Each allowlist entry of this atespace lists its one model. The broker prefers
an exact subject key to the session-* entry (broker/relay/claude.go,
allowedModels), so the rule covers every actor/<namespace>/ key.
*/}}
{{- $subject := printf "actor/%s/session-*" $ns }}
{{- $allowlist := $.Values.broker.claude.modelAllowlist | default dict }}
{{- if not (hasKey $allowlist $subject) }}
{{- fail (printf "%s: add %s with %s to broker.claude.modelAllowlist" .key $subject $v.model) }}
{{- end }}
{{- $key := .key }}
{{- range $entry, $models := $allowlist }}
{{- if and (hasPrefix (printf "actor/%s/" $ns) $entry) (ne (toJson $models) (toJson (list $v.model))) }}
{{- fail (printf "%s: broker.claude.modelAllowlist %s must list only %s" $key $entry $v.model) }}
{{- end }}
{{- end }}
---
# Kept: deleting it would take the WorkerPool and the session snapshots.
apiVersion: v1
kind: Namespace
metadata:
  name: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    # Substrate's worker egress policy selects worker pods only in namespaces
    # with this label (projects/home-cluster/platform/substrate).
    factory.jomcgi.dev/substrate-workers: "true"
    # gVisor workers need SYS_ADMIN and no seccomp profile, which the cluster
    # default (projects/home-cluster/nodes/pod-security.yaml) forbids.
    pod-security.kubernetes.io/enforce: privileged
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
    {{- include "factory.keep" $ | nindent 4 }}
---
# Worker pods run as this account, with no API token.
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ $worker }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
automountServiceAccountToken: false
---
# One worker per session at a time (values.worker.replicas, default 1).
apiVersion: ate.dev/v1
kind: WorkerPool
metadata:
  name: {{ .name }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    kagent.dev/worker-pool-name: {{ .name }}
    kagent.dev/worker-pool-namespace: {{ $ns }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  replicas: {{ $v.worker.replicas | default 1 | int }}
  workerImage: {{ $.Values.workers.image | quote }}
  sandboxClasses:
    - name: gvisor
      configRef:
        name: {{ $.Values.workers.sandboxConfig }}
  template:
    serviceAccountName: {{ $worker }}
    {{- with include "factory.agentNodeAffinity" $ }}
    nodeAffinity:
      {{- . | nindent 6 }}
    {{- end }}
    resources:
      {{- toYaml $v.worker.resources | nindent 6 }}
---
# The broker's Claude relay (HOME-232). kagent binds the base URL's x-api-key
# header to an actor JWT for audience factory-broker; Claude Code holds only
# a placeholder ANTHROPIC_API_KEY.
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata:
  name: {{ .name }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  provider: Anthropic
  model: {{ $v.model | quote }}
  anthropic:
    baseUrl: {{ include "factory.brokerClaudeRelayURL" $ | quote }}
  actorJwt:
    audiences: [factory-broker]
---
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata:
  name: claude
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  claude: {}
  workload:
    image: {{ $v.harnessImage | quote }}
  env:
    {{- with $v.effort }}
    # Claude Code's reasoning effort for every turn of the session.
    - name: CLAUDE_CODE_EFFORT_LEVEL
      value: {{ . | quote }}
    {{- end }}
    # No credential helper or prompt: git has no credential to send, so it
    # reads only the public repository.
    - name: GIT_TERMINAL_PROMPT
      value: "0"
    - name: GIT_CONFIG_COUNT
      value: "1"
    - name: GIT_CONFIG_KEY_0
      value: credential.helper
    - name: GIT_CONFIG_VALUE_0
      value: ""
  substrate:
    workerPoolRef:
      name: {{ .name }}
    snapshotPolicy:
      location: {{ printf "%s%s/" $.Values.workers.snapshotLocationPrefix $ns | quote }}
---
# The public repository only, with no credential.
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: {{ .name }}-sources
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  destinations:
    - origin: https://github.com
{{- if $v.workersAI }}
{{ include "factory.workersAIEgress" (dict "root" $ "namespace" $ns "granted" true) }}
{{- end }}
{{- if and $.Values.substrate.credentialProvider.secretReaderBinding (or $v.workersAI (eq .name "fable")) }}
---
# Substrate's credential provider reads the listed Secrets to inject at the
# egress gateway. The namespace also needs its entry in Substrate's
# credentialProvider.namespacePolicies.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{ $reader }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "-1"
rules:
  - apiGroups: [""]
    resources: [secrets]
    resourceNames:
      {{- if eq .name "fable" }}
      - hindsight-fable
      {{- end }}
      {{- if $v.workersAI }}
      - factory-workers-ai
      {{- end }}
    verbs: [get]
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
  kind: Role
  name: {{ $reader }}
subjects:
  - kind: ServiceAccount
    name: {{ $.Values.substrate.credentialProvider.serviceAccount }}
    namespace: {{ $.Values.substrate.namespace }}
{{- end }}
{{- if eq .name "fable" }}
---
apiVersion: api.kagent.dev/v1alpha3
kind: RemoteMCPServer
metadata:
  name: memory
  namespace: {{ $ns }}
  labels:
    kagent.dev/discovery: disabled
spec:
  description: Homelab Hindsight memory for {{ .name }}
  protocol: STREAMABLE_HTTP
  url: http://hindsight-api.hindsight.svc.{{ $.Values.clusterDomain }}:8888/mcp/homelab/
  headersFrom:
    - name: Authorization
      valueFrom: {type: Secret, name: hindsight-{{ .name }}, key: token}
{{- end }}
{{- $frInv := ternary (include "factory.factoryRunForFable" $) (include "factory.factoryRunForArbiter" $) (eq .name "fable") }}
{{- if $frInv }}
{{- include "factory.factoryRunRemoteMCPServer" (dict "root" $ "namespace" $ns "description" (printf "factory-run for %s" .name)) }}
{{- end }}
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: {{ .name }}
  namespace: {{ $ns }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  template:
    inline:
      description: {{ .description | quote }}
      modelConfig:
        name: {{ .name }}
      {{- /* The connector reads Fable's result as a planner run, including its tool lessons. */}}
      {{- $prompt := ternary (printf "%s\n%s\n%s" $v.systemPrompt ($.Files.Get "files/tool-lessons-prompt.txt") ($.Files.Get "files/retain-prompt.txt")) $v.systemPrompt (eq .name "fable") }}
      {{- if $frInv }}
      {{- $prompt = printf "%s%s" $prompt (include "factory.factoryRunPrompt" (dict "root" $ "hasEndpoints" false "playwright" false)) }}
      {{- end }}
      systemPrompt: {{ $prompt | quote }}
      {{- if or $frInv (eq .name "fable") }}
      tools:
        {{- if eq .name "fable" }}
        - mcp:
            server: {kind: RemoteMCPServer, name: memory}
            tools: [recall, retain]
        {{- end }}
        {{- if $frInv }}
        {{- include "factory.factoryRunAgentTool" $ | nindent 8 }}
        {{- end }}
      {{- end }}
  harnessRef:
    name: claude
  egressPolicyRefs:
    - name: {{ .name }}-sources
    {{- if $v.workersAI }}
    - name: workers-ai
    {{- end }}
{{- if $.Values.networkPolicy.cilium }}
---
# Worker pods: kagent's A2A calls reach the actor only through Substrate's
# router, and actor traffic leaves only through its egress gateway, which
# admits only the relay and the EgressPolicy origins for this actor.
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
