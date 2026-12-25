{{- define "roam.backup.labels" -}}
app.kubernetes.io/name: roam-backup
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/* Runs backup.sh with one key: args are root, mode, secret, copyReadOnly. */}}
{{- define "roam.backup.rclone" -}}
{{- $v := .root.Values -}}
- name: {{ .mode }}
  image: {{ printf "%s@%s" $v.backup.image.repository $v.backup.image.digest | quote }}
  imagePullPolicy: IfNotPresent
  command: [/bin/sh, /scripts/backup.sh, {{ .mode }}]
  env:
    - name: NAME
      value: roam
    - name: DATA_DIR
      value: /copy
    - name: REQUIRED
      value: server/store.sqlite manifest.json
    - name: EXCLUDES
      value: ""
    - name: JSON
      value: manifest.json
    - name: KEEP_DAYS
      value: {{ $v.backup.keepDays | quote }}
    - name: HOME
      value: /tmp
    - name: RCLONE_CONFIG_GARAGE_TYPE
      value: s3
    - name: RCLONE_CONFIG_GARAGE_PROVIDER
      value: Other
    - name: RCLONE_CONFIG_GARAGE_FORCE_PATH_STYLE
      value: "true"
    # The key has no owner right, so it cannot create the bucket.
    - name: RCLONE_CONFIG_GARAGE_NO_CHECK_BUCKET
      value: "true"
    {{- range $env, $key := dict
      "BUCKET" "BUCKET"
      "RCLONE_CONFIG_GARAGE_ACCESS_KEY_ID" "AWS_ACCESS_KEY_ID"
      "RCLONE_CONFIG_GARAGE_SECRET_ACCESS_KEY" "AWS_SECRET_ACCESS_KEY"
      "RCLONE_CONFIG_GARAGE_ENDPOINT" "AWS_ENDPOINT_URL"
      "RCLONE_CONFIG_GARAGE_REGION" "AWS_REGION" }}
    - name: {{ $env }}
      valueFrom:
        secretKeyRef:
          name: {{ $.secret }}
          key: {{ $key }}
    {{- end }}
  securityContext:
    {{- toYaml $v.securityContext | nindent 4 }}
  resources:
    {{- toYaml $v.backup.resources.rclone | nindent 4 }}
  volumeMounts:
    - name: copy
      mountPath: /copy
      {{- if .copyReadOnly }}
      readOnly: true
      {{- end }}
    - name: scripts
      mountPath: /scripts
      readOnly: true
    - name: tmp
      mountPath: /tmp
{{- end -}}

{{/* Runs backup.mjs from the image of the host, with no key: args are root,
command, volume ("", "read-only" or "read-write"). */}}
{{- define "roam.backup.stores" -}}
{{- $v := .root.Values -}}
- name: {{ .command }}
  image: {{ include "roam.image" .root | quote }}
  imagePullPolicy: {{ $v.image.pullPolicy }}
  # The working directory of the image holds backup.mjs.
  command: [/usr/bin/node, backup.mjs, {{ .command }}, /copy]
  {{- if .volume }}
  env:
    - name: PI_ROAM_DATA_ROOT
      value: /data/roam
  {{- end }}
  securityContext:
    {{- toYaml $v.securityContext | nindent 4 }}
  resources:
    {{- toYaml $v.backup.resources.stores | nindent 4 }}
  volumeMounts:
    - name: copy
      mountPath: /copy
    {{- if .volume }}
    - name: data
      mountPath: /data
      {{- if eq .volume "read-only" }}
      readOnly: true
      {{- end }}
    {{- end }}
{{- end -}}

{{/* The rest of a pod: args are root, component, volume. */}}
{{- define "roam.backup.pod" -}}
{{- $v := .root.Values -}}
serviceAccountName: roam-backup
automountServiceAccountToken: false
enableServiceLinks: false
restartPolicy: Never
{{- if $v.imagePullSecret.enabled }}
imagePullSecrets:
  - name: {{ $v.imagePullSecret.name }}
{{- end }}
securityContext:
  {{- toYaml $v.podSecurityContext | nindent 2 }}
volumes:
  - name: copy
    emptyDir:
      sizeLimit: {{ $v.storage.size }}
  - name: tmp
    emptyDir:
      sizeLimit: {{ $v.storage.size }}
  - name: scripts
    configMap:
      name: roam-backup
  {{- if .volume }}
  - name: data
    persistentVolumeClaim:
      claimName: {{ include "roam.fullname" .root }}-data
      {{- if eq .volume "read-only" }}
      readOnly: true
      {{- end }}
  {{- end }}
{{- end -}}
