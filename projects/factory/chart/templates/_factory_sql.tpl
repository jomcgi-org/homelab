{{/*
factory_sql for the factory's own agents (HOME-1163): the coder, reviewer
and planner atespaces get factory-observe's factory_schema and factory_sql with
an actor JWT. factory-observe admits their atespaces, gives them only those two
tools and reads with factory_reader, which row security keeps from gloves-off
rows and embargoed security work.
*/}}
{{- define "factory.factorySQLOn" -}}
{{- $o := .Values.observe | default dict -}}
{{- if and $o.enabled ($o.factoryAgents | default dict).enabled -}}true{{- end -}}
{{- end }}

{{/* The factory agents' atespaces, as a JSON list: each coding binding, its review binding and extra SQL atespaces. */}}
{{- define "factory.factoryAgentAtespaces" -}}
{{- $out := list -}}
{{- if include "factory.factorySQLOn" . -}}
{{- range $r := .Values.repositories -}}
{{- if not (index ($.Values.observe.repositoryReads | default dict) ($r.name | default "")) -}}
{{- $out = append $out $r.namespace -}}
{{- if $.Values.v2.enabled -}}
{{- $out = append $out (include "factory.reviewerNamespace" (dict "root" $ "binding" $r)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range ((.Values.observe.factoryAgents | default dict).extraAtespaces | default list) -}}
{{- $out = append $out . -}}
{{- end -}}
{{- end -}}
{{- $out | uniq | toJson -}}
{{- end }}
