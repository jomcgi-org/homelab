# ate-ci-runner documentation

The static documentation site of
[`jomcgi-org/ate-ci-runner`](https://github.com/jomcgi-org/ate-ci-runner) at
`https://ate-ci-runner.jomcgi.dev/`. Argo CD deploys it to Cloudflare: see
[Hosting](#hosting). Design and reasons: [ARCHITECTURE.md](ARCHITECTURE.md).

| Address | Markdown file in `ate-ci-runner` |
| --- | --- |
| `/` | [README.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/README.md) |
| `/architecture/` | [ARCHITECTURE.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/ARCHITECTURE.md) |
| `/security/` | [SECURITY.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/SECURITY.md) |
| `/cli/` | [docs/cli.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/cli.md) |
| `/providers/` | [docs/providers.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/providers.md) |
| `/api/` | [docs/api.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/api.md) |
| `/performance/` | [docs/performance.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/performance.md) |
| `/multi-repo/` | [docs/multi-repo.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/multi-repo.md) |

| Path | Content |
| --- | --- |
| [site/build_site.py](site/build_site.py) | The pages, the links, the response headers and the sitemap |
| [site/diagrams.py](site/diagrams.py) | Each Mermaid block as an inline SVG |
| [site/style.css](site/style.css) | The layout and the type. The colours come from the design system |
| [wrangler.jsonc](wrangler.jsonc) | The Cloudflare Worker that serves the site |
| [run.sh](run.sh) and [check.mjs](check.mjs) | The deploy, and the check of the public address after it |
| [chart](chart/) and [deploy](deploy/) | The two Argo CD Jobs, and the Application |

## Quickstart

```bash
CI_TEST_BACKEND=bb ci test -- //projects/ate-ci-runner-docs/...   # build and test, hosted
```

To read the site on a workstation that is not a cluster node:

```bash
./bazel/sync/sync-all.sh   # from the repository root
bazel build //projects/ate-ci-runner-docs/site:build
python3 -m http.server -d bazel-bin/projects/ate-ci-runner-docs/site/dist 8000
```

| Target in `//projects/ate-ci-runner-docs` | Result |
| --- | --- |
| `site:build` | `dist/`, each file that Cloudflare serves |
| `site:site_test` | The link rules, the diagrams of the pinned documents, and each link, header and page of the built site |
| `image` | The image of both Jobs: the site, the wrangler CLI and the check |
| `run_test`, `check_test` | `run.sh` with a stub wrangler, and `check.mjs` against a local server with one fault at a time |
| `chart:ate_ci_runner_docs_chart_test`, `deploy:template_test` | The rendered Jobs, Secrets and network policies |

## Publish newer text

The site does not follow `main` of `ate-ci-runner`. `MODULE.bazel` pins one
commit.

1. Find `ate_ci_runner_docs_src` in `MODULE.bazel`.
2. Change the commit in `urls` and in `strip_prefix`.
3. Change `sha256` to the hash of the new archive.
4. Run the tests of the Quickstart.

The page `/api/` needs no other change: the build includes it when the pinned
commit has [docs/api.md](https://github.com/jomcgi-org/ate-ci-runner/blob/main/docs/api.md).

To add a page, add a row to `PAGES` in `site/build_site.py`. Add its route to
`ROUTES` in `check.mjs`, `check_test.mjs` and `site/site_test.py`.

| The build stops with | Cause | Fix |
| --- | --- | --- |
| `broken links` | A link names a page or a heading that does not exist | Correct the document in `ate-ci-runner` |
| `mmdr failed` | The renderer cannot read a Mermaid block | Simplify the block, with one edge on each line |
| `each layout hides a label` | The renderer finds no layout that shows each label | Shorten the labels, or split the diagram |
| `the site has no images yet` | A document has an image | Add images to `site/build_site.py` |

## Hosting

[wrangler.jsonc](wrangler.jsonc) describes a Cloudflare Worker with static
assets only. Cloudflare runs no script for a request, and the cluster runs no
pod for the site. `ate-ci-runner.jomcgi.dev` is a custom domain of the Worker.

```mermaid
flowchart LR
  main[merge to main] -->|"CI publishes image and chart"| pin[targetRevision]
  pin -->|"Argo CD syncs"| deploy["ate-ci-runner-docs-deploy (Sync)"]
  deploy -->|wrangler deploy| worker[Worker ate-ci-runner-docs]
  deploy -->|then| check["ate-ci-runner-docs-check (PostSync)"]
  check -->|HTTPS| worker
```

A change to the site makes a new image and a new chart version. CI writes the
version to [deploy/application.yaml](deploy/application.yaml), and Argo CD syncs
it. The ConfigMap `ate-ci-runner-docs-release` holds the chart version, the host
and the image digest. Argo CD does not compare hooks, so this ConfigMap makes
each release a sync.

The check asks for each page of the build, the stylesheet, the redirect of
`/architecture` and an unknown address. It compares them with the files of the
image, so an old release fails. It repeats for 5 minutes, because a deploy takes
time to reach each Cloudflare location. A failure of either Job fails the sync,
and Argo CD tries again.

**Credential.** The deploy Job reads the 1Password item `jomcgi-site-cloudflare`
in the vault `k8s-homelab`. It is the item of
[jomcgi-site](../jomcgi-site/README.md#deploy), with the fields `api-token` and
`account-id`. Its token covers the zone `jomcgi.dev`. A rotation of the token
changes both sites.

**Rollback.** Lower `targetRevision` to an earlier chart version in a pull
request. The next sync deploys the site of that version.
