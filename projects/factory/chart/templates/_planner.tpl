{{- define "factory.toolGuidanceEnabled" -}}
{{- if and .Values.planner.enabled .Values.reviewer.enabled .Values.observe.enabled .Values.discord.bridge.enabled (index (.Values.observe.repositoryReads | default dict) "homelab") (hasKey (.Values.connector.plannerAgents | default dict) "tool-guidance") -}}true{{- end -}}
{{- end -}}
{{/* Keep the audit cron inside the chart version that supplies its Agent. */}}
{{- define "factory.plannerSchedules" -}}
{{- $jobs := .Values.connector.plannerSchedules | default list -}}
{{- if hasKey (.Values.connector.plannerAgents | default dict) "memory-audit" -}}
{{- $jobs = concat $jobs (.Files.Get "files/memory-audit.yaml" | fromYamlArray) -}}
{{- end -}}
{{- if include "factory.toolGuidanceEnabled" . -}}
{{- $jobs = concat $jobs (.Files.Get "files/tool-guidance.yaml" | fromYamlArray) -}}
{{- end -}}
{{- toJson $jobs -}}
{{- end -}}
{{/*
Helpers for the scheduled planner (HOME-40). Nothing renders unless
planner.enabled; see values.yaml "planner".
*/}}

{{/* The itsaplan agent whose runs the connector claims for planning. */}}
{{- define "factory.plannerAgentKey" -}}homelab-planner{{- end }}

{{/* The prefix of each itsaplan schedule's name and prompt. */}}
{{- define "factory.plannerSchedulePrefix" -}}planner-{{- end }}
{{- define "factory.plannerPromptPrefix" -}}factory-planner-schedule:{{- end }}

{{/* The repositories entry the planner reads, as JSON; fails when it is missing. */}}
{{- define "factory.plannerRepository" -}}
{{- $found := dict -}}
{{- range .Values.repositories -}}
{{- if eq .name $.Values.planner.repository -}}{{- $found = . -}}{{- end -}}
{{- end -}}
{{- if not $found -}}
{{- fail (printf "planner.repository %q names no repository in repositories" .Values.planner.repository) -}}
{{- end -}}
{{- toJson $found -}}
{{- end }}

{{/* The planner Agent's own namespace. */}}
{{- define "factory.plannerNamespace" -}}
{{- $r := include "factory.plannerRepository" . | fromJson -}}
{{- .Values.planner.namespace | default (printf "%s-planner" $r.namespace) -}}
{{- end }}

{{/* The kagent Agent's name, as factory.bindingResources derives it. */}}
{{- define "factory.plannerAgentName" -}}
{{- $r := include "factory.plannerRepository" . | fromJson -}}
{{- include "factory.bindingAgentName" (dict "name" $r.name "agent" "planner") -}}
{{- end }}

{{- define "factory.effectivePlannerSchedules" -}}
{{- $jobs := list -}}
{{- $health := dict -}}
{{- $retrospective := false -}}
{{- range include "factory.plannerSchedules" . | fromJsonArray -}}
{{- $job := deepCopy . -}}
{{- if eq .name "delivery-retrospective" -}}
{{- if $.Values.connector.notify.enabled -}}
{{- $retrospective = true -}}
{{- $job = mergeOverwrite $job ($.Files.Get "files/delivery-retrospective.yaml" | fromYaml) -}}
{{- else -}}
{{- $_ := unset $job "cron" -}}
{{- $_ := unset $job "prompt" -}}
{{- end -}}
{{- end -}}
{{- if eq .name "delivery-health" -}}{{- $health = $job -}}{{- end -}}
{{- $jobs = append $jobs $job -}}
{{- end -}}
{{- /* Transfer the standard midnight slot only when both jobs are configured. */ -}}
{{- if and $retrospective (eq ($health.cron | default "") "35 0,2,6,8,10,12,14,16,18,20,22 * * *") -}}
{{- $_ := set $health "cron" (trimPrefix "35 0," $health.cron | printf "35 %s") -}}
{{- end -}}
{{- toJson $jobs -}}
{{- end -}}

{{/*
The jobs that get an itsaplan cron schedule, as a JSON list of {name, cron,
prompt}. An entry needs both cron and prompt, or neither (it never runs). The
prompt names the job for the connector and is never sent to a model.
*/}}
{{- define "factory.plannerBootstrapSchedules" -}}
{{- $out := list -}}
{{- if .Values.planner.enabled -}}
{{- range include "factory.effectivePlannerSchedules" . | fromJsonArray -}}
{{- if and .cron .prompt -}}
{{- $out = append $out (dict "name" (printf "%s%s" (include "factory.plannerSchedulePrefix" $) .name) "cron" .cron "prompt" (printf "%s%s" (include "factory.plannerPromptPrefix" $) .name)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end }}
