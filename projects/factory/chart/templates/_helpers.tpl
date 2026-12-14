{{/* Common labels for resources this chart owns (not the kagent subchart's). */}}
{{- define "factory.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: factory
{{- end }}

{{/* The namespace kagent is installed in. */}}
{{- define "factory.kagentNamespace" -}}
{{- .Values.kagent.namespaceOverride | default .Release.Namespace -}}
{{- end }}

{{/* "true" when this chart installs kagent. */}}
{{- define "factory.kagentInstall" -}}
{{- if eq .Values.kagent.mode "install" -}}true{{- end -}}
{{- end }}

{{/* Selector labels of the kagent subchart's pods, by component. */}}
{{- define "factory.kagentSelector" -}}
app.kubernetes.io/name: kagent
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* The CRD names in crds/, from their file names (api.kagent.dev_<plural>.yaml). */}}
{{- define "factory.kagentCRDNames" -}}
{{- $names := list -}}
{{- range $path, $_ := .Files.Glob "crds/api.kagent.dev_*.yaml" -}}
{{- $names = append $names (printf "%s.api.kagent.dev" (base $path | trimPrefix "api.kagent.dev_" | trimSuffix ".yaml")) -}}
{{- end -}}
{{- $names | toJson -}}
{{- end }}

{{/* The credential broker's name: its ServiceAccount, Deployment and Service. */}}
{{- define "factory.brokerName" -}}factory-broker{{- end }}

{{/* Selector labels of the broker's pods. */}}
{{- define "factory.brokerSelector" -}}
app.kubernetes.io/name: factory-broker
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/* The broker image, by digest once helm_chart(images) has pinned it. */}}
{{- define "factory.brokerImage" -}}
{{- $i := .Values.broker.image -}}
{{- if $i.digest -}}{{ $i.repository }}@{{ $i.digest }}{{- else -}}{{ $i.repository }}:{{ $i.tag }}{{- end -}}
{{- end }}

{{/*
The relay's base URL for ModelConfigs: a DNS name, cleartext through
Substrate's egress gateway. Fully qualified: Substrate resolves actor
destinations as absolute names, so a search-domain name such as
<svc>.<ns>.svc gets NXDOMAIN.
*/}}
{{- define "factory.brokerRelayURL" -}}
http://{{ include "factory.brokerName" . }}.{{ .Values.broker.namespace }}.svc.{{ .Values.clusterDomain }}/v1
{{- end }}

{{/*
The Claude relay's base URL, on the same Service. Claude Code appends
/v1/messages to ANTHROPIC_BASE_URL, so this ends in /anthropic without /v1.
*/}}
{{- define "factory.brokerClaudeRelayURL" -}}
http://{{ include "factory.brokerName" . }}.{{ .Values.broker.namespace }}.svc.{{ .Values.clusterDomain }}/anthropic
{{- end }}

{{- define "factory.taskPinIssuerVolume" -}}
- name: task-pin-issuer
  projected:
    sources:
      - clusterTrustBundle:
          signerName: servicedns.podcert.ate.dev/identity
          labelSelector:
            matchLabels:
              podcert.ate.dev/canarying: live
          path: trust-bundle.pem
{{- end }}

{{/*
The required node affinity of agent runtime pods (workers.agentNodeLabel):
a NodeAffinity body for a WorkerPool's template.nodeAffinity or a pod's
affinity.nodeAffinity. Empty when the label is null.
*/}}
{{- define "factory.agentNodeAffinity" -}}
{{- with .Values.workers.agentNodeLabel }}
requiredDuringSchedulingIgnoredDuringExecution:
  nodeSelectorTerms:
    - matchExpressions:
        - key: {{ .key | quote }}
          operator: In
          values: [{{ .value | quote }}]
{{- end }}
{{- end }}

{{/*
The node affinity of a repository binding's WorkerPool. worker.agentNodes
"preferred" turns the agent-node requirement into a preference: the pool
schedules on agent nodes while they have room and falls back to the
operator workstation node (HOME-1659). Any other value keeps the
requirement. Takes (dict "root" $ "agent" $a).
*/}}
{{- define "factory.bindingNodeAffinity" -}}
{{- $mode := ((.agent.worker | default dict).agentNodes | default "required") }}
{{- if eq $mode "preferred" }}
{{- with .root.Values.workers.agentNodeLabel }}
preferredDuringSchedulingIgnoredDuringExecution:
  - weight: 100
    preference:
      matchExpressions:
        - key: {{ .key | quote }}
          operator: In
          values: [{{ .value | quote }}]
{{- end }}
{{- else }}
{{- include "factory.agentNodeAffinity" .root }}
{{- end }}
{{- end }}

{{/* The broker's grant Secret and quota ConfigMap names. */}}
{{- define "factory.brokerGrantSecret" -}}factory-broker-grant-{{ .Values.broker.grant }}{{- end }}
{{- define "factory.brokerQuotaConfigMap" -}}factory-broker-quota{{- end }}

{{/* The kagent Agent (and its WorkerPool) of a repository binding: its pool, or <name>-<agent>. */}}
{{- define "factory.bindingAgentName" -}}{{ .pool | default (printf "%s-%s" .name .agent) }}{{- end }}

{{/* Keep annotations for state that must outlive the Application. */}}
{{- define "factory.keep" -}}
argocd.argoproj.io/sync-options: Prune=false,Delete=false
helm.sh/resource-policy: keep
{{- end }}

{{/* "true" when a workload runs in the factory namespace (broker.namespace). */}}
{{- define "factory.factoryWorkloads" -}}
{{- if .Values.broker.enabled -}}true{{- end -}}
{{- end }}

{{/* The pod's imagePullSecrets for private first-party images. */}}
{{- define "factory.imagePullSecrets" -}}
{{- if .Values.imagePullSecret.enabled }}
imagePullSecrets:
  - name: {{ .Values.imagePullSecret.name }}
{{- end }}
{{- end }}

{{/*
factory.goalReasons is "true" when the reviewer serves goal reasons to the
connector (HOME-251). Only Cilium policies that admit the connector alone
may expose the listener, so enabling it without them fails the render.
*/}}
{{- define "factory.goalReasons" -}}
{{- $g := .Values.reviewer.goalReasons | default dict }}
{{- if and .Values.reviewer.enabled $g.enabled }}
{{- if not (and .Values.connector.enabled .Values.itsaplan.enabled .Values.networkPolicy.cilium) }}
{{- fail "reviewer.goalReasons.enabled needs connector.enabled, itsaplan.enabled and networkPolicy.cilium" }}
{{- end }}
{{- print "true" }}
{{- end }}
{{- end }}

{{- define "factory.reviewBrokerSelector" -}}
app.kubernetes.io/name: factory-review-broker
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
The bindings the review broker mints the reviewer App's read-only agent token
(github-git, contents: read) for, as JSON: each repository's review namespace,
and the planner's namespace when planner.enabled (HOME-40). Only the review
broker holds the reviewer App key (HOME-294-1).
broker-admission.yaml derives its allowed namespaces from this helper. When changing
them, check the independent exact list in broker_admission_test.py against the intended
namespaces and run //projects/factory/chart:broker_admission_test before the first push.
Locally: python3 -m pytest projects/factory/chart/broker_admission_test.py
*/}}
{{- define "factory.reviewBrokerBindings" -}}
{{- $out := list -}}
{{- if or .Values.reviewer.enabled .Values.v2.enabled -}}
{{- range .Values.repositories -}}
{{- $out = append $out (dict "name" .name "repository" (printf "%s/%s" .owner .repo) "namespace" (include "factory.reviewerNamespace" (dict "root" $ "binding" .))) -}}
{{- end -}}
{{- if .Values.planner.enabled -}}
{{- $r := include "factory.plannerRepository" . | fromJson -}}
{{- $out = append $out (dict "name" (printf "planner-%s" $r.name) "repository" (printf "%s/%s" $r.owner $r.repo) "namespace" (include "factory.plannerNamespace" .)) -}}
{{- if hasKey (.Values.connector.plannerAgents | default dict) "memory-audit" -}}
{{- $out = append $out (dict "name" "memory-audit" "repository" (printf "%s/%s" $r.owner $r.repo) "namespace" "factory-memory-audit") -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end }}

{{- define "factory.intsecWriter" -}}
apiVersion: v1
kind: ConfigMap
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
rules:
  - apiGroups: [""]
    resources: [configmaps]
    resourceNames: [{{ .name }}-writer]
    verbs: [get, update]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
subjects:
  - {kind: ServiceAccount, name: {{ .name }}-writer, namespace: {{ .namespace }}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: {{ .name }}-writer}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
spec:
  replicas: 1
  selector:
    matchLabels: {app.kubernetes.io/name: {{ .name }}-writer}
  template:
    metadata:
      labels: {app.kubernetes.io/name: {{ .name }}-writer}
    spec:
      serviceAccountName: {{ .name }}-writer
      {{- include "factory.imagePullSecrets" .root | nindent 6 }}
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        seccompProfile: {type: RuntimeDefault}
      containers:
        - name: writer
          image: {{ include "factory.connectorImage" .root | quote }}
          args: ["intsec-writer", "{{ .name }}-writer"]
          ports: [{containerPort: 8080, name: http}]
          readinessProbe: {tcpSocket: {port: http}}
          resources:
            requests: {cpu: 5m, memory: 32Mi}
            limits: {memory: 128Mi}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: {drop: ["ALL"]}
---
apiVersion: v1
kind: Service
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
spec:
  selector: {app.kubernetes.io/name: {{ .name }}-writer}
  ports: [{port: 8080, targetPort: http}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
spec:
  podSelector:
    matchLabels: {app.kubernetes.io/name: {{ .name }}-writer}
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:
            matchLabels: {app.kubernetes.io/name: {{ .name }}}
      ports: [{port: 8080, protocol: TCP}]
{{- if .root.Values.networkPolicy.cilium }}
---
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: {{ .name }}-writer, namespace: {{ .namespace }}}
spec:
  endpointSelector:
    matchLabels: {app.kubernetes.io/name: {{ .name }}-writer}
  egress:
    - toEntities: [kube-apiserver]
      toPorts:
        - ports: [{port: "6443", protocol: TCP}]
{{- end }}
{{- end -}}
{{/* The original pool retains its published Harness name during a drain. */}}
{{- define "factory.poolHarness" -}}
{{- ternary .harness .pool (or (empty .binding.drainPools) (eq .pool (printf "%s-%s" .binding.name .binding.agent))) -}}
{{- end -}}
