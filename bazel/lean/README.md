# Lean 4 proofs

Bazel fetches the pinned Linux x86_64 release before the action runs. The
workers use Lean and its standard library offline. They need no Lake project
or Mathlib installation.

List the package's Lean files in import order. Use package-relative module
paths. For example, `Model/Claims.lean` defines the module `Model.Claims`.

```starlark
load("//bazel/lean:defs.bzl", "lean_proof_certificate", "lean_proof_test")

lean_proof_certificate(
    name = "certificate",
    srcs = ["Model/Base.lean", "Model/Claims.lean"],
    root_module = "Model.Claims",
    theorems = ["Model.conservation"],
)
```

The rule checks the compiler version and compiles each source in a fresh
directory. `leanchecker` replays every module through the kernel. A separate
auditor loads the compiled declarations with environment extensions disabled.
It rejects `sorryAx` anywhere in the package. Each requested symbol must be a
theorem in the package. Its only permitted axioms are `propext`,
`Classical.choice` and `Quot.sound`.

Both proof rules accept two optional files. Each row in `metadata_json` must
name its `symbol` in theorem order. The `type_lock` JSON object maps every
symbol to its elaborated type. Review a statement change before updating
the lock.

- `lean_proof_certificate` writes `<name>.json` or the file named by `out`.
  Each theorem includes its verified `lean_type`, axioms and verdict.
- `lean_proof_test` checks the same sources and theorems. With
  `expect = "fail"`, the test requires a proof rejection. A toolchain or
  compilation error still fails the test.
- `lean_run_test` compiles `srcs` and runs the file named by `main`.
  With `driver`, it runs the given executable and file arguments followed
  by the Lean command. The driver can stream inputs to one Lean process.

The [calculator tests](../../projects/clinical-calc/lean/BUILD) compare the
Lean model with the Rust WebAssembly module. The proofs apply to the model.
The differential test checks agreement on its corpus. The drift test flags
changes in Rust for review against the model.

```sh
ci test -- //bazel/lean/... //projects/clinical-calc/lean/...
```

After you check a Rust change against the model, update the source lock.

```sh
python3 projects/clinical-calc/lean/spec_drift.py lock
```
