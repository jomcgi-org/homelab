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

{{/* The mounted files and the server name of the upstream TLS, as in Mesh.Config. */}}
{{- define "session-mesh.upstreamTls" -}}
{{- $upstream := .Values.wedges.ingress.upstreamTls -}}
ca_file: /var/run/mesh-upstream-ca/{{ if $upstream.caSecretName }}ca.crt{{ else }}trust-bundle.pem{{ end }}
{{- if $upstream.clientPodCertificate.enabled }}
cert_file: /var/run/mesh-upstream-cert/credential-bundle.pem
{{- else if $upstream.clientSecretName }}
cert_file: /var/run/mesh-upstream-cert/tls.crt
key_file: /var/run/mesh-upstream-cert/tls.key
{{- end }}
{{- with $upstream.serverName }}
server_name: {{ . | quote }}
{{- end }}
{{- end }}

{{/* The port of the shared upstream. The control plane and Envoy must get the same one. */}}
{{- define "session-mesh.upstreamClusterPort" -}}
{{- $ingress := .Values.wedges.ingress -}}
{{- $port := $ingress.envoySidecar.dynamicModule.upstreamClusterPort -}}
{{- /* A plain default would replace the invalid port 0. */ -}}
{{- if or (kindIs "invalid" $port) (eq (toString $port) "") -}}
{{- if $ingress.upstreamTls.enabled }}443{{ else }}80{{ end -}}
{{- else if or (lt (int $port) 1) (gt (int $port) 65535) -}}
{{- fail "wedges.ingress.envoySidecar.dynamicModule.upstreamClusterPort must be from 1 to 65535" -}}
{{- else -}}
{{- int $port -}}
{{- end -}}
{{- end }}
