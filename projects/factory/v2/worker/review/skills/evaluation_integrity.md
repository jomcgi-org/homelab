---
name: Evaluation Integrity
description: Check experiment boundaries, holdouts and benchmark decisions.
paths:
  - "experiment.yaml"
  - "**/experiment.yaml"
  - "**/evaluator/**"
  - "**/eval/**"
  - "**/evaluation/**"
  - "**/replay-evaluator/**"
  - "**/worker/experiment/**"
  - "**/*rubric*"
  - "**/replay_eval.go"
  - "**/stage_live.go"
  - "**/replay_runner.py"
  - "**/score.py"
  - "**/turn-agent/replay.go"
  - "**/turn-agent/holdout.go"
  - "**/turn-agent/isolate.go"
  - "**/turn-agent/evaluate.go"
---

For this lens only, use `evaluation-integrity:<path>:<short-slug>` as the ID.
If the ID exceeds 100 bytes, use `evaluation-integrity:<short-slug>` with a
unique slug. Always set `path` to the exact changed file path. Cite concrete evidence.

- Check holdout isolation (HOME-2849, HOME-2829-2). Keep fixtures, labels and
  evaluation code out of editable_paths, candidate prompts and tuning inputs.
- Trace a trivial or no-op candidate and a stale cached score through the gate.
  Reject false passes, dropped negative controls and score reuse across edits.
- Check that benchmark_gate sets meaningful guard_metrics with
  max_regression_pct, confirm_runs and min_delta_pct.
- Check OPT-2. Expand editable_paths and look for overlap with immutable_paths,
  experiment.yaml, evaluator code, tests or REVIEW.md.
