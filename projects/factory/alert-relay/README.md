# Alert relay image

HOME-335 criterion 4 requires the alert-relay image to build in CI.
On pull requests and merge-queue candidates, the required `pr-checks` job runs
`bazel build //bazel/images:push_all --config=ci`. The job log records the
result of this build for the commit under review. See the
[CI workflow](../../../buildbuddy.yaml).

The [image index](../../../bazel/images/BUILD) includes
`//projects/factory/alert-relay/image:image.push` in `push_all`.
Building that target packages the Linux amd64 Go binary at
`/usr/local/bin/alert-relay` in the apko image. See the
[image target](image/BUILD) and [entrypoint](image/apko.yaml).

To check this criterion for the relay alone, run
`bazel test //projects/factory/alert-relay/image:image_build_test --config=ci`.
This test depends directly on the final OCI image.

## Discord delivery

The relay tries every alert in a batch. On HTTP 429 it retries the same
message up to three times, waiting for Retry-After (capped at 10 seconds,
with a one-second fallback). If any delivery still fails, the relay returns
502 so Alertmanager can retry the batch.

After Discord confirms delivery, the relay remembers the fingerprint, status
and start time for 15 minutes. Matching alerts are skipped during that window.
Alerts without a fingerprint are always sent. The cache is local to each
process and starts empty after a restart. A lost Discord acknowledgement can
therefore still result in a duplicate.

GET /metrics exposes alert_relay_deliveries_total by outcome (delivered,
failed or skipped), counted once per alert in each incoming batch.
