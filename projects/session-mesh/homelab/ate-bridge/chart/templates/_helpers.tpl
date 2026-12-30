{{- define "ate-bridge.selector" -}}
app.kubernetes.io/name: ate-bridge
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "ate-bridge.labels" -}}
{{ include "ate-bridge.selector" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}

{{- define "ate-bridge.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else if .Values.image.tag -}}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag -}}
{{- else -}}
{{- fail "image.digest or image.tag is required" -}}
{{- end -}}
{{- end }}

{{- /* Not empty when a listener checks ServiceAccount tokens with TokenReview. */ -}}
{{- define "ate-bridge.tokenReview" -}}
{{- if or (and .Values.serviceCallers.enabled .Values.serviceCallers.callers) (and .Values.computeIngest.enabled .Values.computeIngest.callers) -}}
true
{{- end -}}
{{- end }}
