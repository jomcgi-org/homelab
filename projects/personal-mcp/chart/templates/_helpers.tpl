{{- define "personal-mcp.fullname" -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "personal-mcp.selectorLabels" -}}
app.kubernetes.io/name: personal-mcp
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "personal-mcp.labels" -}}
{{ include "personal-mcp.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* Deploy by digest when the build stamped one. */}}
{{- define "personal-mcp.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag }}
{{- end -}}
{{- end -}}
