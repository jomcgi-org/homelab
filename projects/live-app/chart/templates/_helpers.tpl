{{- define "live-app.labels" -}}
app.kubernetes.io/name: live-app
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "live-app.stateSelectorLabels" -}}
app.kubernetes.io/name: live-app-state
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "live-app.stateLabels" -}}
{{ include "live-app.stateSelectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}
