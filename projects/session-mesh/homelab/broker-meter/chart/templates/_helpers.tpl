{{- define "broker-meter.selector" -}}
app.kubernetes.io/name: broker-meter
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "broker-meter.labels" -}}
{{ include "broker-meter.selector" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}

{{- define "broker-meter.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else if .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag -}}
{{- else -}}
{{- fail "image.digest or image.tag is required" -}}
{{- end -}}
{{- end }}
