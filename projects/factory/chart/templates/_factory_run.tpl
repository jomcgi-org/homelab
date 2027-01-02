{{/*
Helpers for factory-run (HOME-928, HOME-929, projects/factory/run).
Every caller opt-in is gated on factoryRun.enabled and its own explicit flag
under factoryRun.callers so gloves-off isolation (HOME-938) never auto-inherits.
*/}}

{{- define "factory.factoryRunName" -}}factory-run{{- end }}

{{- define "factory.runObserveService" -}}
{{- ternary "factory-mcp-proxy" "factory-observe" .Values.mcpProxy.routeFactoryRun -}}
{{- end }}

{{- define "factory.runObserveHost" -}}
{{- printf "%s.%s.svc.%s" (include "factory.runObserveService" .) .Values.observe.namespace .Values.clusterDomain -}}
{{- end }}

{{- define "factory.factoryRunImage" -}}
{{- $i := .Values.factoryRun.image -}}
{{- if $i.digest -}}{{ $i.repository }}@{{ $i.digest }}{{- else -}}{{ $i.repository }}:{{ $i.tag }}{{- end -}}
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
- Legacy bosun (factory-discord-agent) is never admitted (HOME-162 rule 3).
- Gloves-off agent (discord-unsafe) never receives requests / bosun-requests
  or discord-memory (HOME-938).
- Reviewers never receive memory, ci_log, or (under repositoryReads) factory-db.
- Zero-internal-MCP callers always have endpoints: [] and workers_ai: true.
callerFlavors are resolved into plain caller endpoints before these checks, so
every rule covers flavour endpoints too.
*/}}
{{- define "factory.factoryRunCatalog" -}}
{{- $fr := .Values.factoryRun -}}
{{- $c := $fr.callers | default dict -}}
{{- $o := .Values.observe | default dict -}}
{{- $observeHost := printf "factory-observe.%s.svc.%s" $o.namespace .Values.clusterDomain -}}
{{- $callers := dict -}}
{{- $zeroMCPAtespaces := list -}}
{{- $reviewerAtespaces := dict -}}

{{- $repoByName := dict -}}
{{- range $r := .Values.repositories -}}
{{- $_ := set $repoByName $r.name $r -}}
{{- end -}}

{{- range $repo := ($c.coders | default list) -}}
{{- if not (hasKey $repoByName $repo) -}}
{{- fail (printf "factoryRun.callers.coders names unknown repository %q" $repo) -}}
{{- end -}}
{{- end -}}
{{- range $repo := ($c.reviewers | default list) -}}
{{- if not (hasKey $repoByName $repo) -}}
{{- fail (printf "factoryRun.callers.reviewers names unknown repository %q" $repo) -}}
{{- end -}}
{{- end -}}

{{- /* 1. Repository coders and reviewers. */ -}}
{{- range $r := .Values.repositories -}}
{{- $observed := $o.enabled | default false -}}
{{- $repoReads := index ($o.repositoryReads | default dict) ($r.name | default "") -}}
{{- if has $r.name ($c.coders | default list) -}}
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
{{- $reads := list -}}
{{- if and $observed $repoReads -}}
{{- $reads = list "metrics" "alerts" "rollout_status" "k8s_get" "logs" -}}
{{- end -}}
{{- if and $observed $r.ciLog ($o.buildbuddy | default dict).enabled -}}
{{- $reads = append $reads "ci_log" -}}
{{- end -}}
{{- if and $reads $repoReads -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://%s:8080/repository/mcp" $observeHost)
  "tools_allowlist" $reads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $reads | fromJsonArray)
) -}}
{{- else if $reads -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://%s:8080/mcp" $observeHost)
  "tools_allowlist" $reads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $reads | fromJsonArray)
) -}}
{{- end -}}
{{- if and (not $repoReads) (include "factory.factorySQLOn" $) -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://%s:8080/mcp" $observeHost)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $r.namespace (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}

{{- /* Record every reviewer atespace: callerFlavors can admit one that callers.reviewers omits. */ -}}
{{- $revNs := include "factory.reviewerNamespace" (dict "root" $ "binding" $r) -}}
{{- $_ := set $reviewerAtespaces $revNs (dict "repo" $r.name "repoReads" (not (empty $repoReads))) -}}
{{- if has $r.name ($c.reviewers | default list) -}}
{{- $endpoints := list -}}
{{- if and $observed $repoReads -}}
{{- $revReads := list "metrics" "alerts" "rollout_status" "k8s_get" "logs" -}}
{{- $endpoints = append $endpoints (dict
  "name" "observe"
  "url" (printf "http://%s:8080/repository/mcp" $observeHost)
  "tools_allowlist" $revReads
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" $revReads | fromJsonArray)
) -}}
{{- else if include "factory.factorySQLOn" $ -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://%s:8080/mcp" $observeHost)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $revNs (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}
{{- end -}}

{{- /* 2. Planner atespace (factory_sql when observe is on). */ -}}
{{- if ($c.planner | default false) -}}
{{- $planNs := $c.plannerNamespace | default "factory-r-homelab-planner" -}}
{{- $endpoints := list -}}
{{- if include "factory.factorySQLOn" . -}}
{{- $endpoints = append $endpoints (dict
  "name" "factory-db"
  "url" (printf "http://%s:8080/mcp" $observeHost)
  "tools_allowlist" (list "factory_schema" "factory_sql")
  "auth" "forward_bearer"
  "tools" (include "factory.factoryRunStaticTools" (list "factory_schema" "factory_sql") | fromJsonArray)
) -}}
{{- end -}}
{{- $_ := set $callers $planNs (dict "workers_ai" true "endpoints" $endpoints) -}}
{{- end -}}

{{- /* 3. Zero-internal-MCP callers: endpoints: [], workers_ai: true. */ -}}
{{- range $zNs := ($c.zeroMCPAtespaces | default list) -}}
{{- $_ := set $callers $zNs (dict "workers_ai" true "endpoints" (list)) -}}
{{- $zeroMCPAtespaces = append $zeroMCPAtespaces $zNs -}}
{{- end -}}

{{- /* 4. Explicit caller overrides (e.g. Bosun server atespaces). */ -}}
{{- range $ns, $override := ($fr.catalog | default dict) -}}
{{- $_ := set $callers $ns (deepCopy $override) -}}
{{- end -}}

{{- /* 5. Named tool flavours: resolved here, flavour endpoints first. */ -}}
{{- $flavors := $fr.flavors | default dict -}}
{{- range $ns, $names := ($fr.callerFlavors | default dict) -}}
{{- if $names -}}
{{- $caller := index $callers $ns | default dict -}}
{{- $workersAI := $caller.workers_ai | default false -}}
{{- $endpoints := list -}}
{{- range $name := $names -}}
{{- if not (hasKey $flavors $name) -}}
{{- fail (printf "factoryRun.callerFlavors.%s names unknown flavor %q" $ns $name) -}}
{{- end -}}
{{- $flavor := index $flavors $name | default dict -}}
{{- $workersAI = or $workersAI ($flavor.workers_ai | default false) -}}
{{- range $ep := ($flavor.endpoints | default list) -}}
{{- if empty $ep.tools_allowlist -}}
{{- fail (printf "factoryRun.flavors.%s endpoint %q needs a tools_allowlist" $name ($ep.name | default "")) -}}
{{- end -}}
{{- $resolved := deepCopy $ep -}}
{{- if empty $ep.tools -}}
{{- $_ := set $resolved "tools" (include "factory.factoryRunStaticTools" $ep.tools_allowlist | fromJsonArray) -}}
{{- end -}}
{{- $endpoints = append $endpoints $resolved -}}
{{- end -}}
{{- end -}}
{{- $endpoints = concat $endpoints ($caller.endpoints | default list) -}}
{{- $seenNames := dict -}}
{{- $seenTools := dict -}}
{{- range $ep := $endpoints -}}
{{- if hasKey $seenNames $ep.name -}}
{{- fail (printf "factoryRun caller %s has duplicate endpoint name %q" $ns $ep.name) -}}
{{- end -}}
{{- $_ := set $seenNames $ep.name true -}}
{{- range $tool := ($ep.tools_allowlist | default list | uniq) -}}
{{- if hasKey $seenTools $tool -}}
{{- fail (printf "factoryRun caller %s has duplicate tool name %q" $ns $tool) -}}
{{- end -}}
{{- $_ := set $seenTools $tool true -}}
{{- end -}}
{{- end -}}
{{- $_ := set $callers $ns (merge (dict "workers_ai" $workersAI "endpoints" $endpoints) $caller) -}}
{{- end -}}
{{- end -}}

{{- /* Apply the cutover after resolving catalog overrides and flavours too.
Match the whole origin, so an observe URL in another endpoint's path stays intact. */ -}}
{{- if .Values.mcpProxy.routeFactoryRun -}}
{{- $direct := printf "http://%s:8080/" $observeHost -}}
{{- $proxy := printf "http://%s:8080/" (include "factory.runObserveHost" .) -}}
{{- range $caller := $callers -}}
{{- range $ep := $caller.endpoints | default list -}}
{{- if hasPrefix $direct ($ep.url | default "") -}}
{{- $_ := set $ep "url" (printf "%s%s" $proxy (trimPrefix $direct $ep.url)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /* Enforce REVIEW.md security boundaries on the final catalog. */ -}}
{{- if hasKey $callers "factory-discord-agent" -}}
{{- fail "factoryRun must not admit legacy bosun atespace factory-discord-agent (HOME-162 rule 3)" -}}
{{- end -}}
{{- range $glove := ($o.glovesAtespaces | default (list "discord-unsafe")) -}}
{{- if hasKey $callers $glove -}}
{{- range $ep := (index $callers $glove).endpoints | default list -}}
{{- if or (eq $ep.name "requests") (eq $ep.name "discord-memory") (contains "bosun-requests" ($ep.url | default "")) (contains "hindsight-api.hindsight-discord." ($ep.url | default "")) -}}
{{- fail (printf "factoryRun catalog for gloves-off atespace %s must not include %s (HOME-938)" $glove $ep.name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- range $revNs, $meta := $reviewerAtespaces -}}
{{- range $ep := (index $callers $revNs | default dict).endpoints | default list -}}
{{- if or (eq $ep.name "memory") (contains "hindsight-api." ($ep.url | default "")) -}}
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
