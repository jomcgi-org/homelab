### Read the cost

Cachegrind estimates cycles as `Ir + 10*L1 + 100*LL`.
`Ir` counts instructions. `L1` and `LL` count first-level and last-level misses.
The profile shows the weighted cost of each term.
For an `_ir` metric, target the instruction count directly.

Read the origin table and locate the hottest editable caller.
The editable share gives the Amdahl ceiling for direct savings
if other costs stay fixed. The tail can include editable code.
If allocator or library costs dominate, trace who requests that work.
An editable caller can avoid a dependency call without changing the library.

### Remove one source of work

Estimate the total gain from the affected share and the work removed.
Choose a change that can clear `min_delta_pct`.
Check the log before you repeat an earlier approach.

Borrow a string or slice when the caller only reads it.
Trace each `clone()` to the point that needs ownership.
Look for a temporary `String` from `format!` inside a loop.
Try `write!` into the final buffer when the error behavior stays the same.
Reserve capacity only when a cheap bound avoids growth without excess space.

When Gate 1 runs both `oracle` and `kani`, you may rewrite algorithms or use
`unsafe` fast paths. Explain why each unsafe operation is valid on all inputs.
The oracle compares outputs with the frozen baseline. Kani proves equivalence
only for the input ranges in its harnesses. The table proofs use stubs for
the theme and a subset of `serde_json`. The oracle runs the real parser and
theme. Keep the proof paths independent of both stubs.

### Check the mechanism offline

Use cached dependencies and the benchmark's optimization settings.
For a standalone crate, inspect `rustc -O --emit=asm` output.
For a built binary, inspect the hot caller with `objdump -Cd`.
Compare allocation calls and copies before and after the edit.
Check inlined code before you claim a call disappeared.

A 0% allocation guard allows no increase over the current best.
Check the time guard separately. Fewer instructions can still cost time.
Compare the exact output bytes on representative and boundary inputs.
Preserve field order, escaping, whitespace and numeric formatting.
Keep all reference outputs fixed. The evaluator decides the gain.
