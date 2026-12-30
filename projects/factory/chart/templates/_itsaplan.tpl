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
A readOnly agent gets only work_items read in the bound project, and no
triggers (files/itsaplan/bootstrap.py, verify_read_only).
*/}}
{{- define "factory.itsaplanAgents" -}}
{{- $agents := .Values.itsaplan.bootstrap.agents | default list -}}
{{- range $agents -}}
{{- if eq (lower .username) "homelab-codex-reader" -}}
{{- fail "homelab-codex-reader is reserved for the coder tracker binding" -}}
{{- end -}}
{{- if has (lower .username) (list "homelab-planner" "homelab-codex" "factory-tla") -}}
{{- fail (printf "%s is a retired tracker agent" .username) -}}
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
{{- if eq (lower .username) "grimoire-feedback" -}}
{{- fail "grimoire-feedback is reserved for Grimoire's feedback filing" -}}
{{- end -}}
{{- if has (lower .username) (list "bosun-requests" "bosun-operator") -}}
{{- fail (printf "%s is reserved for the Discord bridge of Bosun" .username) -}}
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
{{- if .Values.v2.enabled -}}
{{- $agents = append $agents (dict "username" "factory-reviewer" "name" "Factory reviewer" "readOnly" true) -}}
{{- end -}}
{{- if and .Values.v2.enabled .Values.v2.intsec.enabled -}}
{{- $agents = append $agents (dict "username" "intsec-sync" "name" "factory-semgrep-sync") -}}
{{- /* INTSEC only, with create and comment (files/itsaplan/bootstrap.py, INTSEC_AGENTS). */ -}}
{{- $audit := dict "username" (include "factory.intsecAuditAgentKey" .) "name" "Weekly INTSEC audit" -}}
{{- if .Values.v2.intsec.triageEnabled -}}
{{- /* The triage's dismiss label: the one source for the bootstrap and the worker. */ -}}
{{- $_ := set $audit "labels" (list .Values.v2.intsec.dismissLabel) -}}
{{- end -}}
{{- $agents = append $agents $audit -}}
{{- /* HOME read and create only, for neutral fix tickets (bootstrap.py, FIX_AGENT). */ -}}
{{- if .Values.v2.intsec.triageEnabled -}}
{{- $agents = append $agents (dict "username" (include "factory.intsecTriageFixAgentKey" .) "name" "Daily INTSEC triage") -}}
{{- end -}}
{{- end -}}
{{- /* HOME read and create only, for Grimoire feedback (bootstrap.py, GRIMOIRE_AGENT). */ -}}
{{- if .Values.grimoireFeedback.enabled -}}
{{- $g := .Values.grimoireFeedback -}}
{{- $agents = append $agents (dict "username" "grimoire-feedback" "name" "Grimoire feedback" "labels" (list "feedback") "copyTo" (dict "namespace" $g.namespace "name" $g.secret)) -}}
{{- end -}}
{{- /* HOME only: read and create, and also edit for the operator (bootstrap.py, HOME_SCOPED). */ -}}
{{- with .Values.bosunRequests -}}
{{- if .enabled -}}
{{- $agents = append $agents (dict "username" "bosun-requests" "name" "Bosun feature requests" "labels" (list .label) "copyTo" (dict "namespace" .namespace "name" .secret)) -}}
{{- end -}}
{{- end -}}
{{- with .Values.bosunOperator -}}
{{- if .enabled -}}
{{- $agents = append $agents (dict "username" "bosun-operator" "name" "Bosun operator sessions" "copyTo" (dict "namespace" .namespace "name" .secret)) -}}
{{- end -}}
{{- end -}}
{{- toJson $agents -}}
{{- end -}}

{{/* The itsaplan agent of the weekly INTSEC audit (HOME-235). */}}
{{- define "factory.intsecAuditAgentKey" -}}homelab-intsec{{- end }}

{{/* The HOME itsaplan agent of the INTSEC triage (HOME-86). */}}
{{- define "factory.intsecTriageFixAgentKey" -}}homelab-intsec-fix{{- end }}

{{/* Only agents with a caller need a Secret and a bootstrap RBAC grant. */}}
{{- define "factory.itsaplanKeyOwners" -}}
{{- $owners := list -}}
{{- range include "factory.itsaplanAgents" . | fromJsonArray -}}
{{- if ne (lower .username) "task-agent" -}}
{{- $owners = append $owners .username -}}
{{- end -}}
{{- end -}}
{{- toJson $owners -}}
{{- end -}}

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
{{- $i := .Values.v2.intsec -}}
{{- if and .Values.v2.enabled $i.enabled $i.triageEnabled $i.dependabot.triageEnabled -}}
{{- if not (include "factory.dependabotToken" .) -}}
{{- fail "v2.intsec.dependabot.triageEnabled needs v2.intsec.dependabot.enabled with the App's ids: both use the GitHub App factory-dependabot-sync" -}}
{{- end -}}
true
{{- end }}
{{- end }}

{{- define "factory.dependabotToken" -}}
{{- $i := .Values.v2.intsec -}}
{{- $d := $i.dependabot -}}
{{- if and .Values.itsaplan.enabled .Values.v2.enabled $i.enabled $d.enabled (gt (int64 $d.appId) 0) (gt (int64 $d.installationId) 0) -}}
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
