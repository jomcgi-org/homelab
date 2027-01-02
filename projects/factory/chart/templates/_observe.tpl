{{/* The proxy and factory-observe must admit the same callers on each path. */}}
{{- define "factory.observeAtespaces" -}}
{{- $o := .Values.observe }}
{{- $atespaces := $o.toolAtespaces | default list }}
{{- $gloves := $o.glovesAtespaces | default list }}
{{- /* The factory's coder, reviewer and planner agents get only factory_sql (HOME-1163). */}}
{{- $factoryAgents := include "factory.factoryAgentAtespaces" . | fromJsonArray }}
{{- /* They are admitted only with that limit, never through ACTOR_JWT_ATESPACES. */}}
{{- range $a := $factoryAgents }}
{{- if or (has $a $atespaces) (has $a $gloves) }}
{{- fail (printf "factory agent atespace %s is also a Discord agent's: each atespace has one factory_sql login" $a) }}
{{- end }}
{{- end }}
{{- $ciLog := list }}
{{- $repoCI := list }}
{{- $readers := list }}
{{- range $r := .Values.repositories }}
{{- $reads := index ($o.repositoryReads | default dict) ($r.name | default "") }}
{{- if $reads }}
{{- $readers = append $readers $r.namespace }}
{{- if $.Values.v2.enabled }}
{{- $readers = append $readers (include "factory.reviewerNamespace" (dict "root" $ "binding" $r)) }}
{{- end }}
{{- end }}
{{- if and ($o.buildbuddy | default dict).enabled $r.ciLog }}
{{- if has $r.namespace $atespaces }}
{{- fail (printf "repositories %s: a ciLog namespace must not be a Discord tool atespace" $r.name) }}
{{- end }}
{{- if $reads }}
{{- $repoCI = append $repoCI $r.namespace }}
{{- else }}
{{- $ciLog = append $ciLog $r.namespace }}
{{- end }}
{{- end }}
{{- end }}
{{- dict "discord" $atespaces "gloves" $gloves "factory" $factoryAgents
    "readers" $readers "repoCI" $repoCI "ciLog" ($ciLog | uniq | sortAlpha) | toJson -}}
{{- end }}
