# Layer reuse and push size of the container images

Uncompressed application layers and one Go module archive make up most of the uploaded bytes. Shared base layers work for 22 of the 33 images. The findings rank uploaded bytes first and restarts second. All sizes come from the registry on 2026-12-23. An upload counts each amd64 layer that the registry did not have before a push. Savings are estimates until a change lands.

```mermaid
flowchart LR
  Lock[apko.lock.json] -->|package builds| Base[Base layer, gzip]
  Config[apko.yaml] -->|written to etc/apko.json| Base
  Files[Programs and files] -->|tar, no compression| App[Application layers]
  Base -->|first| Image[Image digest]
  App -->|after the base| Image
  Image -->|not in the registry| Push[Push the image]
  Push -->|digest pin| Chart[New chart version, pods restart]
```

The image macros put the base first and the application after it. Every file entry has a fixed owner, mode and time, so a rebuild without an input change gives the same digest. The publisher skips an image when the registry has that digest. On 2026-12-23 one run pushed six images, and the next run pushed none. [Go layer](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/oci/go_image.bzl#L29-L45), [Apko layers](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/oci/apko_image.bzl#L138-L204), [Python layers](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/oci/py3_image.bzl#L51-L82), [Skip decision](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/images/push/push-changed.sh#L183-L207).

## High priority: compress the application layers

`go_image` and the targets that `image_toml.py` generates call `tar` without `compress`. The tools image, the mandoline layer and the `py_image_layer` and `js_image_layer` rules use gzip. Without the module archive and the retired images, 12.9 of 15.3 GB of new layers since 2026-12-15 had no compression. At the average ratio of the table, gzip saves about 8.9 GB of that. [Go layer](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/oci/go_image.bzl#L29-L45), [Generated layer](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/sync/image_toml.py#L566-L574), [Gzip helper](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/image/layer_tar.bzl#L17-L27), [Gzip binary layer](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/mandoline/BUILD#L33-L39).

| Layer | No compression | gzip, level 6 | zstd, level 3 |
| --- | --- | --- | --- |
| Go toolchain of the seeds | 257 MB | 71 MB in 9.7 s | 68 MB in 1.3 s |
| itsaplan web files | 227 MB | 73 MB in 7.8 s | 62 MB in 0.9 s |
| Shared Discord image | 124 MB | 44 MB in 6.1 s | 43 MB in 0.7 s |
| Temporal server | 116 MB | 34 MB in 4.8 s | 32 MB in 0.6 s |
| Broker | 53 MB | 16 MB in 2.2 s | 14 MB in 0.3 s |
| v2 worker | 26 MB | 9 MB in 1.3 s | 9 MB in 0.2 s |

One thread on a hosted runner gave these times. Uploads ran at 17 to 35 MB/s, so gzip takes about as long as the smaller upload saves. Bazel caches the output of an action, and the merge queue builds it before the publish run. zstd is about eight times faster.

The first three layers of the table do not come from these macros. They need their own changes in `toolchain.bzl`, `build.sh` and `connector/image/BUILD`. Compress the Go toolchain in an action, because its repository rule runs again on each new runner. [Toolchain layers](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/harness/claude/toolchain.bzl#L75-L76), [Itsaplan files](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/itsaplan-web/build.sh#L69), [Discord image](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/connector/image/BUILD#L67-L101).

`rules_oci` detects both formats and records them in the manifest. Start with gzip, because each reader supports it. Python 3.13 cannot open a zstd layer with `tarfile`, which the image tests use. [`rules_oci` version](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/MODULE.bazel#L46), [Reader of the layers](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/v2/seeds/claude/seed_image_test.py#L38-L40).

The change gives each image one new digest and restarts its workload once. Two manifests pin a changed digest by hand, so the same PR must update the credential provider and engine gate pins. The first pin restarts atelet on every node. The agent templates also pin the seeds by hand, so they gain nothing until a template changes. [Credential provider pin](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/resources/patches/atelet-image-credentials.yaml#L19), [Gate pin](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/egress-scan/gate/manifests/kustomization.yaml#L18-L23).

**Check.** Require the same uncompressed layer digest before and after the change. Build twice without the cache and require equal compressed digests. Pull one image of each format with containerd and with the agent runtime. Compare the median push of 10 seconds, the pulled bytes and the start time.

## High priority: split the Go module archive of the agent seeds

The `intsec_toolchain` repository rule downloads the 325 modules of `go.mod` and packs them as `goproxy.tar`. This layer has 483 MB, and both agent seeds carry it. From 2026-12-15 to 2026-12-23, all pushes added 38.0 GB of new layers. The archive was 14.2 GB of that in the two seeds. [Archive rule](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/harness/claude/toolchain.bzl#L46-L76), [Claude seed](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/v2/seeds/claude/BUILD#L29-L40), [Codex seed](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/v2/seeds/codex/BUILD#L28-L42).

That volume had two causes. Each seed uploaded the archive 15 times:

- Eight uploads had no changed module, 7.6 GB for both seeds. The archive held a copy of Go's checksum database, which changes with each download. A fix removed that copy on 2026-12-23. [Archive fix](https://github.com/jomcgi-org/homelab/commit/0dd95d2b654ff37a3eb1476ff6651e6639b86e11).
- Seven uploads had a changed module set, 6.5 GB for both seeds. One changed module replaces the complete layer in both images.

Modules are zip files, so gzip saves only 5% and zstd 7%. Give each module above 5 MB its own layer. Put the others into 16 layers by a hash of the module path. A replay of the seven uploads then sends 1.1 GB instead of 6.5 GB. For the 24 `go.mod` changes since 2026-10-17, each seed sends 1.24 GB instead of 7.24 GB.

The seeds then have 44 and 47 layers. The node fetches only the new layers, and atelet still writes one complete root file system for each new seed digest. The repository rule can put the archive files in one `filegroup`, because `oci_image` adds each file of a `tars` label as a layer. Three tests count the layers and read later layers by a fixed index. Derive the number of archive layers from the files. [Root file system](https://github.com/jomcgi-org/substrate/blob/78f4530f5f4bbfd27ec0fe747c2490d10a2e7b69/cmd/atelet/erofs.go#L112-L127), [Claude test](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/v2/seeds/claude/seed_image_test.py#L43-L48), [Codex test](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/v2/seeds/codex/seed_image_test.py#L44-L49), [Harness test](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/harness/claude/harness_image_test.py#L48-L54).

**Check.** Build both seeds. Force a new fetch of `@intsec_toolchain`, build again and require equal digests. Change one small module and require one new archive layer. Build a Go program in the image with the archive as the only proxy. Compare the uploaded bytes of the next five `go.mod` changes with the replay.

## Medium priority: give each program of the shared Discord image a layer

`projects/factory/connector/image` packs eight programs and their web libraries into one layer of 124 MB. One changed program uploads all of them. In 12 measured changes, 36% of the bytes changed. [Discord image](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/connector/image/BUILD#L67-L101).

Put the libraries first and give each program its own `tar`. With gzip, an average change then sends about 16 MB. containerd unpacks each layer above a changed layer again, so put the programs that change most at the end. The cost is eight more layers and one more target for each program.

**Check.** Require the same paths, modes, owners and contents in the merged tree. Change one program and require one new layer. Compare the uploaded bytes of ten image versions with this estimate.

## Medium priority: share one base for each package list

Twelve images share the 4.1 MB `busybox` layer, and five share the 41.6 MB layer of the pinned Ubuntu image `@python_base`. Five `go_image` callers share the distroless base. No image uses the `python3.13` or `static` base. An image with its own lock shares nothing. The landing and itsaplan images install the same packages, and each carries its own 56.1 MB Node base. [Shared bases](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/images/bases/BUILD#L48-L106), [Ubuntu base](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/MODULE.bazel#L524-L534), [Landing packages](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory-landing/apko.yaml#L6-L8), [Itsaplan packages](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/factory/itsaplan-web/apko.yaml#L6-L8).

Add a `nodejs-24` base for these two images. `wolfi_image` already takes the command, environment and directory from its caller. Remove the two unused bases. Nodes then store the Node base once, and three locks fewer need a refresh. The cost is wider impact: one faulty Node update reaches two images. [Image settings](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/tools/oci/wolfi_image.bzl#L72-L110), [Allowed bases](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/bazel/sync/image_toml.py#L19).

The site and code runner images also install the same six packages. Keep the code runner on its own lock, because its template pins each digest. [Site packages](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/jomcgi-site/apko.yaml#L10-L18), [Runner packages](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/gvisor-fork/code-runner/apko.yaml#L6-L12).

**Check.** Start after the first refresh lands, because the two Node locks on main select different builds of 10 packages. Require one base layer digest in both images. Compare each merged file list with main and allow a difference only in `etc/apko.json` and the working directory. Start each image.

## Medium priority: plan the restarts of the weekly lock refresh

A job refreshes every `apko.lock.json` in one PR each Monday, and an agent or person must land it. Without it, locks drift: on main, 31 of the 64 packages in the ten Wolfi locks have more than one build. Main holds six builds of glibc 2.44. The first refresh changed nine locks, which gives 19 of the 33 images a new first layer and a new digest. Each deployed image of these then restarts its workload. [Weekly job](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/renovate/chart/README.md#L8-L11), [Manual landing](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/renovate/chart/README.md#L99-L110).

Two manifests pin the digest of an image that the refresh rebuilds, so the PR cannot pass without a second commit. Exclude the code runner lock in the loop of the job, because that template needs a new name for each digest. The code runner then gets new packages only with a new template. Add the engine gate digest by hand until a chart deploys the gate. [Gate pin](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/egress-scan/gate/manifests/kustomization.yaml#L18-L23), [Template pin](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.yaml#L20), [Template rule](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py#L20-L21), [Lock loop](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/projects/home-cluster/platform/renovate/chart/templates/apko-lock-script.yaml#L73-L82).

Keep one PR for each week and land it when few agents run. One PR for each lock spreads the restarts, but it brings the version drift back.

**Check.** Count the pushed images and restarted pods of the first landing, and record its publish time. Start the job again on the same day and require no change.

## Low priority: split the base layers by package origin

apko can write one layer for each group of packages with its `layering` setting. No `apko.yaml` here sets it. The gzip layers, which include every base, were 4.2 of the 78.3 GB that the December pushes added. The weekly refresh changes most packages at once, so more layers save little. [`rules_apko` version](https://github.com/jomcgi-org/homelab/blob/cbd46e43963ca7a9a9409ed2cd4a99bf9811b9df/MODULE.bazel#L47).

**Check.** After four refreshes, build the Node base of the landing image with `strategy: origin` and `budget: 10` for two consecutive locks. Compare the bytes of its new layers with the single layer.
