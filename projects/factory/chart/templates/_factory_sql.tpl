{{/*
factory_sql for the factory's own agents (HOME-1163): the coder, reviewer
and planner bindings (the planner runs every planner schedule, triage
included) get factory-observe's factory_schema and factory_sql with an
actor JWT. factory-observe admits their atespaces, gives them only those two
tools and reads with factory_reader, which row security keeps from
gloves-off rows and embargoed security work. Off unless observe and the
Discord bridge are on, as for the server itself.
*/}}
{{- define "factory.factorySQLOn" -}}
{{- $o := .Values.observe | default dict -}}
{{- if and $o.enabled .Values.discord.bridge.enabled ($o.factoryAgents | default dict).enabled -}}true{{- end -}}
{{- end }}

{{/* The factory agents' atespaces, as a JSON list: each coding binding, its review binding and the planner. */}}
{{- define "factory.factoryAgentAtespaces" -}}
{{- $out := list -}}
{{- if include "factory.factorySQLOn" . -}}
{{- range $r := .Values.repositories -}}
{{- if not (index ($.Values.observe.repositoryReads | default dict) ($r.name | default "")) -}}
{{- $out = append $out $r.namespace -}}
{{- if $.Values.reviewer.enabled -}}
{{- $out = append $out (include "factory.reviewerNamespace" (dict "root" $ "binding" $r)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if .Values.planner.enabled -}}
{{- $out = append $out (include "factory.plannerNamespace" .) -}}
{{- end -}}
{{- end -}}
{{- $out | uniq | toJson -}}
{{- end }}

{{/* The MCP server each factory binding gets, as a JSON object, or nothing when off. */}}
{{- define "factory.factorySQLServer" -}}
{{- if include "factory.factorySQLOn" . -}}
{{- dict "name" "factory-db" "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" .Values.discord.bridge.namespace .Values.clusterDomain) "actorJwt" (dict "audiences" (list "factory-observe")) "tools" (list "factory_schema" "factory_sql") | toJson -}}
{{- end -}}
{{- end }}
