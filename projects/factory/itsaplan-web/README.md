# itsaplan web source

The factory runs the itsaplan Community web app under AGPL-3.0. Its
[corresponding upstream source](https://github.com/croffasia/itsaplan/tree/52f87275434853618e8852085d22461d92c33a83)
is pinned to v1.13.0 in the root Bazel module.

The upstream lockfile includes Next.js 16.4.6, superseding the factory security patch. [The build](build.sh)
then applies [the Agent runs patch](run-phases.patch) and packages the
standalone Next.js output. The patched source and lockfile set the Next.js
build ID. The package uses the image path in its runtime configuration and
disables Next.js Draft Mode credentials. The build fails if upstream adds
Server Actions that require a private encryption key. Build the image with
`bazel build //projects/factory/itsaplan-web:image`.

The run detail reads the issue's factory phases through the authenticated
itsaplan API. It shows a connector phase only for the selected run and
attempt. If the endpoint has no matching phase or the read fails, the
detail displays the native itsaplan status.

Project Agent runs also shows the reviewer queue for linked work items,
with the observed head, scheduler position and observation time.
