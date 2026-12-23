#!/bin/sh
# offsite.sh RCLONE_ARGS: run rclone on the decrypted R2 copies.
# It needs rclone and a signed-in 1Password CLI, and nothing from the cluster:
#   ./offsite.sh lsf --recursive OFFSITE:
#   ./offsite.sh copy "OFFSITE:<object>" .
# GARAGE_KEY_FROM=namespace/name adds the remote GARAGE: port 3900 on this computer,
# with the key from that Secret. README.md, "Restore", copies the files there.
set -eu
field() { op item get factory-r2-offsite-backups --vault k8s-homelab --fields "label=$1" --reveal; }
obscure() { printf '%s' "$1" | rclone --config /dev/null obscure -; }
garage() {
	kubectl -n "${GARAGE_KEY_FROM%/*}" get secret "${GARAGE_KEY_FROM#*/}" -o "jsonpath={.data.$1}" | base64 -d
}

# The key in 1Password works only from the home address. In another place, create
# an Object Read only token for the bucket and set these two variables first.
key=${RCLONE_CONFIG_R2_ACCESS_KEY_ID:-$(field access-key-id)}
secret=${RCLONE_CONFIG_R2_SECRET_ACCESS_KEY:-$(field secret-access-key)}
endpoint=$(field s3-api-endpoint)
password=$(field crypt-password)
salt=$(field crypt-salt)
# rclone accepts an empty password and then decrypts nothing. Without an endpoint, it
# asks Amazon.
: "${key:?}" "${secret:?}" "${endpoint:?}" "${password:?}" "${salt:?}"
password=$(obscure "$password")
salt=$(obscure "$salt")

# chart/backup_mirror_test.py compares these settings with the CronJob's.
export RCLONE_CONFIG_R2_TYPE=s3
export RCLONE_CONFIG_R2_PROVIDER=Cloudflare
export RCLONE_CONFIG_R2_REGION=auto
export RCLONE_CONFIG_R2_FORCE_PATH_STYLE=true
export RCLONE_CONFIG_R2_ACCESS_KEY_ID="$key"
export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="$secret"
export RCLONE_CONFIG_R2_ENDPOINT="$endpoint"
export RCLONE_CONFIG_OFFSITE_TYPE=crypt
export RCLONE_CONFIG_OFFSITE_REMOTE=R2:factory-offsite-backups
export RCLONE_CONFIG_OFFSITE_FILENAME_ENCRYPTION=off
export RCLONE_CONFIG_OFFSITE_PASSWORD="$password"
export RCLONE_CONFIG_OFFSITE_PASSWORD2="$salt"

if [ -n "${GARAGE_KEY_FROM:-}" ]; then
	key=$(garage AWS_ACCESS_KEY_ID)
	secret=$(garage AWS_SECRET_ACCESS_KEY)
	export RCLONE_CONFIG_GARAGE_TYPE=s3
	export RCLONE_CONFIG_GARAGE_PROVIDER=Other
	export RCLONE_CONFIG_GARAGE_REGION=garage
	export RCLONE_CONFIG_GARAGE_FORCE_PATH_STYLE=true
	export RCLONE_CONFIG_GARAGE_ENDPOINT=http://localhost:3900
	export RCLONE_CONFIG_GARAGE_ACCESS_KEY_ID="${key:?}"
	export RCLONE_CONFIG_GARAGE_SECRET_ACCESS_KEY="${secret:?}"
fi
exec rclone --config /dev/null --s3-no-check-bucket "$@"
