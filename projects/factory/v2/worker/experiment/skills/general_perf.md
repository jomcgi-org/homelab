### Choose one hypothesis

Read the contract and identify which direction improves the metric.
Check the current best value and the required `min_delta_pct`.
Read the kept trials first. Then check recent failures.
Compare mechanisms as well as names when you look for duplicates.
If a peer tested the same idea, identify what new evidence changes it.

Use the profile to find a costly path that editable code controls.
If no profile exists, trace one representative request from the benchmark.
Count how often the hot operation runs and how much data it touches.
Distinguish measured costs from estimates.

### Predict the result

Name the target file and function.
State which operation should disappear and why the result stays valid.
Estimate the share of total work that the operation consumes.
Multiply that share by the fraction you expect to remove.
Choose a change that can clear the threshold for the whole benchmark.

Check each guard against the current best.
Identify the guard most likely to regress and predict the trade-off.
A zero tolerance permits no regression.
Keep one focused change in this turn so the result tests your prediction.

### Verify the mechanism

Use local tests or an offline build when available.
Compare the hot path before and after the edit on the same input.
Check the operation count, copies or allocations behind your prediction.
Exercise boundary inputs and compare outputs and errors.
If the operation remains, revisit the assumption before you commit.

Keep the benchmark, fixtures and checks fixed.
Report the mechanism in the hypothesis so peers can recognize it.
Leave the measured decision to the evaluator.
