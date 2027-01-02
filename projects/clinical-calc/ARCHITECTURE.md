# Clinical calculators architecture

This project gives clinicians exact dose calculators in a static web page. The
first one calculates weight-based volumes of local anaesthetic. The page has no
server code: a WebAssembly file does each calculation in the browser. Its address
is `https://lacalc.jomcgi.app/`.

```mermaid
flowchart LR
  clinician["clinician (untrusted input)"] -- "types weight and doses" --> page
  subgraph browser ["browser: no request to another origin"]
    page[React page] -- "JSON text" --> wasm[clinical_calc.wasm]
    wasm -- "answer or refusal" --> page
  end
  specs["specs/*.feature"] -- "run by" --> generator[generate_verification_bundle]
  engine[Rust engine] -- "native build" --> generator
  engine -- "wasm32 build" --> wasm
  generator -- "writes if all pass" --> bundle[verification-bundle.json]
  bundle -- "shown on" --> page
  argo[Argo CD] -- "runs on each release" --> job["deploy Job (API token)"]
  job -- "wrangler deploy" --> worker[Cloudflare Worker, files only]
  worker -- "HTML, script, WebAssembly" --> page
```

| Component | Role | Code | Untrusted input | Credentials held |
| --- | --- | --- | --- | --- |
| Engine (`rust`) | Reads, checks, calculates and rounds | `rust/` | Text from the page | none |
| Specifications | The clinical rules as scenarios | `specs/` | none | none |
| Web page (`web`) | Shows the form, the answers and the evidence | `web/` | Text from the clinician | none |
| Deploy Job | Publishes the built site to Cloudflare | `run.sh`, `chart/`, `deploy/` | none | Cloudflare API token |
| Check Job | Compares the public address with the release | `check.mjs`, `chart/` | Answers of the public address | none |

## Engine

The engine reads the request text itself and keeps each clinical value as an
exact fraction. It gives a complete answer or a refusal with a message.
[README.md](README.md) lists its rules and its interface.

**Why.** A binary floating-point number cannot hold 0.1. With exact fractions,
the engine rounds only for the screen: a volume goes down and the used share
goes up.

## Web page

The page has three views. The build writes one HTML file for each, so a static
host needs no rewrite rule. All three load the same script. A click on a link to
a view changes the address with the History API and loads no page, so the case
and the engine stay. The calculator has a **Rules** button. It opens a short
reference in the place of the calculator, with the links to the two other views.

| View | Address | Content |
| --- | --- | --- |
| Calculator | `/` | The form and the remaining volumes |
| Scenarios & formulas | `/docs/` | The scenarios, the formulary, the equations, the safety checks and the sources |
| Rust API | `/docs/api/` | The interfaces, the architecture, the schemas and a worked example. `/docs/` links to it |

The part after `#` names a part of a view, such as `/docs/#bdd-specs`. A link to
a closed part opens it. The page
replaces an old address, such as `#/verification/how`, with the new one.
`web/404.html` is a page without a script for each unknown address.

- **No clinical arithmetic in JavaScript.** `web/src/wasm/bridge.ts` sends the
  text of the form and gets text back. The page prints each number as the engine
  wrote it.
- **The page gives results, not guidance.** It shows the inputs, the results and
  the limits of the model. Anna owns the clinical guidance, so the page has no
  treatment instruction.
- **A test scenario never touches the working case.** "Try in calculator" fills a
  second case. A banner names the scenario and says when a value changed, and
  "Return to my case" shows the working case again. A step of the browser history
  has only the mark `{ mode: "example" }`, and no value of a case. A reload, or a
  confirmed "New case", removes both cases.
- **One function lets a volume on the page.** `deriveDisplayState` in
  `web/src/calculator/state.ts` needs a weight, the answer No or Yes, no open
  form, no open question and an accepted request. "Unknown" is never sent as No.

  ```mermaid
  flowchart LR
    saved[saved weight, answer, doses] -- "toRequest" --> engine[engine.evaluate]
    engine -- "accepted or refused" --> gate{deriveDisplayState}
    open["dose in the form, open question"] --> gate
    gate -- "complete" --> volumes[volumes]
    gate -- "blocked" --> gaps["what is missing, and the limit warning of the saved doses"]
  ```

- **A change of a dose is one step.** The form edits a copy, and the engine checks
  it. Save replaces one dose. Cancel restores the result. Each step that removes
  work asks first, and the focus starts on the answer that keeps the work.
- **A phone shows one pane.** The page has one set of controls, and CSS selects
  the entry, the history or the results below 1000 px. The case summary opens
  each one with one tap.
- **A screen reader hears each change once.** The calculator has one live region.
- **The limits are weight-based only.** The page says above the volumes that no
  fixed adult product limit is applied. Such a limit needs a clinical decision
  first.
- **A failure removes the volumes.** When the engine stops, an error takes the
  place of the view.
- **The evidence is the build output.** `verification-bundle.json` exists only
  when each scenario and each safety rule passed. "Try in calculator" sends the
  input of a scenario to the WebAssembly file.
- **The evidence belongs to the engine.** Vite puts a content hash in the name of
  the WebAssembly file, so a cache cannot pair an old engine with a new page. The
  verification view compares the catalogue of the running engine with the bundle.
  If they differ, it shows a warning and no green result. The catalogue has the
  versions, limits, strengths and schemas. It is not a hash of the code.

`web/BUILD` copies the WebAssembly file, the bundle, the Survey colours and the
fonts from the packages that own them. None of the copies is in git.
`web/public/_headers` has the Content Security Policy. It allows WebAssembly
with `'wasm-unsafe-eval'`, and it allows no inline script or style.

| Test in `//projects/clinical-calc/web` | Proves |
| --- | --- |
| `test` | The bridge and each user flow, on the real WebAssembly file and bundle |
| `browser_test` | The built site in Chromium with the policy: the calculator on eight screen sizes and with 200% text, each address, the links between them and the 404 page, in light and dark, with axe and the page check of the design system |

## Hosting

[wrangler.jsonc](wrangler.jsonc) describes a Cloudflare Worker with static assets
only, as [jomcgi-site](../jomcgi-site/ARCHITECTURE.md) has. No script runs for a
request, and the cluster has no pod for the page. The custom domain
`lacalc.jomcgi.app` has its own DNS record. That record takes precedence over the
`*.jomcgi.app` wildcard record, which goes to the cluster through the tunnel.

Argo CD runs two hook Jobs on each release, and no pod runs between releases.
Both use one image, which has the base and the wrangler CLI of jomcgi-site.

- **`clinical-calc-deploy`** holds the API token and reaches only
  `api.cloudflare.com`.
- **`clinical-calc-check`** runs after it, holds no credential and reaches only
  the public address. A release passes only when that address serves its files.

[README.md](README.md#hosting) has the credential and the rollback.

## Add a calculator

The Rust registry fills the catalogue. The page shows a selector when the
catalogue has more than one calculator. A new calculator also needs a form in
`FORMS` of `web/src/App.tsx`. The address `/docs/api/#new` has the Rust steps.

## Direction

No work is decided and open. The first deployment is live.
