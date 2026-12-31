### Read the cost

Cachegrind estimates cycles as `Ir + 10*L1 + 100*LL`.
`Ir` counts instructions. `L1` and `LL` count first-level and last-level misses.
The profile already weights the miss counts in its first line.
If the metric ends in `_ir`, use the instruction count for the decision.

Read the origin table before you pick a function.
The editable share gives the Amdahl ceiling for direct savings
if all other costs stay fixed. The tail can hide editable work.
If runtime or dependency costs dominate, trace calls from editable code.
Look for a call you can remove from the common path.

### Estimate one change

Multiply the hot function's share by the fraction you can remove.
Halving work that costs 8% saves about 4% overall.
Aim above `min_delta_pct`. Check the log for the same mechanism.

Trace repeated scans, conversions and copies in the hot loop.
If two passes read the same bytes, check whether one can serve both.
Keep slice lifetimes and ownership explicit. Check for retained buffers.
Preserve the result for empty, malformed and large inputs.

### Check the mechanism offline

Use local tools and cached dependencies when available.
Run `go build -gcflags=-m` on the affected package.
Compare escape and inlining reports before and after the edit.
Use `go tool objdump -s 'pkg.Function' binary` on an optimized build.
If the compiler inlined the function, inspect its caller.
Check that the targeted allocation, copy or call disappeared.

A 0% allocation guard allows no increase over the current best.
Check allocation counts and bytes separately when both guards apply.
Run the relevant tests. Check the time guard even when instructions fall.
Report the predicted saving as a hypothesis. The evaluator measures it.
