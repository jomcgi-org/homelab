{{- define "factory.reviewAgentBinding" -}}
{{- $ := .root }}
{{- $r := .repository }}
{{- $binding := deepCopy $r }}
{{- $_ := unset $binding "toolchain" }}
{{- $_ := unset $binding "codexCodeMode" }}
{{- $_ := unset $binding "harnessImage" }}
{{- /* Replace the coding credential with the review namespace credential below. */}}
{{- $_ := unset $binding "memory" }}
{{- $_ := unset $binding "mcpServers" }}
{{- $_ := unset $binding "pool" }}
{{- $_ := set $binding "namespace" (include "factory.reviewerNamespace" (dict "root" $ "binding" $r)) }}
{{- $_ := set $binding "agent" "reviewer" }}
{{- /* invariant: FACT-13 */}}
{{- /* Only the review Harness takes a workload image (HOME-530). */}}
{{- $_ := set $binding "workloadImage" $.Values.reviewer.harnessImage }}
{{- if and $r.memory (eq $r.namespace "factory-r-homelab") (eq $binding.namespace "factory-r-homelab-review") (has "retain" $r.memory.tools) }}
{{- $_ := set $binding "memory" (dict "url" $r.memory.url "secret" "hindsight-reviewer" "tools" $r.memory.tools) }}
{{- end }}
{{- toJson $binding }}
{{- end }}

{{/* Reviewer identities and endpoints are derived from the same values everywhere. */}}
{{- define "factory.reviewerName" -}}factory-reviewer{{- end }}

{{- define "factory.reviewerSelector" -}}
app.kubernetes.io/name: factory-reviewer
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "factory.reviewerSubject" -}}
system:serviceaccount:{{ .Values.broker.namespace }}:{{ include "factory.reviewerName" . }}
{{- end }}

{{/* "true" when the goal audit uses the Garage bucket (HOME-1164). */}}
{{- define "factory.reviewerGoalBucket" -}}
{{- $s := .Values.reviewer.goalAudit.storage -}}
{{- if not (has $s (list "local" "mirror" "bucket")) -}}
{{- fail "reviewer.goalAudit.storage must be local, mirror or bucket" -}}
{{- end -}}
{{- if ne $s "local" }}true{{ end -}}
{{- end }}

{{/* Fixed: garage-init's expiry (garage_init.py LIFECYCLE) names it. */}}
{{- define "factory.reviewerGoalBucketName" -}}factory-reviewer-goal-audit{{- end }}

{{- define "factory.reviewerGoalSecret" -}}{{ include "factory.reviewerName" . }}-goal-audit-s3{{- end }}

{{- define "factory.reviewerImage" -}}
{{- $i := .Values.reviewer.image -}}
{{- if $i.digest -}}{{ $i.repository }}@{{ $i.digest }}{{- else -}}{{ $i.repository }}:{{ $i.tag }}{{- end -}}
{{- end }}

{{/* Each App writes github-git, so reviews need a separate namespace/atespace. */}}
{{- define "factory.reviewerNamespace" -}}
{{- $b := index (.root.Values.reviewer.bindings | default dict) .binding.name | default dict -}}
{{- $b.namespace | default (printf "%s-review" .binding.namespace) -}}
{{- end }}

{{- define "factory.reviewerConfig" -}}
{{- $c := .Values.reviewer }}
{{- $claude := eq ((.Values.agents.reviewer | default dict).harness | default "codex") "claude" }}
{{- $shedAtespaces := (.Values.broker.claude.shedOnWarningAtespaces | default list) }}
{{- $pauseOnWarning := false }}
{{- $bindings := list }}
{{- range $r := .Values.repositories }}
{{- $b := index ($c.bindings | default dict) $r.name | default dict }}
{{- $connector := index ($.Values.connector.bindings | default dict) $r.name | default dict }}
{{- $reviewNs := include "factory.reviewerNamespace" (dict "root" $ "binding" $r) }}
{{- if and $claude (has $reviewNs $shedAtespaces) }}
{{- $pauseOnWarning = true }}
{{- end }}
{{- $binding := dict
  "name" $r.name
  "owner" $r.owner
  "repo" $r.repo
  "baseBranch" $r.baseBranch
  "kagentNamespace" $reviewNs
  "kagentAgent" (include "factory.bindingAgentName" (dict "name" $r.name "agent" "reviewer"))
  "enqueueAuthors" $c.enqueueAuthors
  "humanApprovers" $c.humanApprovers
}}
{{- if and (not $claude) (eq ($.Values.broker.config.codex | default dict).reasoningEffort "xhigh") }}
{{- $_ := set $binding "interdiffAgent" (printf "%s-interdiff" $binding.kagentAgent) }}
{{- end }}
{{- if $.Values.itsaplan.enabled }}
{{- $project := $connector.itsaplanProject | default $.Values.itsaplan.bootstrap.project.key }}
{{- if ne $project $.Values.itsaplan.bootstrap.project.key }}
{{- fail "reviewer itsaplan project must match the bootstrap identity's bound project" }}
{{- end }}
{{- $_ := set $binding "itsaplanProject" $project }}
{{- $_ := set $binding "branchPrefix" ($connector.branchPrefix | default "factory/") }}
{{- end }}
{{- /* The connector marks a PR at its review-round cap; the reviewer then defers medium findings (HOME-756). */}}
{{- if $connector.deferAtReviewCap }}
{{- $_ := set $binding "deferAtReviewCap" true }}
{{- end }}
{{- range $k, $v := omit $b "namespace" }}
{{- $_ := set $binding $k $v }}
{{- end }}
{{- $agentBinding := include "factory.reviewAgentBinding" (dict "root" $ "repository" $r) | fromJson }}
{{- $_ := set $binding "runtime" (include "factory.runRuntime" (dict "root" $ "binding" $agentBinding) | fromJson) }}
{{- $bindings = append $bindings $binding }}
{{- end }}
{{- $config := dict
  "brokerURL" (printf "http://%s.%s.svc:%d" (include "factory.brokerName" .) .Values.broker.namespace (int .Values.broker.adminPort))
  "reviewBrokerURL" (printf "http://factory-review-broker.factory-review-broker.svc:%d" (int .Values.broker.adminPort))
  "reviewBrokerTokenFile" "/var/run/secrets/factory-review-broker/token"
  "brokerTokenFile" "/var/run/secrets/factory-broker/token"
  "kagentURL" (printf "http://%s" (include "factory.kagentControllerAddress" .))
  "kagentTokenFile" "/var/run/secrets/kagent/token"
  "metricsAddr" (printf ":%d" (int $c.metricsPort))
  "appId" (int $c.appId)
  "checkName" $c.checkName
  "concurrency" (int $c.concurrency)
  "intervals" $c.intervals
  "ruleIds" $c.ruleIds
  "bindings" $bindings
}}
{{- if $claude }}
{{- $_ := set $config "quotaProvider" "claude" }}
{{- if $pauseOnWarning }}
{{- $_ := set $config "pauseOnQuotaWarning" true }}
{{- end }}
{{- end }}
{{- if .Values.itsaplan.enabled }}
{{- $_ := set $config "itsaplanURL" (include "factory.itsaplanInternalURL" .) }}
{{- $_ := set $config "itsaplanKeyFile" "/var/run/secrets/itsaplan/apiKey" }}
{{- end }}
{{- with $c.commentAuthor }}
{{- $_ := set $config "commentAuthor" . }}
{{- end }}
{{- if $c.modelChecks }}
{{- $_ := set $config "modelChecks" true }}
{{- end }}
{{- if $c.reuseUnchangedTree }}
{{- $_ := set $config "reuseUnchangedTree" true }}
{{- end }}
{{- /* Arbiter first on coder holds: the goal check trusts the connector's relax rulings only while the connector asks the Arbiter. */}}
{{- if and .Values.connector.enabled .Values.arbiter.enabled (.Values.connector.holdArbiter | default dict).enabled }}
{{- $_ := set $config "holdRulings" true }}
{{- end }}
{{- if include "factory.goalReasons" . }}
{{- $_ := set $config "goalReasonsAddr" (printf ":%d" (int $c.goalReasons.port)) }}
{{- end }}
{{- with $c.semgrep }}
{{- $_ := set $config "semgrep" . }}
{{- end }}
{{- /* The arbiter session (HOME-1445). Unset renders no key: a reviewer image without the field rejects it. */}}
{{- with $c.arbiter }}
{{- $_ := set $config "arbiter" . }}
{{- end }}
{{- $config | toYaml }}
{{- end }}
