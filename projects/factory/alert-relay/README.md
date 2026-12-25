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
[image manifest](image/image.toml).

To check this criterion for the relay alone, run
`bazel test //projects/factory/alert-relay/image:image_build_test --config=ci`.
This test depends directly on the final OCI image.

## Discord delivery

The relay tries every alert in a batch. On HTTP 429 it retries the same
message up to three times, waiting for Retry-After (capped at 10 seconds,
with a one-second fallback). If any delivery still fails, the relay returns
502 so Alertmanager can retry the batch.

Alertmanager sends a whole group again when one alert of the group changes. The
relay therefore remembers the last state of each alert that Discord accepted, by
fingerprint and start time, for 11.5 hours. In that window it skips the alert
while the state is the same. An alert that fires again after its end is posted
again.

The window is shorter than the `repeat_interval` of 12 hours, so a reminder
still posts. If the group changes late in the window, the next reminder comes
about 23.5 hours after the last post.

Alerts without a fingerprint are always sent. The cache is local to each process
and starts empty after a restart. A lost Discord acknowledgement can therefore
still result in a duplicate.

GET /metrics exposes alert_relay_deliveries_total by outcome (delivered,
failed or skipped), counted once per alert in each incoming batch and once per
notice of a Prometheus outage.

## Graph

An alert whose rule has the annotation `graph` posts with an image of the last
six hours of that query. If the image fails, the alert posts without it. Two
optional annotations describe the values:

| Annotation | Effect | Without it |
| --- | --- | --- |
| `graph_title` | The title of the image | The label `alertname` |
| `graph_unit` | A short unit after each value, such as `%` or `s` | Numbers only |

The image shows the highest, the lowest and the last value, the start of the
alert and the `threshold` of the rule. The thick line in the focal hue is the
series that shares the most labels with the alert. With more than three series,
the others are grey, and the key gives their count. The label of the threshold
stands at the end of its line that fewer lines cross.

The image has two pixels for each unit of its layout, because a phone shows it
at half of its size. Its ground is white, because Discord shows one image on its
light and dark themes.

`roles.json` is a copy of `tokens/survey/tokens.flat.json` in
`projects/shared/design-system/`. A test fails when the two files differ. To
update the copy, copy that file over it. A new colour changes the images in
`testdata/`: the golden test prints each new image as base64.

## Prometheus outages

No rule can fire while Prometheus is down, so the relay watches it. The relay
polls Prometheus once a minute:

| Polls | Discord |
| --- | --- |
| 10 of the last 20 failed | 🔴 `No answer from Prometheus`, again every 12 hours |
| At most 5 of the last 20 failed after that | 🟢 the same title with the length of the outage |

A short restart of Prometheus is therefore not reported. A crash loop that is
down for half of the time or more is one outage, as long as it is never up for 15
minutes.

A minute in which the relay was off counts as a failed poll. If Prometheus
answers when the relay is back, only the 🟢 is posted. That 🟢 can also mean that
only the relay was off. For this the relay writes each poll to the file
`-outage-file`. The chart puts the file on an `emptyDir`, so it survives a restart
of the container. A new pod starts without it.

Alertmanager resolves an alert when Prometheus stops sending it, usually after 4
minutes. An end in an outage, or up to 4 minutes after it, therefore does not
show a recovery. The relay posts it in grey as `state unknown`. Here an outage
starts at two failed polls that are at most 4 minutes apart, or at a failed first
poll of a new pod. If the condition is still true, the alert fires again, at the
latest after its `for` time.

The end of `CPURequestAboveUse` can still show 🟢 after an outage. Its rule runs
once an hour, and such an alert stays for four intervals.
