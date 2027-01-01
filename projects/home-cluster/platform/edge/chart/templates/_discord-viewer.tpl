{{- /*
Both viewers use the same edge boundary. Only the index receives the verified
edge_groups claim, so it can list the caller's servers. Each server prefix
admits that server's members and admins. Other paths admit admins only.
Keep the route and its policies in one sync wave so the policies can attach.
*/ -}}
{{- define "edge.discordViewer" -}}
{{- $name := .name }}
{{- $viewer := .viewer }}
{{- $servers := .root.Values.artifacts.servers }}
{{- $groups := list }}
{{- range $servers }}
{{- $groups = append $groups (printf "discord-%s" .) }}
{{- end }}
{{- $sections := concat $servers (list "index" "admins") }}
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: {{ $name }}
  namespace: {{ .root.Release.Namespace }}
  annotations:
    argocd.argoproj.io/sync-wave: "1"
spec:
  parentRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      name: edge
      sectionName: http
  hostnames: [{{ $viewer.hostname }}]
  rules:
    {{- range $id := $sections }}
    - name: {{ include "edge.viewerSection" $id }}
      matches:
        {{- if eq $id "admins" }}
        - path:
            type: PathPrefix
            value: /
        {{- else if eq $id "index" }}
        - path:
            type: Exact
            value: /
        - path:
            type: Exact
            value: /_static/app.css
        {{- if eq $name "gallery" }}
        - path:
            type: Exact
            value: /_static/favicon.svg
        {{- end }}
        {{- else }}
        - path:
            type: PathPrefix
            value: /{{ $id }}/
        - path:
            type: Exact
            value: /{{ $id }}
        {{- end }}
      filters:
        - type: RequestHeaderModifier
          requestHeaderModifier:
            remove: [Cookie, Authorization]
        - type: ResponseHeaderModifier
          responseHeaderModifier:
            set:
              - name: Content-Security-Policy
                value: {{ $viewer.contentSecurityPolicy | quote }}
              - name: X-Content-Type-Options
                value: nosniff
              - name: Referrer-Policy
                value: no-referrer
              - name: Cross-Origin-Resource-Policy
                value: same-origin
              - name: X-Frame-Options
                value: DENY
            remove: [Set-Cookie, Access-Control-Allow-Origin]
      backendRefs:
        - group: ""
          kind: Service
          name: {{ $viewer.service }}
          namespace: {{ $viewer.namespace }}
          port: {{ $viewer.port }}
          weight: 1
    {{- end }}
{{- range $id := $sections }}
---
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: {{ $name }}-{{ include "edge.viewerSection" $id }}
  namespace: {{ $.root.Release.Namespace }}
  annotations:
    argocd.argoproj.io/sync-wave: "1"
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: {{ $name }}
      sectionName: {{ include "edge.viewerSection" $id }}
  # Inherit OIDC sign-in and replace authorization for just this rule.
  mergeType: JSONMerge
  {{- $auth := dict "Values" $.root.Values "adminOnly" true }}
  {{- if eq $id "index" }}
  {{- $_ := set $auth "extraGroups" $groups }}
  {{- $_ := set $auth "extraClaimToHeaders" (list (dict "claim" "edge_groups" "header" $.header)) }}
  {{- else if ne $id "admins" }}
  {{- $_ := set $auth "extraGroups" (list (printf "discord-%s" $id)) }}
  {{- end }}
  {{- include "edge.operatorAuthorization" $auth | nindent 2 }}
{{- end }}
{{- end -}}

{{- define "edge.viewerSection" -}}
{{- if or (eq . "index") (eq . "admins") -}}
{{ . }}
{{- else -}}
server-{{ . }}
{{- end -}}
{{- end -}}
