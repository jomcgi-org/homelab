{{- /* invariant: LIB-7 */ -}}
{{/* This public endpoint is already used by the homelab R2 consumers. It is
policy data, not a credential. The Secret endpoint must agree at runtime. */}}
{{- define "factory-library.r2Host" -}}
7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com
{{- end -}}

{{/* Every mirror Job stops at this deadline. The README's writer rule names
the same value; library_test checks that the two agree. */}}
{{- define "factory-library.mirrorDeadlineSeconds" -}}
900
{{- end -}}

{{/* The start of each mirror script: the endpoint guard and two helpers.
.exact and the two templates below are for the script that lists nothing in R2.
A listing is a Class A operation, and that script runs every minute. */}}
{{- define "factory-library.mirrorScriptHead" -}}
set -eu
# Never log credentials or load a config file from the image.
case "$RCLONE_CONFIG_R2_ENDPOINT" in
  "https://$R2_HOST"|"https://$R2_HOST/") ;;
  *) echo "R2 endpoint does not match the declared egress" >&2; exit 1 ;;
esac
run() { rclone --config /dev/null --s3-no-check-bucket "$@"; }
scratch=$(mktemp -d /tmp/mirror.XXXXXX)
trap 'rm -rf "$scratch"' EXIT
# unchanged R2_OBJECT FILE: true when R2 already holds exactly FILE. A read is a
# Class B operation and a write a Class A one, which costs ten times more, and
# most runs find the same bytes. A missing object or a failed read means "no".
unchanged() {
{{- if .exact }}
  # rclone cat lists the bucket, also for one object. With these two flags it
  # sends one HEAD and one GET, and both are Class B operations.
  printf '%s\n' "${1##*/}" > "$scratch/name"
  run cat "${1%/*}" --files-from-raw "$scratch/name" --no-traverse > "$scratch/live" 2>/dev/null && cmp -s "$scratch/live" "$2"
{{- else }}
  run cat "$1" > "$scratch/live" 2>/dev/null && cmp -s "$scratch/live" "$2"
{{- end }}
}
{{- end -}}

{{/* Copy each key of .copyKeys to .dest, or remove it there when its bucket
lacks it. With .exact, the removal lists nothing in R2. */}}
{{- define "factory-library.mirrorCopyKeys" -}}
{{- range .copyKeys }}
# Writers replace these keys in place, so they get the manifest's short cache.
key=$(run lsf "{{ .remote }}:{{ .bucket }}" --files-only --max-depth 1 --include /{{ .key }})
if [ "$key" = {{ .key }} ]; then
  run cat "{{ .remote }}:{{ .bucket }}/{{ .key }}" > "$scratch/{{ .key }}"
  if ! unchanged "{{ $.dest }}/{{ .key }}" "$scratch/{{ .key }}"; then
    run copyto "$scratch/{{ .key }}" "{{ $.dest }}/{{ .key }}" \
      --ignore-times --header-upload "Cache-Control: public, max-age=60"
  fi
else
{{- if $.exact }}
  # Exit code 4 means that R2 does not hold the key.
  run deletefile "{{ $.dest }}/{{ .key }}" || [ $? -eq 4 ]
{{- else }}
  run delete "{{ $.dest }}" --include /{{ .key }}
{{- end }}
fi
{{- end }}
{{- end -}}

{{/* The script of the CronJob that public.copyKeysSchedule adds. */}}
{{- define "factory-library.copyKeysScript" -}}
{{ include "factory-library.mirrorScriptHead" (dict "exact" true) }}
{{- include "factory-library.mirrorCopyKeys" (dict "copyKeys" .copyKeys "dest" .dest "exact" true) }}
{{- end -}}

{{- define "factory-library.mirrorScript" -}}
{{ include "factory-library.mirrorScriptHead" . }}
{{- if .prefix }}
# Every write and delete below stays under prefix {{ .prefix }}/ of the R2 bucket.
{{- end }}
{{- if .excludePrefixes }}
# The sources of this release own the excluded prefixes. No listing, copy or delete below includes them.
{{- end }}
# payloads VERB ARGS: rclone VERB for every object except the manifest and the copied keys.
payloads() {
  verb=$1
  shift
  run "$verb" \
{{- if .retainPrevious }}
    --exclude /retention.json \
{{- end }}
    --exclude /{{ .manifestName }} \
{{- range .copyKeys }}
    --exclude /{{ .key }} \
{{- end }}
{{- range .excludePrefixes }}
    --exclude '/{{ . }}/**' \
{{- end }}
    "$@"
}
# 0. Capture the manifest between two listings of Garage. A writer puts each
# payload before the manifest that names it, so the two listings together hold
# every payload that the captured manifest names.
payloads lsf -R --files-only "GARAGE:$GARAGE_BUCKET" > "$scratch/before"
# Listing failure is an error, not proof that the manifest is absent.
manifest=$(run lsf "GARAGE:$GARAGE_BUCKET" --files-only --max-depth 1 --include /{{ .manifestName }})
if [ "$manifest" = {{ .manifestName }} ]; then
  run cat "GARAGE:$GARAGE_BUCKET/{{ .manifestName }}" > "$scratch/{{ .manifestName }}"
fi
payloads lsf -R --files-only "GARAGE:$GARAGE_BUCKET" > "$scratch/after"
LC_ALL=C sort -u -o "$scratch/keep" "$scratch/before" "$scratch/after"
# 1. Upload payloads and delete nothing, so the manifest that R2 still holds
# keeps every object it names. A failed copy stops here. Without --checksum,
# rclone compares times, with a HEAD request to both sides for each payload. If
# only the time differs, it copies the R2 object onto itself: a Class A write
# that drops Cache-Control.
{{- if .retainPrevious }}
# This source needs that copy: the deletes below and the readers use the R2 time.
{{- end }}
payloads copy {{ if not .retainPrevious }}--checksum {{ end }}"GARAGE:$GARAGE_BUCKET" "{{ .dest }}" \
  --header-upload "Cache-Control: public, max-age=31536000, immutable"
{{- if .repairCacheKey }}
# Copy skips matching bytes, even if the R2 object's metadata is old.
# Repair only the exact content-addressed key while the captured manifest uses it.
repair_key={{ .repairCacheKey | quote }}
if [ "$manifest" = {{ .manifestName }} ] &&
   grep -Fq "\"$repair_key\"" "$scratch/{{ .manifestName }}" &&
   grep -Fxq "$repair_key" "$scratch/keep"; then
  metadata=$(run lsjson --stat --metadata "{{ .dest }}/$repair_key")
  if ! printf '%s\n' "$metadata" | grep -Eq '"cache-control"[[:space:]]*:[[:space:]]*"public, max-age=31536000, immutable"'; then
    run copyto "{{ .dest }}/$repair_key" "$scratch/cache-repair.json"
    expected=${repair_key##*-}
    printf '%s  %s\n' "${expected%.json}" "$scratch/cache-repair.json" | sha256sum -c - >/dev/null
    run copyto "$scratch/cache-repair.json" "{{ .dest }}/$repair_key" --ignore-times --header-upload "Cache-Control: public, max-age=31536000, immutable"
  fi
fi
{{- end }}
payloads lsf -R --files-only "{{ .dest }}" > "$scratch/r2"
LC_ALL=C sort -o "$scratch/r2" "$scratch/r2"
LC_ALL=C comm -23 "$scratch/keep" "$scratch/r2" > "$scratch/missing"
if [ -s "$scratch/missing" ]; then
  # The writer removed a listed payload before the copy, and the captured
  # manifest can name it. The next run captures a new manifest.
  echo "a listed payload left Garage before the copy; R2 keeps its manifest" >&2
  exit 1
fi
{{- if .retainPrevious }}
# Refresh the R2 modification time of retiring references before switching
# the manifest. A failed read or touch stops publication. The extra hour
# covers the 15-minute job deadline between touch and publication.
live=$(run lsf "{{ .dest }}" --files-only --max-depth 1 --include /{{ .manifestName }})
if [ -n "$live" ]; then
  run cat "{{ .dest }}/{{ .manifestName }}" > "$scratch/outgoing"
  if ! cmp -s "$scratch/outgoing" "$scratch/{{ .manifestName }}"; then
    # Writers emit plain, quoted relative object keys. Intersect those
    # strings with the listing before passing any key to rclone.
    refs() {
      tr '"' '\n' < "$1" | LC_ALL=C sort -u
    }
    refs "$scratch/outgoing" > "$scratch/old-refs"
    LC_ALL=C comm -12 "$scratch/old-refs" "$scratch/r2" > "$scratch/old-keys"
    : > "$scratch/new-refs"
    if [ -f "$scratch/{{ .manifestName }}" ]; then
      refs "$scratch/{{ .manifestName }}" > "$scratch/new-refs"
    fi
    LC_ALL=C comm -23 "$scratch/old-keys" "$scratch/new-refs" > "$scratch/retiring"
    LC_ALL=C comm -23 "$scratch/old-keys" "$scratch/keep" > "$scratch/absent"
    if [ -s "$scratch/absent" ]; then
      # Garage already pruned part of the outgoing generation. Its
      # payloads can have dependencies, so protect all R2-only keys.
      LC_ALL=C comm -13 "$scratch/keep" "$scratch/r2" >> "$scratch/retiring"
      LC_ALL=C sort -u -o "$scratch/retiring" "$scratch/retiring"
    fi
    while IFS= read -r key; do
      run touch "{{ .dest }}/$key" --no-create
    done < "$scratch/retiring"
  fi
fi
{{- end }}
# 2. Publish the captured manifest after every object it names.
if [ "$manifest" = {{ .manifestName }} ]; then
  if ! unchanged "{{ .dest }}/{{ .manifestName }}" "$scratch/{{ .manifestName }}"; then
    run copyto "$scratch/{{ .manifestName }}" "{{ .dest }}/{{ .manifestName }}" \
      --ignore-times --header-upload "Cache-Control: public, max-age=60"
  fi
else
  # No listing includes this key, so remove it separately when Garage lacks it.
  run delete "{{ .dest }}" --include /{{ .manifestName }}
fi
{{- if not .copyKeysSplit }}
{{- include "factory-library.mirrorCopyKeys" (dict "copyKeys" .copyKeys "dest" .dest) }}
{{- end }}
# 3. Only now delete the R2 payloads that neither Garage listing holds. Both
# listings hold every object that the published manifest names, also when the
# writer removes them during this run. Those objects go in a later run.
LC_ALL=C comm -13 "$scratch/keep" "$scratch/r2" > "$scratch/delete"
{{- if .retainPrevious }}
payloads lsf -R --files-only --min-age 25h --use-server-modtime "{{ .dest }}" > "$scratch/aged"
LC_ALL=C sort -o "$scratch/aged" "$scratch/aged"
LC_ALL=C comm -12 "$scratch/delete" "$scratch/aged" > "$scratch/eligible"
mv "$scratch/eligible" "$scratch/delete"
{{- end }}
if [ -s "$scratch/delete" ]; then
  # The list holds exact keys, and --files-from-raw takes no other filter.
  run delete "{{ .dest }}" --files-from-raw "$scratch/delete"
fi
{{- end -}}

{{- define "factory-library.mirror" -}}
{{- $public := .public | default dict -}}
{{- include "factory-library.keys" (dict "path" "public bucket" "value" $public "allowed" (list "r2Bucket" "schedule" "itemPath" "image" "suspend" "manifestName" "copyKeys" "copyKeysSchedule" "sources")) -}}
{{- if and (hasKey $public "suspend") (not (kindIs "bool" $public.suspend)) -}}{{- fail "factory-library: public.suspend must be a boolean" -}}{{- end -}}
{{- $manifest := get $public "manifestName" | default "manifest.json" -}}
{{- if not (has $manifest (list "manifest.json" "latest.json")) -}}{{- fail "factory-library: public.manifestName must be manifest.json or latest.json" -}}{{- end -}}
{{- $copy := list -}}
{{- $copySecrets := dict -}}
{{- $copyKeys := $public.copyKeys | default (list) -}}
{{- if not (kindIs "slice" $copyKeys) -}}{{- fail "factory-library: public.copyKeys must be a list" -}}{{- end -}}
{{- $split := hasKey $public "copyKeysSchedule" -}}
{{- if $split -}}
{{- if or (not (kindIs "string" $public.copyKeysSchedule)) (not (trim (toString $public.copyKeysSchedule))) -}}{{- fail "factory-library: public.copyKeysSchedule must be a non-empty string" -}}{{- end -}}
{{- if not $copyKeys -}}{{- fail "factory-library: public.copyKeysSchedule requires public.copyKeys" -}}{{- end -}}
{{- end -}}
{{- $buckets := list -}}
{{- range .root.Values.buckets -}}{{- $buckets = append $buckets .name -}}{{- end -}}
{{- $seenKeys := dict -}}
{{- range $entry := $copyKeys -}}
{{- if not (kindIs "map" $entry) -}}{{- fail "factory-library: public.copyKeys entries must be maps of bucket and key" -}}{{- end -}}
{{- include "factory-library.keys" (dict "path" "public.copyKeys entry" "value" $entry "allowed" (list "bucket" "key")) -}}
{{- $from := required "factory-library: public.copyKeys bucket is required" $entry.bucket -}}
{{- $key := required "factory-library: public.copyKeys key is required" $entry.key -}}
{{- if or (eq $from $.bucket) (not (has $from $buckets)) -}}{{- fail "factory-library: public.copyKeys bucket must be another bucket of this chart" -}}{{- end -}}
{{- if or (not (kindIs "string" $key)) (not (regexMatch "^[a-z0-9][a-z0-9-]*\\.json$" $key)) (eq $key $manifest) (hasKey $seenKeys $key) -}}{{- fail "factory-library: public.copyKeys keys must be unique root *.json names other than the manifest name" -}}{{- end -}}
{{- $_ := set $seenKeys $key true -}}
{{- if not (hasKey $copySecrets $from) -}}{{- $_ := set $copySecrets $from (printf "SRC%d" (len $copySecrets)) -}}{{- end -}}
{{- $copy = append $copy (dict "bucket" $from "key" $key "remote" (get $copySecrets $from)) -}}
{{- end -}}
{{- $r2Bucket := required "factory-library: public.r2Bucket is required" $public.r2Bucket -}}
{{- include "factory-library.name" $r2Bucket -}}
{{- if lt (len $r2Bucket) 3 -}}{{- fail "factory-library: public.r2Bucket must be at least 3 characters" -}}{{- end -}}
{{/* Each source is a Garage bucket of another chart. This release mirrors it
under its own prefix, so no other namespace holds the R2 credential. A prefix
is one path segment, so a source cannot reach above or beside it. */}}
{{- $sources := $public.sources | default (list) -}}
{{- if not (kindIs "slice" $sources) -}}{{- fail "factory-library: public.sources must be a list" -}}{{- end -}}
{{- $segment := "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" -}}
{{- $prefixes := list -}}
{{- $seenSources := dict -}}
{{- range $source := $sources -}}
{{- if not (kindIs "map" $source) -}}{{- fail "factory-library: public.sources entries must be maps" -}}{{- end -}}
{{- include "factory-library.keys" (dict "path" "public.sources entry" "value" $source "allowed" (list "bucket" "r2Prefix" "manifestName" "schedule" "suspend" "repairCacheKey" "retainPrevious" "shortCacheKey")) -}}
{{- if not (hasKey $source "bucket") -}}{{- fail "factory-library: public.sources bucket is required" -}}{{- end -}}
{{- $from := $source.bucket -}}
{{- if or (not (kindIs "string" $from)) (not (regexMatch "^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$" $from)) (eq $from $.bucket) (hasKey $seenSources (printf "bucket/%s" $from)) -}}{{- fail "factory-library: public.sources buckets must be unique Garage bucket names other than the mirrored bucket" -}}{{- end -}}
{{- $_ := set $seenSources (printf "bucket/%s" $from) true -}}
{{- if not (hasKey $source "r2Prefix") -}}{{- fail "factory-library: public.sources r2Prefix is required" -}}{{- end -}}
{{- $prefix := $source.r2Prefix -}}
{{- if or (not (kindIs "string" $prefix)) (not (regexMatch $segment $prefix)) -}}{{- fail "factory-library: public.sources r2Prefix must be one path segment of lowercase letters, digits and -" -}}{{- end -}}
{{- if hasKey $seenSources (printf "prefix/%s" $prefix) -}}{{- fail "factory-library: public.sources r2Prefix values must be unique" -}}{{- end -}}
{{- $_ := set $seenSources (printf "prefix/%s" $prefix) true -}}
{{- range $field := list "suspend" "retainPrevious" -}}
{{- if and (hasKey $source $field) (not (kindIs "bool" (index $source $field))) -}}{{- fail (printf "factory-library: public.sources %s must be a boolean" $field) -}}{{- end -}}
{{- end -}}
{{- if not (has (get $source "manifestName" | default "manifest.json") (list "manifest.json" "latest.json")) -}}{{- fail "factory-library: public.sources manifestName must be manifest.json or latest.json" -}}{{- end -}}
{{- if hasKey $source "repairCacheKey" -}}
{{- $key := $source.repairCacheKey -}}
{{- if or (not (kindIs "string" $key)) (not (regexMatch "^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*-[a-f0-9]{64}[.]json$" $key)) -}}{{- fail "factory-library: public.sources repairCacheKey must be a relative, SHA-256-named JSON payload" -}}{{- end -}}
{{- end -}}
{{- $prefixes = append $prefixes $prefix -}}
{{- end -}}
{{- $path := get $public "itemPath" -}}
{{- if or (not (kindIs "string" $path)) (and $path (not (regexMatch "^vaults/[^/]+/items/[^/]*[^/\\s]$" $path))) -}}{{- fail "factory-library: public.itemPath must be vaults/<vault>/items/<item>, without a space at the end" -}}{{- end -}}
{{/* rclone 1.76.0, upstream multi-platform index; see README for provenance. */}}
{{- $image := $public.image | default (dict "repository" "docker.io/rclone/rclone" "digest" "sha256:7cbeec24a44f206067597c0368be4de90ae19a64d5113c7d1938bd737a81e466") -}}
{{- include "factory-library.keys" (dict "path" "mirror image" "value" $image "allowed" (list "repository" "digest")) -}}
{{- if ne $image.repository "docker.io/rclone/rclone" -}}{{- fail "factory-library: mirror image.repository must be docker.io/rclone/rclone" -}}{{- end -}}
{{/* The root sync excludes every source prefix, so it never deletes their objects. */}}
{{ include "factory-library.mirrorJob" (dict "root" .root "name" (printf "%s-mirror" .base) "bucket" .bucket "r2Bucket" $r2Bucket "prefix" "" "excludePrefixes" $prefixes "itemPath" $path "image" $image "manifestName" $manifest "copy" $copy "copySecrets" (ternary (dict) $copySecrets $split) "copyKeysSplit" $split "schedule" $public.schedule "suspend" $public.suspend) }}
{{- if $split }}
{{/* This job reads only the copyKeys buckets, never the mirrored bucket. */}}
{{ include "factory-library.mirrorJob" (dict "root" .root "name" (include "factory-library.copyKeysMirrorName" .root) "copyOnly" true "r2Bucket" $r2Bucket "itemPath" $path "image" $image "copy" $copy "copySecrets" $copySecrets "schedule" $public.copyKeysSchedule "suspend" $public.suspend) }}
{{- end }}
{{- range $source := $sources }}
{{- $copy := list -}}
{{- with $source.shortCacheKey -}}
{{- if or (not (kindIs "string" .)) (not (regexMatch "^[a-z0-9][a-z0-9-]*\\.json$" .)) (eq . ($source.manifestName | default "manifest.json")) -}}{{- fail "factory-library: shortCacheKey must be a distinct root JSON key" -}}{{- end -}}
{{- if and $source.retainPrevious (eq . "retention.json") -}}{{- fail "factory-library: retained sources cannot publish retention.json" -}}{{- end -}}
{{- if or (ne $source.bucket "hikes") (ne . "public-transport.json") -}}{{- fail "factory-library: undeclared standalone mutable key for this source" -}}{{- end -}}
{{- $copy = list (dict "remote" "GARAGE" "bucket" $source.bucket "key" .) -}}
{{- end }}
{{ include "factory-library.mirrorJob" (dict "root" $.root "name" (printf "%s-%s-mirror" $.root.Release.Name $source.r2Prefix) "bucket" $source.bucket "r2Bucket" $r2Bucket "prefix" $source.r2Prefix "excludePrefixes" (list) "itemPath" $path "image" $image "manifestName" (get $source "manifestName" | default "manifest.json") "copy" $copy "copySecrets" (dict) "schedule" $source.schedule "suspend" $source.suspend "retainPrevious" $source.retainPrevious "repairCacheKey" $source.repairCacheKey) }}
{{- end }}
{{- end -}}

{{/* The release name keeps the admission policy names within 63 characters,
which a name with the bucket would exceed in release factory-public. */}}
{{- define "factory-library.copyKeysMirrorName" -}}
{{ .Release.Name }}-copy-keys-mirror
{{- end -}}

{{/* One CronJob with its own read-only Garage key, R2 Secret and admission
guard. Its R2 writes go to the bucket root, or only under .prefix. With
.copyOnly it has no .bucket: it copies the .copy keys and nothing else. */}}
{{- define "factory-library.mirrorJob" -}}
{{- if and (not .itemPath) (not .suspend) -}}{{- fail "factory-library: public.itemPath is required for an active mirror" -}}{{- end -}}
{{- $name := .name -}}
{{- $r2Secret := printf "%s-r2" $name -}}
{{- $garageSecret := printf "%s-s3" $name -}}
{{- include "factory-library.name" $name -}}
{{- include "factory-library.name" $r2Secret -}}
{{- if hasKey (.root.Values.workloads | default dict) $name -}}{{- fail (printf "factory-library: reserved mirror workload name %s" $name) -}}{{- end -}}
{{- $secrets := list $r2Secret -}}
{{- if .copyOnly -}}
{{- range $from, $_ := .copySecrets -}}{{- $secrets = append $secrets (printf "%s-%s-s3" $name $from) -}}{{- end -}}
{{- else -}}
{{- $secrets = append $secrets $garageSecret -}}
{{- end -}}
{{- range $secret := $secrets -}}
{{- if hasKey ($.root.Values.secrets | default dict) $secret -}}{{- fail (printf "factory-library: reserved mirror secret name %s" $secret) -}}{{- end -}}
{{- end -}}
{{- $dest := "R2:$R2_BUCKET" -}}
{{- if .prefix -}}{{- $dest = printf "R2:$R2_BUCKET/%s" .prefix -}}{{- end -}}
{{- $env := list -}}
{{- $plain := dict "R2_BUCKET" .r2Bucket "R2_HOST" (include "factory-library.r2Host" .) "RCLONE_CONFIG_R2_TYPE" "s3" "RCLONE_CONFIG_R2_PROVIDER" "Cloudflare" "RCLONE_CONFIG_R2_REGION" "auto" "RCLONE_CONFIG_R2_FORCE_PATH_STYLE" "true" -}}
{{- if not .copyOnly -}}
{{- $plain = merge $plain (dict "GARAGE_BUCKET" .bucket "RCLONE_CONFIG_GARAGE_TYPE" "s3" "RCLONE_CONFIG_GARAGE_PROVIDER" "Other" "RCLONE_CONFIG_GARAGE_FORCE_PATH_STYLE" "true") -}}
{{- end -}}
{{- range $key, $value := $plain -}}
{{- $env = append $env (dict "name" $key "value" $value) -}}
{{- end -}}
{{- if not .copyOnly -}}
{{- range $key, $field := dict "ACCESS_KEY_ID" "AWS_ACCESS_KEY_ID" "SECRET_ACCESS_KEY" "AWS_SECRET_ACCESS_KEY" "ENDPOINT" "AWS_ENDPOINT_URL" "REGION" "AWS_REGION" -}}
{{- $env = append $env (dict "name" (printf "RCLONE_CONFIG_GARAGE_%s" $key) "valueFrom" (dict "secretKeyRef" (dict "name" $garageSecret "key" $field))) -}}
{{- end -}}
{{- end -}}
{{- range $from, $remote := .copySecrets -}}
{{- $copySecret := printf "%s-%s-s3" $name $from -}}
{{- range $key, $value := dict "TYPE" "s3" "PROVIDER" "Other" "FORCE_PATH_STYLE" "true" -}}
{{- $env = append $env (dict "name" (printf "RCLONE_CONFIG_%s_%s" $remote $key) "value" $value) -}}
{{- end -}}
{{- range $key, $field := dict "ACCESS_KEY_ID" "AWS_ACCESS_KEY_ID" "SECRET_ACCESS_KEY" "AWS_SECRET_ACCESS_KEY" "ENDPOINT" "AWS_ENDPOINT_URL" "REGION" "AWS_REGION" -}}
{{- $env = append $env (dict "name" (printf "RCLONE_CONFIG_%s_%s" $remote $key) "valueFrom" (dict "secretKeyRef" (dict "name" $copySecret "key" $field))) -}}
{{- end -}}
{{- end -}}
{{- range $key, $field := dict "ACCESS_KEY_ID" "access-key-id" "SECRET_ACCESS_KEY" "secret-access-key" "ENDPOINT" "s3-api-endpoint" -}}
{{- $env = append $env (dict "name" (printf "RCLONE_CONFIG_R2_%s" $key) "valueFrom" (dict "secretKeyRef" (dict "name" $r2Secret "key" $field))) -}}
{{- end -}}
{{- $script := "" -}}
{{- if .copyOnly -}}
{{- $script = include "factory-library.copyKeysScript" (dict "copyKeys" .copy "dest" $dest) -}}
{{- else -}}
{{- $script = include "factory-library.mirrorScript" (dict "manifestName" .manifestName "copyKeys" .copy "copyKeysSplit" .copyKeysSplit "dest" $dest "prefix" .prefix "excludePrefixes" .excludePrefixes "retainPrevious" .retainPrevious "repairCacheKey" .repairCacheKey) -}}
{{- end -}}
{{- $workload := dict "kind" "CronJob" "schedule" (.schedule | default "* * * * *") "concurrencyPolicy" "Forbid" "backoffLimit" 1 "image" .image "containerName" "mirror" "resources" (dict "requests" (dict "cpu" "10m" "memory" "64Mi") "limits" (dict "memory" "256Mi")) "command" (list "/bin/sh" "-c" $script) "env" $env "writablePaths" (list (dict "name" "tmp" "mountPath" "/tmp" "sizeLimit" "64Mi")) "network" (dict "egress" (list (dict "peer" "garage" "port" 3900) (dict "peer" "r2-s3" "fqdn" (include "factory-library.r2Host" .) "port" 443))) -}}
{{- if not .copyOnly }}
{{ include "factory-library.bucketSecret" (dict "root" .root "name" $garageSecret "bucket" .bucket "access" "read") }}
{{- end }}
{{- range $from, $remote := .copySecrets }}
{{ include "factory-library.bucketSecret" (dict "root" $.root "name" (printf "%s-%s-s3" $name $from) "bucket" $from "access" "read") }}
{{- end }}
{{ include "factory-library.mirrorAdmission" (dict "root" .root "name" $name "secret" $r2Secret) }}
{{- if .itemPath }}
---
apiVersion: onepassword.com/v1
kind: OnePasswordItem
metadata:
  name: {{ $r2Secret }}
  namespace: {{ .root.Release.Namespace }}
  annotations:
    argocd.argoproj.io/sync-wave: "-2"
type: Opaque
spec:
  itemPath: {{ .itemPath | quote }}
{{- end }}
{{ include "factory-library.cronjob" (dict "root" .root "name" $name "workload" $workload "mirror" true "suspend" (.suspend | default false)) }}
{{- end -}}
