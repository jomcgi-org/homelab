{{/* Common labels for resources this chart owns. */}}
{{- define "factory.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: factory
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

{{/* The observe image, by digest once helm_chart(images) has pinned it. */}}
{{- define "factory.observeImage" -}}
{{- $i := .Values.observe.image -}}
{{- if $i.digest -}}{{ $i.repository }}@{{ $i.digest }}{{- else -}}{{ $i.repository }}:{{ $i.tag }}{{- end -}}
{{- end }}

{{/* The broker's grant Secret and quota ConfigMap names. */}}
{{- define "factory.brokerGrantSecret" -}}factory-broker-grant-{{ .Values.broker.grant }}{{- end }}
{{- define "factory.brokerQuotaConfigMap" -}}factory-broker-quota{{- end }}

{{/*
Keep annotations for state that must outlive the Application. Argo CD does not
prune such an object after it leaves the chart. IgnoreExtraneous then keeps the
Application Synced: while it is OutOfSync, each commit on main starts a full sync.
*/}}
{{- define "factory.keep" -}}
argocd.argoproj.io/sync-options: Prune=false,Delete=false
argocd.argoproj.io/compare-options: IgnoreExtraneous
helm.sh/resource-policy: keep
{{- end }}

{{/* "true" when a workload runs in the factory namespace (broker.namespace). */}}
{{- define "factory.factoryWorkloads" -}}
{{- if or .Values.broker.enabled .Values.v2.enabled -}}true{{- end -}}
{{- end }}

{{/*
Egress to outside names on 443, for the list of names in the context. The DNS
rule has the same names, so the pod does not depend on the wildcard in the
cluster baseline (HOME-1058).
*/}}
{{- define "factory.outsideEgress" -}}
{{- $names := list -}}
{{- range . }}{{ $names = append $names (dict "matchName" .) }}{{ end -}}
- toEndpoints:
    - matchLabels:
        k8s:io.kubernetes.pod.namespace: kube-system
        k8s:k8s-app: kube-dns
  toPorts:
    - ports: [{port: "53", protocol: ANY}]
      rules:
        dns: {{ toJson $names }}
- toFQDNs: {{ toJson $names }}
  toPorts:
    - ports: [{port: "443", protocol: TCP}]
{{- end }}

{{/* The pod's imagePullSecrets for private first-party images. */}}
{{- define "factory.imagePullSecrets" -}}
{{- if .Values.imagePullSecret.enabled }}
imagePullSecrets:
  - name: {{ .Values.imagePullSecret.name }}
{{- end }}
{{- end }}

{{- define "factory.reviewBrokerSelector" -}}
app.kubernetes.io/name: factory-review-broker
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/* The read-only review namespace for a repository binding. */}}
{{- define "factory.reviewerNamespace" -}}{{ printf "%s-review" .binding.namespace }}{{- end }}

{{/*
The bindings the review broker mints the reviewer App's read-only agent token
(github-git, contents: read) for, as JSON: each repository's review namespace.
Only the review broker holds the reviewer App key (HOME-294-1).
broker-admission.yaml derives its allowed namespaces from this helper. When changing
them, check the independent exact list in broker_admission_test.py against the intended
namespaces and run //projects/factory/chart:broker_admission_test before the first push.
Locally: python3 -m pytest projects/factory/chart/broker_admission_test.py
*/}}
{{- define "factory.reviewBrokerBindings" -}}
{{- $out := list -}}
{{- if .Values.v2.enabled -}}
{{- range .Values.repositories -}}
{{- $out = append $out (dict "name" .name "repository" (printf "%s/%s" .owner .repo) "namespace" (include "factory.reviewerNamespace" (dict "root" $ "binding" .))) -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end }}
