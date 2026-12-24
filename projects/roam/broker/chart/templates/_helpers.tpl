{{- define "roam-broker.name" -}}
roam-broker
{{- end -}}

{{- define "roam-broker.fullname" -}}
roam-broker
{{- end -}}

{{- define "roam-broker.labels" -}}
app.kubernetes.io/name: {{ include "roam-broker.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "roam-broker.selectorLabels" -}}
app.kubernetes.io/name: {{ include "roam-broker.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "roam-broker.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag }}
{{- end -}}
{{- end -}}
