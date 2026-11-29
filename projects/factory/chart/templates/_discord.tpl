{{- /*
factory.discordToolAtespaces: the atespaces whose actors the shared Discord
tool servers admit (artifacts, notes, history, GitHub), as a JSON list.
bosun-requests admits routed agents only: a request becomes a factory issue,
and its reply post carries no gloves-off footer. They are the enabled routed discord.serverAgents and the gloves-off
agent that takes a routed agent's tools with toolsFrom (HOME-938, Joe
2026-11-29). include returns a string, so callers use fromJsonArray.
*/}}
{{- define "factory.discordToolAtespaces" -}}
{{- $d := .Values.discord -}}
{{- $out := list -}}
{{- range $key := keys $d.serverAgents | sortAlpha -}}
{{- $a := index $d.serverAgents $key -}}
{{- if and $a.enabled (or $a.route $a.toolsFrom) -}}
{{- $out = append $out ($a.namespace | default (printf "discord-%s" $a.guild)) -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{- /*
factory.discordGlovesAtespaces: the gloves-off agent's atespace when that
agent (discord.unsafe.agent) is enabled, as a JSON list. bosun-artifacts
keeps its notes in their own folder (discord/notes, GlovesOff), so they
never reach the normal agent.
*/}}
{{- define "factory.discordGlovesAtespaces" -}}
{{- $d := .Values.discord -}}
{{- $out := list -}}
{{- $a := index $d.serverAgents (($d.unsafe | default dict).agent | default "") | default dict -}}
{{- if $a.enabled -}}
{{- $out = append $out ($a.namespace | default (printf "discord-%s" $a.guild)) -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}
