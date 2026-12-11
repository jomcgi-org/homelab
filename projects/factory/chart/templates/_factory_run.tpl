{{/*
Helpers for factory-run (HOME-928, HOME-929, projects/factory/run).
Every caller opt-in is gated on factoryRun.enabled and its own explicit flag
under factoryRun.callers so default-off renders identically to main and
gloves-off isolation (HOME-938) never auto-inherits through toolsFrom.
*/}}

{{- define "factory.factoryRunName" -}}factory-run{{- end }}

{{- define "factory.factoryRunImage" -}}
{{- $i := .Values.factoryRun.image -}}
{{- if $i.digest -}}{{ $i.repository }}@{{ $i.digest }}{{- else -}}{{ $i.repository }}:{{ $i.tag }}{{- end -}}
{{- end }}

{{- define "factory.factoryRunURL" -}}
http://{{ include "factory.factoryRunName" . }}.{{ .Values.broker.namespace }}.svc.{{ .Values.clusterDomain }}:8080/mcp
{{- end }}

{{- define "factory.factoryRunTools" -}}
["find_tools","run","call"]
{{- end }}

{{- define "factory.factoryRunServer" -}}
{{- dict
  "name" "factory-run"
  "url" (include "factory.factoryRunURL" .)
  "actorJwt" (dict "audiences" (list .Values.factoryRun.audience))
  "tools" (list "find_tools" "run" "call")
| toJson -}}
{{- end }}

{{- define "factory.factoryRunRemoteMCPServer" -}}
{{- $ := .root }}
---
# factory-run MCP server (HOME-928, HOME-929): fixed 3-tool surface backed by
# single-use code-runner gVisor fork children with the caller's MCP rights.
# The egress gateway injects an actor JWT for audience {{ $.Values.factoryRun.audience }}.
apiVersion: api.kagent.dev/v1alpha3
kind: RemoteMCPServer
metadata:
  name: factory-run
  namespace: {{ .namespace }}
  labels:
    {{- include "factory.labels" $ | nindent 4 }}
    kagent.dev/discovery: disabled
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  description: {{ .description | quote }}
  url: {{ include "factory.factoryRunURL" $ | quote }}
  protocol: STREAMABLE_HTTP
  actorJwt:
    audiences: [{{ $.Values.factoryRun.audience }}]
{{- end }}

{{- define "factory.factoryRunAgentTool" -}}
- mcp:
    server:
      kind: RemoteMCPServer
      name: factory-run
    tools: ["find_tools", "run", "call"]
{{- end }}

{{- define "factory.factoryRunCatalogEndpointNames" -}}
{{- $catalog := include "factory.factoryRunCatalog" .root | fromJson -}}
{{- $pol := index ($catalog.callers | default dict) .namespace | default dict -}}
{{- $names := list -}}
{{- range $ep := ($pol.endpoints | default list) -}}
{{- $names = append $names $ep.name -}}
{{- end -}}
{{- $names | toJson -}}
{{- end }}

{{- define "factory.factoryRunOrigin" -}}
{{- $u := urlParse . -}}
{{- printf "%s://%s" $u.scheme $u.host -}}
{{- end }}

{{- define "factory.factoryRunMCPEgressDestinations" -}}
{{- $directKeys := dict -}}
{{- range $m := (.direct | default list) -}}
{{- if $m.url -}}
{{- $origin := include "factory.factoryRunOrigin" $m.url -}}
{{- $key := printf "%s|%s" $origin (($m.actorJwt | default dict) | toJson) -}}
{{- $_ := set $directKeys $key true -}}
{{- end -}}
{{- end -}}
{{- $seen := dict -}}
{{- $dests := list -}}
{{- range $m := (.delegated | default list) -}}
{{- if $m.url -}}
{{- $origin := include "factory.factoryRunOrigin" $m.url -}}
{{- $key := printf "%s|%s" $origin (($m.actorJwt | default dict) | toJson) -}}
{{- if and (not (hasKey $directKeys $key)) (not (hasKey $seen $key)) -}}
{{- $_ := set $seen $key true -}}
{{- $entry := dict "origin" $origin -}}
{{- with $m.actorJwt -}}
{{- $_ := set $entry "actorJwt" . -}}
{{- end -}}
{{- $dests = append $dests $entry -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $dests | toJson -}}
{{- end }}

{{- define "factory.factoryRunMCPEgressPolicy" -}}
{{- $dests := include "factory.factoryRunMCPEgressDestinations" . | fromJsonArray -}}
{{- if $dests }}
---
# Egress origins for MCP servers moved behind factory-run (HOME-925, HOME-929):
# keeps the parent actor's Substrate EgressPolicy and actorJwt grants intact
# without exposing duplicate direct MCP tools to the model.
apiVersion: api.kagent.dev/v1alpha3
kind: EgressPolicy
metadata:
  name: factory-run-mcp
  namespace: {{ .namespace }}
  labels:
    {{- include "factory.labels" .root | nindent 4 }}
  annotations:
    argocd.argoproj.io/sync-wave: "2"
spec:
  destinations:
    {{- range $dest := $dests }}
    - origin: {{ $dest.origin | quote }}
      {{- with $dest.actorJwt }}
      authentication:
        header: Authorization
        prefix: "Bearer "
        actorJwt:
          {{- toYaml . | nindent 10 }}
      {{- end }}
    {{- end }}
{{- end }}
{{- end }}

{{- define "factory.factoryRunPrompt" -}}
{{- $fr := .root.Values.factoryRun -}}
{{- $hasEndpoints := true -}}
{{- if hasKey . "hasEndpoints" -}}
{{- $hasEndpoints = .hasEndpoints -}}
{{- else if .namespace -}}
{{- $names := include "factory.factoryRunCatalogEndpointNames" (dict "root" .root "namespace" .namespace) | fromJsonArray -}}
{{- $hasEndpoints = not (empty $names) -}}
{{- end -}}
{{- if $hasEndpoints -}}
{{- $p := printf "\n%s" (trimSuffix "\n" $fr.prompt) -}}
{{- if .playwright -}}
{{- $p = printf "%s\n%s" $p (trimSuffix "\n" $fr.browserPrompt) -}}
{{- end -}}
{{- $p -}}
{{- else -}}
{{- printf "\n%s" (trimSuffix "\n" $fr.workersAiPrompt) -}}
{{- end -}}
{{- end }}

{{- define "factory.factoryRunForDiscordServerAgent" -}}
{{- $ := .root -}}
{{- $c := $.Values.factoryRun.callers | default dict -}}
{{- if and $.Values.factoryRun.enabled (index ($c.discordServerAgents | default dict) .server) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForDiscordExplorer" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.discord.explorer.enabled ($c.discordExplorer | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForDiscordOperator" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.discord.operator.enabled ($c.discordOperator | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForCoder" -}}
{{- $ := .root -}}
{{- $c := $.Values.factoryRun.callers | default dict -}}
{{- $arms := index ($c.coderArms | default dict) .repo | default list -}}
{{- if and $.Values.factoryRun.enabled (or (has .repo ($c.coders | default list)) (has .arm $arms)) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForCoderBinding" -}}
{{- $ := .root -}}
{{- $c := $.Values.factoryRun.callers | default dict -}}
{{- $arms := index ($c.coderArms | default dict) .repo | default list -}}
{{- if and $.Values.factoryRun.enabled (or (has .repo ($c.coders | default list)) (not (empty $arms))) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForReviewer" -}}
{{- $ := .root -}}
{{- $c := $.Values.factoryRun.callers | default dict -}}
{{- if and $.Values.factoryRun.enabled $.Values.reviewer.enabled (has .repo ($c.reviewers | default list)) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForPlanner" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.planner.enabled ($c.planner | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForMemoryAudit" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.planner.enabled (hasKey (.Values.connector.plannerAgents | default dict) "memory-audit") ($c.memoryAudit | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForIntsecAudit" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.intsecAudit.enabled ($c.intsecAudit | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForIntsecTriage" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.intsecAudit.enabled .Values.intsecTriage.enabled ($c.intsecTriage | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForFable" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.fable.enabled ($c.fable | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunForArbiter" -}}
{{- $c := .Values.factoryRun.callers | default dict -}}
{{- if and .Values.factoryRun.enabled .Values.arbiter.enabled ($c.arbiter | default false) -}}true{{- end -}}
{{- end }}

{{- define "factory.factoryRunStaticTools" -}}
{{- $out := list -}}
{{- range . -}}
{{- $out = append $out (dict "name" .) -}}
{{- end -}}
{{- toJson $out -}}
{{- end }}

{{/*
Builds and validates the complete caller catalog for factory-run (catalog.yaml).
Enforces all REVIEW.md caller isolation rules:
- Legacy bosun (discord.agent.namespace) is never admitted (HOME-162 rule 3).
- Gloves-off agent (discord-unsafe) never receives requests / bosun-requests
  or discord-memory (HOME-938).
- Reviewers never receive memory, ci_log, or (under repositoryReads) factory-db.
- Zero-internal-MCP callers (discord-explorer, bosun-operator, intsec, fable,
  arbiter) always have endpoints: [] and workers_ai: true.
*/}}
{{- define "factory.factoryRunCatalog" -}}
{{- $fr := .Values.factoryRun -}}
{{- $c := $fr.callers | default dict -}}
{{- $d := .Values.discord -}}
{{- $o := .Values.observe | default dict -}}
{{- $callers := dict -}}
{{- $zeroMCPAtespaces := list -}}
{{- $reviewerAtespaces := dict -}}

{{- /* Validate discordServerAgents opt-ins. */ -}}
{{- range $server, $on := ($c.discordServerAgents | default dict) -}}
{{- if $on -}}
{{- $a := index $d.serverAgents $server -}}
{{- if not (and $a $a.enabled) -}}
{{- fail (printf "factoryRun.callers.discordServerAgents.%s requires an enabled discord.serverAgents.%s" $server $server) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* Validate standalone boolean caller opt-ins. */ -}}
{{- if and ($c.discordExplorer | default false) (not $d.explorer.enabled) -}}
{{- fail "factoryRun.callers.discordExplorer requires discord.explorer.enabled" -}}
{{- end -}}
{{- if and ($c.discordOperator | default false) (not $d.operator.enabled) -}}
{{- fail "factoryRun.callers.discordOperator requires discord.operator.enabled" -}}
{{- end -}}
{{- if and ($c.planner | default false) (not .Values.planner.enabled) -}}
{{- fail "factoryRun.callers.planner requires planner.enabled" -}}
{{- end -}}
{{- if and ($c.memoryAudit | default false) (not (and .Values.planner.enabled (hasKey (.Values.connector.plannerAgents | default dict) "memory-audit"))) -}}
{{- fail "factoryRun.callers.memoryAudit requires planner.enabled and connector.plannerAgents.memory-audit" -}}
{{- end -}}
{{- if and ($c.intsecAudit | default false) (not .Values.intsecAudit.enabled) -}}
{{- fail "factoryRun.callers.intsecAudit requires intsecAudit.enabled" -}}
{{- end -}}
{{- if and ($c.intsecTriage | default false) (not (and .Values.intsecAudit.enabled .Values.intsecTriage.enabled)) -}}
{{- fail "factoryRun.callers.intsecTriage requires intsecAudit.enabled and intsecTriage.enabled" -}}
{{- end -}}
{{- if and ($c.fable | default false) (not .Values.fable.enabled) -}}
{{- fail "factoryRun.callers.fable requires fable.enabled" -}}
{{- end -}}
{{- if and ($c.arbiter | default false) (not .Values.arbiter.enabled) -}}
{{- fail "factoryRun.callers.arbiter requires arbiter.enabled" -}}
{{- end -}}

{{- /* Validate repository caller opt-ins. */ -}}
{{- $repoByName := dict -}}
{{- range $r := .Values.repositories -}}
{{- $_ := set $repoByName $r.name $r -}}
{{- end -}}
{{- range $repo := ($c.coders | default list) -}}
{{- if not (hasKey $repoByName $repo) -}}
{{- fail (printf "factoryRun.callers.coders names unknown repository %q" $repo) -}}
{{- end -}}
{{- end -}}
{{- range $repo, $armList := ($c.coderArms | default dict) -}}
{{- if not (hasKey $repoByName $repo) -}}
{{- fail (printf "factoryRun.callers.coderArms names unknown repository %q" $repo) -}}
{{- end -}}
{{- $validArms := list "control" -}}
{{- with (index ($.Values.connector.bindings | default dict) $repo) -}}
{{- if .arms -}}
{{- $validArms = list -}}
{{- range .arms -}}{{- $validArms = append $validArms .name -}}{{- end -}}
{{- end -}}
{{- end -}}
{{- range $arm := $armList -}}
{{- if not (has $arm $validArms) -}}
{{- fail (printf "factoryRun.callers.coderArms.%s names unknown arm %q (valid: %s)" $repo $arm (join ", " $validArms)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $repo := ($c.reviewers | default list) -}}
{{- if not $.Values.reviewer.enabled -}}
{{- fail "factoryRun.callers.reviewers requires reviewer.enabled" -}}
{{- end -}}
{{- if not (hasKey $repoByName $repo) -}}
{{- fail (printf "factoryRun.callers.reviewers names unknown repository %q" $repo) -}}
{{- end -}}
{{- end -}}

{{- /* 1. Discord server agents (explicit per-server opt-in; never auto-inherited via toolsFrom). */ -}}
{{- range $server := keys $d.serverAgents | sortAlpha -}}
{{- $a := index $d.serverAgents $server -}}
{{- if and $a.enabled (include "factory.factoryRunForDiscordServerAgent" (dict "root" $ "server" $server)) -}}
{{- $ns := $a.namespace | default (printf "discord-%s" $a.guild) -}}
{{- $u := $d.unsafe | default dict -}}
{{- $gloves := eq $server ($u.agent | default "") -}}
{{- $src := $a -}}
{{- with $a.toolsFrom -}}{{- $src = index $d.serverAgents . | default dict -}}{{- end -}}
{{- $tooled := or $a.route (not (empty $a.toolsFrom)) -}}
{{- $endpoints := list -}}
{{- range $m := ($src.mcpServers | default list) -}}
{{- if not (and $gloves (or (eq $m.name "requests") (contains "bosun-requests" ($m.url | default "")))) -}}
{{- $auth := ternary "forward_bearer" "none" (not (empty $m.actorJwt)) -}}
{{- $endpoints = append $endpoints (dict
  "name" $m.name
  "url" $m.url
  "tools_allowlist" $m.tools
  "auth" $auth
  "tools" (include "factory.factoryRunStaticTools" $m.tools | fromJsonArray)
) -}}
{{- end -}}
{{- end -}}
{{- $guildRecall := and ($a.hindsightRecall | default false) (eq $server "homelab") $a.route (eq $a.servers "own") (eq $ns "discord-1501965852042330302") (eq $a.guild "1501965852042330302") -}}
{{- if and $guildRecall (not $fr.excludeStaticSecretEndpoints) -}}
{{- $endpoints = append $endpoints (dict
  "name" "discord-memory"
  "url" (printf "http://hindsight-api.hindsight-discord.svc.%s:8888/mcp/" $.Values.clusterDomain)
  "tools_allowlist" (list "recall")
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" (list "recall") | fromJsonArray)
) -}}
{{- end -}}
{{- if and $d.github.enabled $d.bridge.enabled $tooled (not $fr.excludeStaticSecretEndpoints) -}}
{{- $endpoints = append $endpoints (dict
  "name" "github"
  "url" (printf "http://github-mcp.%s.svc.%s:8082/readonly" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $d.github.tools
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" $d.github.tools | fromJsonArray)
) -}}
{{- end -}}
{{- if and ($d.browser | default dict).enabled $d.bridge.enabled $tooled -}}
{{- $endpoints = append $endpoints (dict
  "name" "playwright"
  "url" (printf "http://browser-mcp.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $d.browser.tools
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" $d.browser.tools | fromJsonArray)
) -}}
{{- end -}}
{{- if and $o.enabled $d.bridge.enabled $tooled -}}
{{- $obsTools := concat $o.tools (ternary (list "traces" "trace") (list) $o.traces.enabled) | uniq -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $obsTools
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $obsTools | fromJsonArray)
) -}}
{{- end -}}
{{- if and ($d.requests | default dict).enabled $d.bridge.enabled $a.route (not $gloves) -}}
{{- $reqTools := list "create_request" "request_status" -}}
{{- if $d.requests.decisions -}}
{{- $reqTools = concat $reqTools (list "set_priority" "pin_rank" "defer_issue" "cancel_issue" "add_note" "decision_status") -}}
{{- end -}}
{{- $endpoints = append $endpoints (dict
  "name" "requests"
  "url" (printf "http://bosun-requests.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $reqTools
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $reqTools | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $ns (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}
{{- end -}}

{{- /* 2. Repository coders and reviewers. */ -}}
{{- range $r := .Values.repositories -}}
{{- $observed := and $o.enabled $d.bridge.enabled -}}
{{- $repoReads := index ($o.repositoryReads | default dict) ($r.name | default "") -}}
{{- if include "factory.factoryRunForCoderBinding" (dict "root" $ "repo" $r.name) -}}
{{- $endpoints := list -}}
{{- if and $r.memory (not $fr.excludeStaticSecretEndpoints) -}}
{{- $endpoints = append $endpoints (dict
  "name" "memory"
  "url" $r.memory.url
  "tools_allowlist" (list "recall")
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" (list "recall") | fromJsonArray)
) -}}
{{- end -}}
{{- range $m := ($r.mcpServers | default list) -}}
{{- if or (not (hasKey $m "enabled")) $m.enabled -}}
{{- $murl := $m.url -}}
{{- if eq $m.name "tracker" -}}
{{- $murl = printf "http://%s-api.%s.svc.%s:3000/mcp/reader" (include "factory.itsaplanName" $) $.Values.itsaplan.namespace $.Values.clusterDomain -}}
{{- end -}}
{{- $endpoints = append $endpoints (dict
  "name" $m.name
  "url" $murl
  "tools_allowlist" $m.tools
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" $m.tools | fromJsonArray)
) -}}
{{- end -}}
{{- end -}}
{{- $reads := list -}}
{{- if and $observed $repoReads -}}
{{- $reads = list "metrics" "alerts" "rollout_status" "k8s_get" "logs" -}}
{{- end -}}
{{- if and $observed $r.ciLog ($o.buildbuddy | default dict).enabled (or $repoReads (include "factory.discordToolAtespaces" $ | fromJsonArray)) -}}
{{- $reads = append $reads "ci_log" -}}
{{- end -}}
{{- if and $reads $repoReads -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/repository/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $reads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $reads | fromJsonArray)
) -}}
{{- else if $reads -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $reads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $reads | fromJsonArray)
) -}}
{{- end -}}
{{- if and (not $repoReads) (include "factory.factorySQLOn" $) -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $r.namespace (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}

{{- if include "factory.factoryRunForReviewer" (dict "root" $ "repo" $r.name) -}}
{{- $revNs := include "factory.reviewerNamespace" (dict "root" $ "binding" $r) -}}
{{- $_ := set $reviewerAtespaces $revNs (dict "repo" $r.name "repoReads" (not (empty $repoReads))) -}}
{{- $endpoints := list -}}
{{- if and $observed $repoReads -}}
{{- $revReads := list "metrics" "alerts" "rollout_status" "k8s_get" "logs" -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/repository/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" $revReads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $revReads | fromJsonArray)
) -}}
{{- else if include "factory.factorySQLOn" $ -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $d.bridge.namespace $.Values.clusterDomain)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $revNs (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}
{{- end -}}

{{- /* 3. Planner and memory-audit. */ -}}
{{- if include "factory.factoryRunForPlanner" . -}}
{{- $planNs := include "factory.plannerNamespace" . -}}
{{- $endpoints := list -}}
{{- if include "factory.factorySQLOn" . -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://factory-observe.%s.svc.%s:8080/mcp" $d.bridge.namespace .Values.clusterDomain)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $planNs (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}

{{- if include "factory.factoryRunForMemoryAudit" . -}}
{{- $pr := include "factory.plannerRepository" . | fromJson -}}
{{- $endpoints := list -}}
{{- if and $pr.memory (not $fr.excludeStaticSecretEndpoints) -}}
{{- $endpoints = append $endpoints (dict
  "name" "audit"
  "url" $pr.memory.url
  "tools_allowlist" (list "list_memories" "invalidate_memory")
  "auth" "none"
  "tools" (include "factory.factoryRunStaticTools" (list "list_memories" "invalidate_memory") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers "factory-memory-audit" (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}

{{- /* 4. Zero-internal-MCP callers: endpoints: [], workers_ai: true. */ -}}
{{- if include "factory.factoryRunForDiscordExplorer" . -}}
{{- $_ := set $callers $d.explorer.namespace (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces $d.explorer.namespace -}}
{{- end -}}
{{- if include "factory.factoryRunForDiscordOperator" . -}}
{{- $_ := set $callers $d.operator.namespace (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces $d.operator.namespace -}}
{{- end -}}
{{- if or (include "factory.factoryRunForIntsecAudit" .) (include "factory.factoryRunForIntsecTriage" .) -}}
{{- $_ := set $callers .Values.intsecAudit.namespace (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces .Values.intsecAudit.namespace -}}
{{- end -}}
{{- if include "factory.factoryRunForFable" . -}}
{{- $fNs := include "factory.fableNamespace" . -}}
{{- $_ := set $callers $fNs (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces $fNs -}}
{{- end -}}
{{- if include "factory.factoryRunForArbiter" . -}}
{{- $aNs := include "factory.arbiterNamespace" . -}}
{{- $_ := set $callers $aNs (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces $aNs -}}
{{- end -}}

{{- /* Apply optional per-atespace catalog overrides for admitted callers only. */ -}}
{{- range $ns, $override := ($fr.catalog | default dict) -}}
{{- if not (hasKey $callers $ns) -}}
{{- fail (printf "factoryRun.catalog.%s names an atespace not opted in under factoryRun.callers" $ns) -}}
{{- end -}}
{{- $_ := set $callers $ns (deepCopy $override) -}}
{{- end -}}

{{- /* Enforce REVIEW.md security boundaries on the final catalog. */ -}}
{{- if hasKey $callers $d.agent.namespace -}}
{{- fail (printf "factoryRun must not admit legacy bosun atespace %s (HOME-162 rule 3)" $d.agent.namespace) -}}
{{- end -}}
{{- range $glove := include "factory.discordGlovesAtespaces" . | fromJsonArray -}}
{{- if hasKey $callers $glove -}}
{{- range $ep := (index $callers $glove).endpoints | default list -}}
{{- if or (eq $ep.name "requests") (eq $ep.name "discord-memory") (contains "bosun-requests" ($ep.url | default "")) -}}
{{- fail (printf "factoryRun catalog for gloves-off atespace %s must not include %s (HOME-938)" $glove $ep.name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $revNs, $meta := $reviewerAtespaces -}}
{{- range $ep := (index $callers $revNs).endpoints | default list -}}
{{- if eq $ep.name "memory" -}}
{{- fail (printf "factoryRun catalog for reviewer atespace %s must not include memory (HOME-130)" $revNs) -}}
{{- end -}}
{{- if has "ci_log" ($ep.tools_allowlist | default list) -}}
{{- fail (printf "factoryRun catalog for reviewer atespace %s must not include ci_log (REVIEW.md)" $revNs) -}}
{{- end -}}
{{- if and $meta.repoReads (or (eq $ep.name "factory-db") (has "factory_sql" ($ep.tools_allowlist | default list)) (has "factory_schema" ($ep.tools_allowlist | default list))) -}}
{{- fail (printf "factoryRun catalog for reviewer atespace %s under repositoryReads must not include factory-db/SQL (REVIEW.md)" $revNs) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $zNs := $zeroMCPAtespaces -}}
{{- if not (empty ((index $callers $zNs).endpoints | default list)) -}}
{{- fail (printf "factoryRun catalog for zero-MCP atespace %s must keep endpoints empty" $zNs) -}}
{{- end -}}
{{- end -}}

{{- dict "callers" $callers | toJson -}}
{{- end }}
