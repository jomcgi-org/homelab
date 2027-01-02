---
title: Formal proofs for a clinical dosing calculator
mark: Formal proofs
date: 2027-01-02
tags: lean, rust, wasm, formal-verification, clinical-calc
summary: Nine Lean 4 theorems cover the dosing model, and CI ties that model to the WebAssembly file that runs on the page.
public: true
---

I built a [local anaesthetic calculator](https://lacalc.jomcgi.app/) that shows a clinician how many millilitres of each drug are left under the weight-based maximum. The sums are short, and a wrong answer can hurt someone. I wanted proofs of the maths as well as tests.

## The spec is readable without the code

The rules are plain-English [Gherkin files](https://github.com/jomcgi-org/homelab/tree/main/projects/clinical-calc/specs): 65 scenarios with 318 steps.

```gherkin
Scenario: Plain Lidocaine uses 3 mg/kg
  Given the patient weighs 70 kg
  And no local anaesthetic was given in the last 4 hours
  When the calculator works out the volumes
  Then the largest weight-based volume of 1% Lidocaine is 21.00 ml
```

A clinician can check that line against the formulary. A unit test buried in Rust hides the same rule from the person who knows if it is right. CI runs the same file as a test.

Every clinical value is an exact fraction of two `i128` integers, because a binary float cannot hold 0.1. A test fails if a float appears in the source. The engine rounds only for display. Remaining volumes round down and the used share rounds up.

## Tests leave most inputs unseen

Eight Rust invariants check 231,245 cases on every build: weight grids, limits and pseudo-random dose histories. Mutation tests break the calculation in 12 ways, and the invariants catch each one. A separate fuzz suite found a real integer overflow in the function that prints exact decimals.

The list is still finite. A weight can have six decimal places and a history can hold 100 doses, so most valid inputs never run in a test.

I wrote a model of the calculator in [Lean 4](https://lean-lang.org/) and proved nine theorems about it. Eight match the safety rules in the Rust invariants. One of them says that if the model's used share is at most 100%, adding the displayed volume keeps it at or below 100%.

The ninth, `i128_overflow_freedom`, covers every accepted weight from 5 to 120 kg and up to 100 doses at the decimal input limits. It shows that each checked step of the calculation fits in 128 bits, including the scaling for display and percentages. The loops that read and print decimals are outside it.

The proofs run in CI through [`bazel/lean/`](https://github.com/jomcgi-org/homelab/tree/main/bazel/lean), a ruleset that any project in the repo can use. It pins Lean 4.37.1 as one Linux x86_64 archive and needs no Mathlib. It follows `bazel/tla/`, which runs the same kind of TLA+ models as [Formal verification at home](/blog/ember-conformance).

## Bad proofs have to fail

Lean can compile a file whose proof is worthless. The gate blocks three ways to do that:

- **Skip the kernel.** `debug.skipKernelTC` lets a file add a theorem that the kernel never checked. `leanchecker` replays every compiled module through the kernel.
- **Hide the gap.** A file can set `warn.sorry false`, or redefine `#print axioms` to report nothing. `Audit.lean` loads the compiled modules with `Lean.importModules` and calls `Lean.collectAxioms` itself.
- **Weaken the claim.** One extra hypothesis can make a theorem easy to prove and useless. `types.json` locks the elaborated type of each theorem.

Eight self-tests run in CI: one valid proof that must pass and seven cases that must fail. The type lock has a limit. It covers the statement of a theorem, and a change to a definition inside that statement still needs a reviewer.

## What the proofs leave out

Lean proves the mathematical model. No proof covers the Rust source or `clinical_calc.wasm`.

![Nine proofs cover the Lean model, and two tests tie it to the code](figures/clinical-calc-verification.svg)

| Key | Part |
|---|---|
| 1 | The Lean 4 model of the calculator and its nine theorems. |
| 2 | The proof gate: kernel replay, the axiom audit and the locked theorem types. |
| 3 | `proof-certificate.json` records each theorem, its axioms and the hashes of the Lean files. |
| 4 | `lean_wasm_differential_test` gives the model and the WebAssembly file the same inputs and compares the answers. |
| 5 | `spec_drift_test` flags changes to the locked Rust source for review against the model. |
| 6 | The Rust engine. One source gives a native build and a WebAssembly build. |
| 7 | The Gherkin scenarios. |
| 8 | `generate_verification_bundle` runs the scenarios and the invariants on the native build, and checks the certificate again. |
| 9 | `verification-bundle.json` exists only when every check in part 8 passed. |
| 10 | `clinical_calc.wasm` does every calculation in the browser. |
| 11 | The static site. The calculator is at `/`, and the evidence is at `/docs/`. |

Four checks cover that gap:

- **Scenarios.** All 65 also run on `clinical_calc.wasm`.
- **Differential test.** The Lean model and `clinical_calc.wasm` answer 409 inputs: the 65 scenarios and 344 from a fixed set that includes the limits. The test compares every volume, mass, share, percentage, limit status and refusal code.
- **Mutation tests.** The 12 broken calculations show that each of the eight invariants can fail.
- **Source lock.** `spec_drift_test` locks the non-test tokens of `rational.rs` and `local_anaesthetic.rs`, and names the item that changed.

The bundle ships inside the static site. The [formal proofs](https://lacalc.jomcgi.app/docs/#formal-proofs) are on the same page as the scenarios, and each scenario has a "Try in calculator" button. The Lean work landed in [PR #11418](https://github.com/jomcgi-org/homelab/pull/11418).

## Two provers for one repo

`bazel/tla/` models distributed protocols and state machines. `bazel/lean/` proves maths and domain rules for a service in any language. I could use [Verus](https://github.com/verus-lang/verus) to prove properties of the Rust implementation. That can wait until the repo has more safety-critical Rust.
