# Off-cluster R2 backup mirror

Copy-only daily mirror of the four platform Garage backup buckets
(`factory-db-backups`, `temporal-db-backups`, `authentik-pg-backups`,
`home-assistant-backups`) into a private Cloudflare R2 bucket.

The job runs `rclone copy` and never runs `sync`, `delete`, or `purge`, so a
compromised cluster pod cannot erase historical archives in R2. Retention is
enforced on the Cloudflare R2 bucket via a bucket lifecycle rule under separate
Cloudflare admin credentials.

## Activation

The Application ships staged off (`suspend: true`, `onepassword.enabled: false`).
Before activating:

1. In Cloudflare R2, create private bucket `factory-offsite-backups` with a
   lifecycle rule expiring old objects (for example 30 days) and no public
   domain or r2.dev access.
2. Create a scoped R2 API token restricted to bucket `factory-offsite-backups`
   (Object Read & Write, with Client IP Address Filtering matching the home
   egress IPv4 address).
3. In 1Password vault `k8s-homelab`, create item `factory-r2-offsite-backups`
   with fields `access-key-id`, `secret-access-key`, and `s3-api-endpoint`
   (`https://7c56b458cd657d96b095c63d181c051f.r2.cloudflarestorage.com`).
4. Flip `onepassword.enabled: true` and `suspend: false` in `chart/values.yaml`
   through a reviewed PR, then trigger one manual Job (`kubectl -n backup-mirror
   create job --from=cronjob/backup-mirror manual-1`) and verify all four
   prefixes (`factory-db/`, `temporal-db/`, `authentik-pg/`, `home-assistant/`)
   populate in R2.
