# TLA+ model checks

These rules check a TLA+ model of a protocol as Bazel tests, and compare the
model with the code that it describes. [`packs/`](packs/README.md) has modules
for hazards that repeat.

**A model check proves only the model.** A replay test runs the traces of the
model on the real code.
[`projects/state-machines.json`](../../projects/state-machines.json) names the
model and the replay test of each state machine. A change to a protocol updates
the model and the replay test in the same PR.

| Rule | It declares |
| --- | --- |
| `tla_spec_tests` ([lint.bzl](lint.bzl)) | One `tlc_test` for each config, and the lint test of the spec |
| `tlc_test` ([defs.bzl](defs.bzl)) | A run of TLC, and a second test `<name>_everystate` with the checker everystate |
| `tla_drift_test` ([drift.bzl](drift.bzl)) | A comparison of the anchored code with its lock |

## Run

```sh
ci test -- //projects/factory/v2/worker/specs/work_item_delivery/...
```

- TLC and everystate must each give the verdict that the config expects.
- `stop_after` limits the time of each run, and TLC has a heap of 1.5 GiB. A
  run that reaches a limit is INCOMPLETE and fails.
- The output of a checker is in `test.outputs/outputs.zip` of its test. For a
  violation it includes the trace.
- The lint test ([lint_spec.py](lint_spec.py)) uses no model checker. It fails
  when a `Bug` value changes no action. It also fails when the witness or the
  broken configs are missing.

For a model that is too large to check in full, run its everystate test with
`--test_env=TLA_SIMULATE_SEEDS=<count>`. everystate then follows that number of
random traces, always from seed 1.

## Code anchors

`tla-manifest.toml` beside a spec names the code symbol of each action and
assumption ([manifest.py](manifest.py) has the schema). The lint test fails when
an anchored symbol does not exist.

`tla-manifest.lock.json` holds two hashes for each anchor: the body of the
symbol, and the bodies of the functions that it calls in its own package. A
change to a comment or to white space does not change a hash
([drift.py](drift.py) has the rules).

```mermaid
flowchart LR
  M[tla-manifest.toml] -->|drift.py lock| L[tla-manifest.lock.json]
  G[anchored code] -->|drift.py lock| L
  L -->|drift.py check| T[drift test]
  G -->|drift.py check| T
```

The drift test prints each anchor that changed. With `observe = True` it
passes. When it prints an anchor:

1. Read the changed code against the model. If the protocol changed, change the
   model and the replay test.
2. Write the lock again and commit it:

   ```sh
   python3 bazel/tla/drift.py lock
   ```

A hash follows a call into the same package only. Give a function of another
package its own anchor, and also each constant that the model depends on.

To anchor a new spec, write its `tla-manifest.toml` and run `drift.py lock`.
Then add `manifest`, `anchored_srcs` and a `tla_drift_test` to its BUILD file.
[`work_item_delivery`](../../projects/factory/v2/worker/specs/work_item_delivery/BUILD)
is an example.

## Replay a counterexample in Go

1. Read the trace. Each state names its action.
2. Map each action to a step of the replay test. An event of the environment,
   such as a crash or a lost reply, has its own step.
3. Add the trace to the replay test, with the state that the code must reach.
   The test checks the invariants of the model after each step.

[`work_item_delivery_replay_test.go`](../../projects/factory/v2/worker/workflows/work_item_delivery_replay_test.go)
is an example with the real workflow and its activities.
