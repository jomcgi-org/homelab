# ate-ci-runner documentation architecture

This project publishes the Markdown documents of `jomcgi-org/ate-ci-runner` as a
static site for its users. Bazel builds the pages from one pinned commit. A
Cloudflare Worker serves them at `https://ate-ci-runner.jomcgi.dev/` and runs no
script.

```mermaid
flowchart LR
  docs["ate-ci-runner documents, pinned commit"] -- "Markdown" --> build[build_site.py]
  build -- "Mermaid block" --> mmdr[mmdr]
  mmdr -- "SVG and layout" --> build
  tokens[Survey tokens and fonts] -- "colours and type" --> build
  build -- "dist/" --> image[Job image]
  argo[Argo CD] -- "runs on each release" --> job["deploy Job (API token)"]
  image -- "files" --> job
  job -- "wrangler deploy" --> worker[Cloudflare Worker, files only]
  reader["reader (untrusted)"] -- "HTTPS request" --> worker
  check[check Job] -- "compares with dist/" --> worker
```

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| Site build (`site`) | Makes the pages, the diagrams and the response headers | `site/` | The documents of the pinned commit | none |
| Cloudflare Worker | Serves the files | `wrangler.jsonc` | Requests from the internet | none |
| Deploy Job | Publishes the built site to Cloudflare | `run.sh`, `chart/`, `deploy/` | none | Cloudflare API token |
| Check Job | Compares the public address with the release | `check.mjs`, `chart/` | Answers of the public address | none |

## Site build

`MODULE.bazel` pins the commit and the hash of its archive. The build uses only
tools that the repository already pins: markdown-it-py for Markdown and mmdr for
diagrams.

- **Links.** A link to a document of the site becomes a link to its page.
  Each other path becomes a link to the file on GitHub. A heading has the id that
  GitHub gives it. The build stops on a link to a page or a heading that does not
  exist.
- **No HTML from a document.** Raw HTML in a document shows as text. The build
  refuses a link with a scheme other than `https`, `http` or `mailto`.
- **No script and no inline style.** The Content Security Policy in `_headers`
  starts from `default-src 'none'` and allows only the styles and the fonts of
  the site, and images of the site or in `data:`. This control is designed until
  the first release is live.
- **Navigation.** The header stays in view below 1440 px. It has two native
  disclosures, **Docs** and **On this page**, because a link into a long page
  starts far from the top. Without a script, a choice in **On this page** does not
  close its panel. So the heading stops below the open panel.
- **Width.** The list of pages stands beside the text from 1024 px, and the list
  of headings from 1440 px. A wider window never has a narrower text column.
- **Tables.** At 640 px or less, each row is a block, and each cell shows the name
  of its column. The build writes that name in `data-label`. ARIA roles keep the
  table for a screen reader.
- **Look.** The colours are the roles of
  [the design system](../shared/design-system/README.md), which follow the light
  or dark setting of the browser. The name of the stylesheet has a hash of its
  content.

**Why.** The documents stay in the repository that they describe, and a reader on
GitHub sees the same text. The pin makes each release reproducible: a push to
`ate-ci-runner` cannot change the site.

## Diagrams

mmdr can put the label of an edge behind a node, and the result depends on the
direction and the spacing. So `site/diagrams.py` draws each diagram in 18
layouts and keeps the best one:

```mermaid
flowchart LR
  block[Mermaid block] -- "18 layouts" --> mmdr[mmdr]
  mmdr -- "positions" --> rank{"each label in view?"}
  rank -- "no layout" --> stop[build stops]
  rank -- "best layout" --> roles[colours become token roles]
  roles -- "inline SVG" --> page[page]
```

The best layout fits the text column, and each label stands near its own line. A
flowchart can change from left-to-right to top-to-bottom. Where a line runs along
the edge of a node, the build moves it away, because the node hides its arrow. A
drawing keeps its size on a phone and scrolls in its frame. Where it does not fit,
its caption says so. Only the build knows the width of a drawing, so the build
adds that rule to the stylesheet. Below the drawing, "Mermaid source" shows the
Mermaid block.

**Why.** A diagram in the browser needs Mermaid, which is a script. mmdr already
draws the diagrams that Bosun posts in Discord, and it needs no browser in the
build.

## Hosting

The Worker has static assets only, as
[clinical-calc](../clinical-calc/ARCHITECTURE.md) has. Argo CD runs two hook Jobs
on each release, and no pod runs between releases. Both use one image, which has
the base and the wrangler CLI of [jomcgi-site](../jomcgi-site/ARCHITECTURE.md).

- **`ate-ci-runner-docs-deploy`** holds the API token and can reach only
  `api.cloudflare.com`.
- **`ate-ci-runner-docs-check`** runs after it, holds no credential and can reach
  only the public address. A release passes only when that address serves its
  files.

The deploy Job shares `jomcgi-site-cloudflare` with `jomcgi-site`, because both
Workers deploy from this repository into the zone `jomcgi.dev`.
[onepassword/admission.yaml](../home-cluster/platform/onepassword/admission.yaml)
assigns only `jomcgi-site-cloudflare` and `ghcr-read-permissions` to namespace
`ate-ci-runner-docs`; the binding runs with `Warn` and `Audit` actions. The
network policies and the admission entry are designed until the first sync.

[README.md](README.md#hosting) has the credential and the rollback.

## Direction

No work is decided and open.
