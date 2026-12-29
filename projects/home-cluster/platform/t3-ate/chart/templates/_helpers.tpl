{{- define "t3-ate.fullname" -}}
t3-ate-bridge
{{- end -}}

{{- define "t3-ate.selectorLabels" -}}
app.kubernetes.io/name: t3-ate-bridge
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "t3-ate.labels" -}}
{{ include "t3-ate.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "t3-ate.serviceAccountName" -}}
{{- .Values.serviceAccount.name | default (include "t3-ate.fullname" .) -}}
{{- end -}}

{{/* Deploy by digest when the build stamped one; otherwise use repository:tag. */}}
{{- define "t3-ate.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag }}
{{- end -}}
{{- end -}}

{{/* The bridge's config.json. */}}
{{- define "t3-ate.config" -}}
{{- $monitored := .Values.monitorAtespaces | default list -}}
{{- range .Values.orchestrators -}}
{{- $monitored = append $monitored .atespace -}}
{{- end -}}
{{- dict
  "defaultAgentId" (.Values.defaultAgentId | default "")
  "temporalNamespace" (.Values.temporalNamespace | default .Values.temporal.temporalNamespace | default "factory")
  "agents" (.Values.agents | default list)
  "monitorAtespaces" ($monitored | uniq)
| toPrettyJson -}}
{{- end -}}
