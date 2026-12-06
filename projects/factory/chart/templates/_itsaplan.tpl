{{/* Helpers for itsaplan (itsaplan*.yaml). */}}

{{/* The prefix of every itsaplan object's name. */}}
{{- define "factory.itsaplanName" -}}factory-itsaplan{{- end }}

{{/* Selector labels of one itsaplan component's pods. */}}
{{- define "factory.itsaplanSelector" -}}
app.kubernetes.io/name: factory-itsaplan
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* Public origins: the web app's, and the api's with its path. */}}
{{- define "factory.itsaplanAppURL" -}}https://{{ .Values.itsaplan.host }}{{- end }}
{{- define "factory.itsaplanAPIURL" -}}https://{{ .Values.itsaplan.host }}{{ .Values.itsaplan.apiPath }}{{- end }}

{{/* The api inside the cluster. */}}
{{- define "factory.itsaplanInternalURL" -}}
http://{{ include "factory.itsaplanName" . }}-api.{{ .Values.itsaplan.namespace }}.svc:3000
{{- end }}

{{/* The Secret holding one bootstrap agent's API key. */}}
{{- define "factory.itsaplanAgentSecret" -}}factory-itsaplan-agent-{{ . }}{{- end }}

{{/*
The reviewer identity is mandatory when enabled, independent of user agent
lists. A readOnly agent gets only work_items read in the bound project, and no
triggers (files/itsaplan/bootstrap.py, verify_read_only).
*/}}
{{- define "factory.itsaplanAgents" -}}
{{- $agents := .Values.itsaplan.bootstrap.agents | default list -}}
{{- range $agents -}}
{{- if eq (lower .username) "homelab-codex-reader" -}}
{{- fail "homelab-codex-reader is reserved for the coder tracker binding" -}}
{{- end -}}
{{- if eq (lower .username) "homelab-planner" -}}
{{- fail "homelab-planner is reserved for scheduled planning" -}}
{{- end -}}
{{- if eq (lower .username) "intsec-sync" -}}
{{- fail "intsec-sync is reserved for Semgrep" -}}
{{- end -}}
{{- if eq (lower .username) "homelab-intsec" -}}
{{- fail "homelab-intsec is reserved for the weekly INTSEC audit" -}}
{{- end -}}
{{- if eq (lower .username) "homelab-intsec-fix" -}}
{{- fail "homelab-intsec-fix is reserved for the daily INTSEC triage" -}}
{{- end -}}
{{- if eq (lower .username) "factory-tla" -}}
{{- fail "factory-tla is reserved for the scheduled TLA+ check" -}}
{{- end -}}
{{- if eq (lower .username) "grimoire-feedback" -}}
{{- fail "grimoire-feedback is reserved for Grimoire's feedback filing" -}}
{{- end -}}
{{- if eq (lower .username) "factory-reviewer" -}}
{{- fail "factory-reviewer is reserved for the chart's read-only reviewer identity" -}}
{{- end -}}
{{- if and .readOnly (or .triggerOnAssign .triggerOnMention) -}}
{{- fail (printf "itsaplan.bootstrap.agents: readOnly agent %s cannot have triggers" .username) -}}
{{- end -}}
{{- end -}}
{{- if include "factory.trackerReader" . -}}
{{- $agents = append $agents (dict "username" "homelab-codex-reader" "name" "Homelab coder reader" "readOnly" true "triggerOnAssign" false "triggerOnMention" false) -}}
{{- end -}}
{{- if .Values.reviewer.enabled -}}
{{- $agents = append $agents (dict "username" "factory-reviewer" "name" "Factory reviewer" "triggerOnAssign" false "triggerOnMention" false "readOnly" true) -}}
{{- end -}}
{{- $agents = append $agents (dict "username" "homelab-planner" "name" "Homelab planner" "readOnly" true) -}}
{{- if .Values.semgrepSync.enabled -}}
{{- $agents = append $agents (dict "username" "intsec-sync" "name" "factory-semgrep-sync") -}}
{{- end -}}
{{- /* INTSEC only, with create and comment (files/itsaplan/bootstrap.py, INTSEC_AGENTS). */ -}}
{{- if .Values.intsecAudit.enabled -}}
{{- $audit := dict "username" (include "factory.intsecAuditAgentKey" .) "name" "Weekly INTSEC audit" -}}
{{- if .Values.intsecTriage.enabled -}}
{{- /* The triage's dismiss label: the one source for the bootstrap and the job. */ -}}
{{- $_ := set $audit "labels" (list .Values.intsecTriage.dismissLabel) -}}
{{- end -}}
{{- $agents = append $agents $audit -}}
{{- end -}}
{{- /* HOME read and create only, for neutral fix tickets (bootstrap.py, FIX_AGENT). */ -}}
{{- if and .Values.intsecAudit.enabled .Values.intsecTriage.enabled -}}
{{- $agents = append $agents (dict "username" (include "factory.intsecTriageFixAgentKey" .) "name" "Daily INTSEC triage") -}}
{{- end -}}
{{- /* HOME read, create and comment, for TLA+ check tickets (bootstrap.py, TLA_AGENT). */ -}}
{{- if .Values.tlaChecks.enabled -}}
{{- $agents = append $agents (dict "username" (include "factory.tlaAgentKey" .) "name" "Scheduled TLA+ check") -}}
{{- end -}}
{{- /* HOME read and create only, for Grimoire feedback (bootstrap.py, GRIMOIRE_AGENT). */ -}}
{{- if .Values.grimoireFeedback.enabled -}}
{{- $g := .Values.grimoireFeedback -}}
{{- $agents = append $agents (dict "username" "grimoire-feedback" "name" "Grimoire feedback" "labels" (list "feedback") "copyTo" (dict "namespace" $g.namespace "name" $g.secret)) -}}
{{- end -}}
{{- toJson $agents -}}
{{- end -}}

{{/* The itsaplan agent of the weekly INTSEC audit (HOME-235). */}}
{{- define "factory.intsecAuditAgentKey" -}}homelab-intsec{{- end }}

{{/* The HOME itsaplan agent of the INTSEC triage (HOME-86). */}}
{{- define "factory.intsecTriageFixAgentKey" -}}homelab-intsec-fix{{- end }}

{{/* The HOME itsaplan agent of the scheduled TLA+ check (HOME-1382). */}}
{{- define "factory.tlaAgentKey" -}}factory-tla{{- end }}

{{/* Keep annotations for state that must outlive the Application. */}}
{{- define "factory.itsaplanKeep" -}}
argocd.argoproj.io/sync-options: Prune=false,Delete=false
helm.sh/resource-policy: keep
{{- end }}

{{/* The restricted security context every itsaplan container runs with. */}}
{{- define "factory.itsaplanContainerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
{{- end }}

{{- define "factory.itsaplanPodSecurity" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
seccompProfile:
  type: RuntimeDefault
{{- end }}

{{/*
The api's and worker's environment beyond the ConfigMap: the generated
secrets, the database and the S3 key, each read by key so a pod waits for a
missing value instead of starting without it.
*/}}
{{- define "factory.itsaplanSecretEnv" -}}
{{- $i := .Values.itsaplan }}
{{- $main := include "factory.itsaplanName" . }}
- name: BETTER_AUTH_SECRET
  valueFrom:
    secretKeyRef:
      name: {{ $main }}
      key: BETTER_AUTH_SECRET
- name: APP_ENCRYPTION_KEY
  valueFrom:
    secretKeyRef:
      name: {{ $main }}
      key: APP_ENCRYPTION_KEY
- name: DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ $i.database.secretName }}
      key: DATABASE_URL
{{- range $env, $key := dict "S3_ACCESS_KEY_ID" "AWS_ACCESS_KEY_ID" "S3_SECRET_ACCESS_KEY" "AWS_SECRET_ACCESS_KEY" "S3_ENDPOINT" "AWS_ENDPOINT_URL" "S3_REGION" "AWS_REGION" "S3_BUCKET" "BUCKET" }}
- name: {{ $env }}
  valueFrom:
    secretKeyRef:
      name: {{ $i.s3.secretName }}
      key: {{ $key }}
{{- end }}
{{- end }}

{{/* The secret-init Job's psql steps: the database URL and a writable home. */}}
{{- define "factory.itsaplanSecretInitDB" -}}
env:
  - name: DATABASE_URL
    valueFrom:
      secretKeyRef:
        name: {{ .Values.itsaplan.database.secretName }}
        key: DATABASE_URL
  - name: HOME
    value: /tmp
securityContext:
  {{- include "factory.itsaplanContainerSecurity" . | nindent 2 }}
resources:
  {{- toYaml .Values.itsaplan.resources.jobs | nindent 2 }}
volumeMounts:
  - name: scripts
    mountPath: /scripts
    readOnly: true
  - name: state
    mountPath: /state
  - name: tmp
    mountPath: /tmp
{{- end }}

{{/* The secret-init Job's Python steps (plan, apply). */}}
{{- define "factory.itsaplanSecretInitEnv" -}}
{{- $name := include "factory.itsaplanName" . -}}
env:
  - name: NAMESPACE
    value: {{ .Values.itsaplan.namespace }}
  - name: DB_ROWS
    value: /state/rows
  - name: PLAN
    value: /state/plan
  - name: ITSAPLAN_SECRET
    value: {{ $name }}
  - name: ADMIN_SECRET
    value: {{ $name }}-admin
  - name: ADMIN_EMAIL
    value: {{ .Values.itsaplan.admin.email }}
  - name: ROLL
    value: {{ printf "%s-api %s-worker" $name $name }}
securityContext:
  {{- include "factory.itsaplanContainerSecurity" . | nindent 2 }}
resources:
  {{- toYaml .Values.itsaplan.resources.jobs | nindent 2 }}
volumeMounts:
  - name: scripts
    mountPath: /scripts
    readOnly: true
  - name: state
    mountPath: /state
{{- end }}

{{/*
"true" when the INTSEC sync reads Dependabot alerts: the flag is on and the
GitHub App's id and installation id are set (dependabot-token.yaml).
*/}}
{{/* The INTSEC triage's Dependabot write token (HOME-86): the same App as
the sync's token, so it needs that token on. */}}
{{- define "factory.dependabotTriageToken" -}}
{{- $t := .Values.intsecTriage -}}
{{- if and .Values.intsecAudit.enabled $t.enabled $t.dependabot.enabled -}}
{{- if not (include "factory.dependabotToken" .) -}}
{{- fail "intsecTriage.dependabot needs semgrepSync.dependabot with the App's ids: both use the GitHub App factory-dependabot-sync" -}}
{{- end -}}
true
{{- end }}
{{- end }}

{{- define "factory.dependabotToken" -}}
{{- $d := .Values.semgrepSync.dependabot }}
{{- if and .Values.itsaplan.enabled .Values.semgrepSync.enabled $d.enabled (gt (int64 $d.appId) 0) (gt (int64 $d.installationId) 0) -}}
true
{{- end }}
{{- end }}

{{/* The tracker key belongs exclusively to the HOME coder and its private MCP route. */}}
{{- define "factory.trackerReader" -}}
{{- range $r := .Values.repositories -}}
{{- range $r.mcpServers -}}
{{- if and (or (eq .name "tracker") (eq .secret "homelab-codex-reader")) (or (not (hasKey . "enabled")) .enabled) -}}
{{- if not (and $.Values.itsaplan.enabled (eq $.Values.itsaplan.bootstrap.project.key "HOME") (eq $r.namespace "factory-r-homelab") (eq $r.owner "jomcgi-org") (eq $r.repo "homelab") (eq .name "tracker") (eq .secret "homelab-codex-reader") (deepEqual .tools (list "get_issue" "list_issue_activity"))) -}}
{{- fail "tracker requires the HOME coder, private tracker endpoint and read-only tools" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
