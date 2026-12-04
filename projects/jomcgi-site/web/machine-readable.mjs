// Ported from the hub public routes. Build-time only; post bodies never enter a browser bundle.
import { LOCATION, PUBLIC_BASE } from "./hub/src/lib/public/seo.js";
import { manifest } from "./hub/src/lib/manifest.js";

// Policy: allow everything (training and retrieval bots alike). The public CV
// content is published intentionally; the goal is maximum discoverability for
// AI-assisted candidate research. Except /slop which is unlisted draft content.
const BODY = `User-agent: *
Allow: /
Disallow: /slop

Sitemap: ${PUBLIC_BASE}/sitemap.xml
`;

export function robots() {
  return BODY;
}

// /llms.txt (llmstxt.org convention): a markdown digest an LLM can read to
// understand who this is and what to cite, without scraping every page. Kept
// terse and factual; the canonical detail lives on the linked pages.
const INTRO = `# Joe McGinley

> Senior Platform Engineer at Semgrep, based in ${LOCATION.short}. Runs Kubernetes hands-on from ingress to eBPF: controllers, CRDs, observability, and per-customer cost attribution, across AWS and GCP. Currently open to senior platform / infrastructure / reliability roles.

## Profile

- Role: Senior Platform Engineer @ Semgrep (May 2025 to present)
- Focus: Kubernetes, platform engineering, eBPF, observability (OpenTelemetry), reliability, distributed systems
- Cloud: AWS / EKS and Google Cloud / GKE
- Location: ${LOCATION.short}, ${LOCATION.country}

## Pages

- [CV](${PUBLIC_BASE}/cv): full work history and project case studies
- [Home](${PUBLIC_BASE}/): overview and homelab status
- [Homelab](${PUBLIC_BASE}/homelab): what runs, how a threat is contained, and where to read more

## Scotland connector

- [Scotland connector](${PUBLIC_BASE}/scotland): free, read-only MCP server and REST API for planning and checking Scottish trips. \`plan\` takes a point and up to seven days and returns, for each day, the Walkhighlands walks that fit the weather and the best road-accessible dark-sky sites for the night, each with a go or marginal verdict and its reason, or a note saying why nothing suits. \`check\` takes named walks on dates or points on nights and says whether each is on (go, marginal, no, or unknown past the hourly forecast), when, and what else suits. Pass coordinates; no sign-up or key.
- MCP endpoint: https://scotland-mcp.jomcgi.dev/mcp (Streamable HTTP, tools with published data: \`plan\`, \`check\`, \`light\` and \`outlook\`)
- Data sources: MET Norway, Copernicus CERRA, OpenStreetMap, Natural Earth, Walkhighlands, Met Office weather warnings (Met Office website terms of use (RSS)), Met Office UKV (CC BY-SA 4.0), OS Open Names and OS Boundary-Line (Open Government Licence v3.0).
- Claude Code plugin: \`claude plugin marketplace add ${PUBLIC_BASE}/scotland/marketplace.json\`, then \`claude plugin install scotland@jomcgi\`
- [OpenAPI spec](https://scotland-mcp.jomcgi.dev/v1/openapi.json): the REST contract
- [Method](https://scotland-mcp.jomcgi.dev/v1/method): how verdicts are decided, and the data sources to credit
- [Privacy](${PUBLIC_BASE}/scotland/privacy), [terms](${PUBLIC_BASE}/scotland/terms) and [support](${PUBLIC_BASE}/scotland/support)
`;

const ELSEWHERE = `## Elsewhere

- LinkedIn: https://www.linkedin.com/in/jomcgi/
- GitHub: https://github.com/jomcgi
- Email: joe@jomcgi.dev
`;

export function llms(posts) {
  const blog = posts.length
    ? `\n## Blog\n\n${[...posts]
        .sort(
          (a, b) =>
            b.date.localeCompare(a.date) || a.slug.localeCompare(b.slug),
        )
        .map(
          ({ slug, title, summary }) =>
            `- [${title}](${PUBLIC_BASE}/blog/${slug}): ${summary}`,
        )
        .join("\n")}\n\n`
    : "\n";
  const body = `${INTRO}${blog}${ELSEWHERE}`;

  return body;
}

export function webmanifest() {
  return manifest("jomcgi.dev", "jomcgi");
}

function xml(value) {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

export function atom(posts) {
  const published = posts
    .filter((post) => post.published !== false)
    .sort(
      (a, b) => b.date.localeCompare(a.date) || a.slug.localeCompare(b.slug),
    );
  const blog = PUBLIC_BASE + "/blog";
  const entries = published.map(({ slug, date, title, summary }) => {
    const url = blog + "/" + encodeURIComponent(slug);
    return `  <entry>
    <id>${url}</id>
    <title>${xml(title)}</title>
    <link href="${url}" />
    <updated>${new Date(date).toISOString()}</updated>
    <summary>${xml(summary)}</summary>
  </entry>`;
  });
  return `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Joe McGinley’s Blog</title>
  <author><name>Joe McGinley</name></author>
  <id>${blog}/atom.xml</id>
  <link rel="self" href="${blog}/atom.xml" />
  <link href="${blog}" />
  <updated>${new Date(published[0]?.date ?? 0).toISOString()}</updated>
${entries.join("\n")}
</feed>
`;
}
