# Clinical calculators

An exact calculation engine for clinical calculators, and a static web page for
it. The first calculator is the local anaesthetic dosing calculator. An earlier
version is live today at `lacalc.awilkinson.org.uk`. Argo CD deploys this version
to Cloudflare: see [Hosting](#hosting). Design and reasons:
[ARCHITECTURE.md](ARCHITECTURE.md).

| Address | Page |
| --- | --- |
| `https://lacalc.jomcgi.app/` | The calculator |
| `https://lacalc.jomcgi.app/docs/` | The scenarios, the formulary, the equations, the formal proofs and the safety checks |
| `https://lacalc.jomcgi.app/docs/api/` | The Rust API and the architecture |

```mermaid
flowchart LR
  specs["specs/*.feature"] -->|every scenario| gen[generate_verification_bundle]
  src["rust/src, exact fractions"] -->|native build| gen
  src -->|wasm32 build| wasm[clinical_calc.wasm]
  src -->|source lock| drift[spec_drift_test]
  lean["lean/, a model of the engine"] -->|nine theorems| proof[proof-certificate.json]
  proof -->|checked by| gen
  lean --> diff[lean_wasm_differential_test]
  wasm -->|same answers?| diff
  gen -->|all passed| bundle[verification-bundle.json]
  wasm --> smoke[wasm_smoke_test]
  bundle -->|same answers?| smoke
  wasm -->|calculates in| site[web/dist]
  bundle -->|shown on| site
```

| Path | Content |
| --- | --- |
| [specs](specs/) | The clinical rules as plain-English scenarios. Start here to review or change a rule |
| [rust/src/local_anaesthetic.rs](rust/src/local_anaesthetic.rs) | The UK formulary, the calculation, the warnings and the sources |
| [rust/src/local_anaesthetic.schema.json](rust/src/local_anaesthetic.schema.json) | JSON Schema of the request and the result |
| [rust/src/engine.rs](rust/src/engine.rs) | The `ClinicalCalculator` trait and the registry |
| [rust/src/invariants.rs](rust/src/invariants.rs) | Eight safety rules, each checked over a fixed set of cases |
| [lean](lean/) | The Lean 4 model of the calculator, its nine theorems and the lock on the Rust source |
| [rust/src/wasm_abi.rs](rust/src/wasm_abi.rs) | The WebAssembly functions |
| [rust/tests/new_calculator_example.rs](rust/tests/new_calculator_example.rs) | A small calculator to copy as a start |
| [wrangler.jsonc](wrangler.jsonc) | The Cloudflare Worker that serves `web/dist` |
| [run.sh](run.sh) and [check.mjs](check.mjs) | The deploy, and the check of the public address after it |
| [chart](chart/) and [deploy](deploy/) | The two Argo CD Jobs, and the Application |
| [web/src](web/src/) | The page: the calculator, the verification and the Rust reference |

## Rules of the engine

- Every clinical value is an exact fraction of two 128-bit integers. A test
  fails if a floating-point type or literal is in the source.
- A volume is rounded down and the used percentage is rounded up, both to two
  decimal places.
- The limits are weight-based (mg/kg) only. The engine does not enforce a fixed
  adult limit of the product information, and the page says so above the volumes.
- At 100% or more of the maximum dose, every drug at every strength shows
  `0.00`. The result compares the exact share, not the rounded percentage:

  | Exact share used | `limit_status` | `max_dose_reached` | `max_dose_exceeded` |
  | --- | --- | --- | --- |
  | Less than 1 | `below_limit` | `false` | `false` |
  | Exactly 1 | `at_limit` | `true` | `false` |
  | Greater than 1 | `exceeded` | `true` | `true` |

- A Rust caller cannot use its own `Drug`: `calculate` refuses one that differs
  from `FORMULARY`.
- A request with an unknown field, a duplicate key or an impossible history is
  refused. A misspelt `prior_doses` cannot look like a patient with no dose.
- The crate has no external dependency.

## What the evidence covers

| Evidence | Subject | Inputs |
| --- | --- | --- |
| Lean 4 proofs | The Lean model of the calculator (`leanchecker` kernel replay and locked theorem types) | Every input that meets the conditions of the theorem |
| Scenarios | The Rust engine and `clinical_calc.wasm` | The examples in `specs/` |
| Invariants | The Rust engine | A fixed set of cases, which the bundle counts |
| `lean_wasm_differential_test` | The Lean model against `clinical_calc.wasm` (volumes, masses, shares, percentages, limit status and refusal codes) | Each scenario, and a fixed set of boundary inputs |
| `spec_drift_test` | Non-test tokens and anchored items of `rational.rs` and `local_anaesthetic.rs` | No input: it compares the two files with a lock |

No proof covers the Rust source or the WebAssembly file. The differential test
checks that they agree with the model on its inputs. `spec_drift_test` fails on
any non-test edit to `rational.rs` or `local_anaesthetic.rs`, until someone
reviews the model and updates the lock.

## Targets

| Target in `//projects/clinical-calc/rust` | Result |
| --- | --- |
| `clinical_calc_wasm` | `clinical_calc.wasm`, with no imports |
| `verification_bundle` | `verification-bundle.json`. The build fails if a scenario, an invariant or the proof certificate fails |
| `unit_test`, `bdd_test`, `invariants_test`, `new_calculator_example_test` | Native tests |
| `fuzz_test` | Seeded pseudo-random JSON, fractions and requests, checking round-trips, limits and panic-freedom |
| `wasm_build_test`, `wasm_smoke_test` | The WebAssembly build, and its answers against the bundle |

| Target in `//projects/clinical-calc/lean` | Result |
| --- | --- |
| `proof_certificate` | `proof-certificate.json`: the theorems, the axioms of each one and the hashes of the Lean files |
| `proofs_test` | The same proofs as a test. It fails on `sorry` or an axiom that is not allowed |
| `lean_wasm_differential_test` | The answers of the Lean model against those of `clinical_calc.wasm` |
| `spec_drift_test`, `spec_drift_unit_test` | The lock on the Rust source, and the tests of its reader |

| Target in `//projects/clinical-calc/web` | Result |
| --- | --- |
| `build` | `dist/`, the complete static site |
| `test`, `typecheck` | The page on the real WebAssembly file and bundle, in Vitest |
| `browser_test` | The built site in Chromium, with axe and the production policy |

| Target in `//projects/clinical-calc` | Result |
| --- | --- |
| `image` | The image of both Jobs: the site, the wrangler CLI and the check |
| `run_test`, `check_test` | `run.sh` with a stub wrangler, and `check.mjs` against a local server with one fault at a time |
| `chart:clinical_calc_chart_test`, `deploy:template_test` | The rendered Jobs, Secrets and network policies |

Run them with `ci test -- //projects/clinical-calc/...`.

## Work on the page

Bazel makes the WebAssembly file, the bundle, the colours and the fonts. Copy
them into `web/`, where git ignores them. Then start Vite. Do not run Bazel on
a cluster node: there, use only `ci test`.

```bash
./bazel/sync/sync-all.sh   # from the repository root
bazel build //projects/clinical-calc/web:inputs
pnpm install
cd projects/clinical-calc/web
pnpm run inputs            # copies from bazel-bin
pnpm run dev
```

Copy the inputs again after a change in `rust/`, `lean/` or `specs/`.
`pnpm run test` runs the Vitest tests on the copies. For the browser test, run
`pnpm run build` and then `pnpm run test:browser`.

## Hosting

[wrangler.jsonc](wrangler.jsonc) describes a Cloudflare Worker with static
assets only. Cloudflare serves the files of `web/dist` and runs no script, so
the cluster needs no pod. `lacalc.jomcgi.app` is a custom domain of the Worker.
Its own DNS record takes precedence over the `*.jomcgi.app` wildcard record of
the tunnel.

```mermaid
flowchart LR
  main[merge to main] -->|"CI publishes image and chart"| pin[targetRevision]
  pin -->|"Argo CD syncs"| deploy["clinical-calc-deploy (Sync)"]
  deploy -->|wrangler deploy| worker[Worker clinical-calc]
  deploy -->|then| check["clinical-calc-check (PostSync)"]
  check -->|HTTPS| worker
```

A change to the site makes a new image and a new chart version. CI writes the
version to [deploy/application.yaml](deploy/application.yaml), and Argo CD syncs
it. The ConfigMap `clinical-calc-release` holds the chart version, the host and
the image digest. Argo CD does not compare hooks, so this ConfigMap makes each
release a sync.

The check asks for the three addresses, the WebAssembly file, the redirect of
`/docs` and an unknown address. It compares the files with those of the image, so
an old release fails. It repeats for 5 minutes, because a deploy takes time to
reach each Cloudflare location. A failure of either Job fails the sync, and Argo
CD tries again.

**Credential.** The deploy Job reads the 1Password item
`jomcgi-app-cloudflare` in the vault `k8s-homelab`:

| Field | Value |
| --- | --- |
| `api-token` | A Cloudflare API token with the permissions of the jomcgi-site deploy token, for zone `jomcgi.app` |
| `account-id` | The ID of the Cloudflare account that has the zone |

The item must exist before the first sync. Without it, the deploy Job cannot
start and the address does not change.

**Rollback.** Lower `targetRevision` to an earlier chart version in a pull
request. The next sync deploys the site of that version.

## WebAssembly interface

| Function | Result |
| --- | --- |
| `wasm_api_version()` | `1` |
| `wasm_alloc(len)`, `wasm_dealloc(ptr, len)` | Memory for a request |
| `wasm_catalog_json()` | Every calculator with its metadata, formulary and schemas |
| `wasm_evaluate_json(id_ptr, id_len, input_ptr, input_len)` | `{"ok":true,"result":…}` or `{"ok":false,"error":{"code","field","message"}}` |

An id or an input has at most 64 KiB. The page checks this before it calls
`wasm_alloc`.

A JSON result is a packed `u64`, `(pointer << 32) | length`. The caller frees it
with `wasm_dealloc`. [wasm_smoke_test.mjs](rust/tests/wasm_smoke_test.mjs) has a
complete client in JavaScript.

## Change a clinical rule

1. Change the scenario in `specs/` and agree it with a clinician.
2. Change the formulary in `local_anaesthetic.rs`.
3. Change `EXPECTED_LIMITS` in `invariants.rs`. It repeats the limits so that a
   change in one place fails.
4. Raise `version` in the calculator metadata.
5. Make the same change in `lean/ClinicalCalc/LocalAnaesthetic.lean`. Correct
   each proof that fails.
6. Compare the Rust change with the model. Then run
   `python3 projects/clinical-calc/lean/spec_drift.py lock`.
