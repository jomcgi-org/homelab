# Clinical calculators

An exact calculation engine for clinical calculators, and a static web page for
it. The first calculator is the local anaesthetic dosing calculator. An earlier
version is live today at `lacalc.awilkinson.org.uk`. This version has no
deployment yet: see [Hosting](#hosting). Design and reasons:
[ARCHITECTURE.md](ARCHITECTURE.md).

| Address | Page |
| --- | --- |
| `https://lacalc.jomcgi.app/` | The calculator |
| `https://lacalc.jomcgi.app/docs/` | How it works, the scenarios and the safety checks |
| `https://lacalc.jomcgi.app/docs/api/` | The Rust API and the architecture |

```mermaid
flowchart LR
  specs["specs/*.feature"] -->|every scenario| gen[generate_verification_bundle]
  src["rust/src, exact fractions"] -->|native build| gen
  src -->|wasm32 build| wasm[clinical_calc.wasm]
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
| [rust/src/wasm_abi.rs](rust/src/wasm_abi.rs) | The WebAssembly functions |
| [rust/tests/new_calculator_example.rs](rust/tests/new_calculator_example.rs) | A small calculator to copy as a start |
| [wrangler.jsonc](wrangler.jsonc) | The Cloudflare Worker that serves `web/dist` |
| [web/src](web/src/) | The page: the calculator, the verification and the Rust reference |

## Rules of the engine

- Every clinical value is an exact fraction of two 128-bit integers. A test
  fails if a floating-point type or literal is in the source.
- A volume is rounded down and the used percentage is rounded up, both to two
  decimal places.
- The limits are weight-based (mg/kg) only. The engine does not enforce a fixed
  adult limit of the product information, and the page says so beside the volumes.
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

The invariants are systematic tests over a finite set of cases. They are not a
mathematical proof for every input.

## Targets

| Target in `//projects/clinical-calc/rust` | Result |
| --- | --- |
| `clinical_calc_wasm` | `clinical_calc.wasm`, with no imports |
| `verification_bundle` | `verification-bundle.json`. The build fails if a scenario or an invariant fails |
| `unit_test`, `bdd_test`, `invariants_test`, `new_calculator_example_test` | Native tests |
| `wasm_build_test`, `wasm_smoke_test` | The WebAssembly build, and its answers against the bundle |

| Target in `//projects/clinical-calc/web` | Result |
| --- | --- |
| `build` | `dist/`, the complete static site |
| `test`, `typecheck` | The page on the real WebAssembly file and bundle, in Vitest |
| `browser_test` | The built site in Chromium, with axe and the production policy |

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

Copy the inputs again after a change in `rust/` or `specs/`. `pnpm run test`
runs the Vitest tests on the copies. For the browser test, run `pnpm run build`
and then `pnpm run test:browser`.

## Hosting

[wrangler.jsonc](wrangler.jsonc) describes a Cloudflare Worker with static
assets only. Cloudflare serves the files of `web/dist` and runs no script, so
the cluster needs no pod. `lacalc.jomcgi.app` is a custom domain of the Worker.
Its own DNS record takes precedence over the `*.jomcgi.app` wildcard record of
the tunnel.

**No deployment is automatic yet, and the address is not live.** A later pull
request adds the Argo CD job that runs `wrangler deploy`, with a Cloudflare API
token for the `jomcgi.app` zone in 1Password. Until then, work continues on the
calculator.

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
