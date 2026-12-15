{{- define "bosun.labels" -}}
app.kubernetes.io/part-of: bosun
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "bosun.keep" -}}
argocd.argoproj.io/sync-options: Prune=false,Delete=false
helm.sh/resource-policy: keep
{{- end -}}

{{- define "bosun.imageRef" -}}
{{- if .digest -}}
{{ printf "%s@%s" .repository .digest }}
{{- else -}}
{{ printf "%s:%s" .repository (.tag | default "latest") }}
{{- end -}}
{{- end -}}

{{- define "bosun.agentNodeAffinity" -}}
{{- with .Values.workers.agentNodeLabel }}
requiredDuringSchedulingIgnoredDuringExecution:
  nodeSelectorTerms:
    - matchExpressions:
        - key: {{ .key | quote }}
          operator: In
          values:
            - {{ .value | quote }}
{{- end }}
{{- end -}}

{{- define "bosun.vaultItemPath" -}}
{{ printf "vaults/%s/items/%s" .vault .item }}
{{- end -}}
