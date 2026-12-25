{{- define "session-mesh.fullname" -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 54 | trimSuffix "-" -}}
{{- end }}

{{- define "session-mesh.selector" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "session-mesh.labels" -}}
{{ include "session-mesh.selector" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}

{{/* Return a non-empty string only when the release uses distribution. */}}
{{- define "session-mesh.distributed" -}}
{{- $enabled := .Values.cluster.distributionTls.enabled -}}
{{- if kindIs "bool" $enabled -}}
{{- if $enabled }}true{{ end -}}
{{- else if eq $enabled "auto" -}}
{{- if gt (int .Values.replicaCount) 1 }}true{{ end -}}
{{- else -}}
{{- fail "cluster.distributionTls.enabled must be auto, true or false" -}}
{{- end -}}
{{- end }}

{{- define "session-mesh.cookieSecretName" -}}
{{- $tls := .Values.cluster.distributionTls -}}
{{- $auto := $tls.autoProvision -}}
{{- if or $auto.enabled $auto.cookie.enabled $auto.certManager.enabled -}}
{{- $name := $tls.cookieSecretName | default (printf "%s-dist-cookie" (include "session-mesh.fullname" .)) -}}
{{- if eq $name $tls.secretName -}}
{{- fail "distribution provisioning requires separate cookie and TLS Secrets" -}}
{{- end -}}
{{- $name -}}
{{- else -}}
{{- $tls.cookieSecretName | default $tls.secretName -}}
{{- end -}}
{{- end }}
