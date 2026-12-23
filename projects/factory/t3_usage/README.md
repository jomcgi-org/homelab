# Compare a completed Codex allowance window

From this directory, use Python 3.9+ and private files for one shared allowance
and one window duration. Record the previous and next provider reset instants
in Unix seconds. Save the provider's last observed used percentage **before**
reset and both window bounds in quota.json, for example
`{"start_at":1699395200,"reset_at":1700000000,"used_percent":37}`. Run the comparison after reset.

1. Export normalized T3 turn deltas as described in [Local T3 Codex export](../token-usage.md#local-t3-codex-export).
   Run `python3 reader.py < turns.jsonl > t3.json`.
2. Do this step only for a window between 2026-11-17 and 2026-12-15. The ledger
   has no other calls, because only the v1 runtime wrote it.
   On a restored private connector ledger snapshot with the model and
   service_tier migration, use the two accounting namespaces for the allowance.
   Set START and RESET to the quota file's start_at and reset_at.
   Export calls started in the half-open window with
   `psql -XAt -v ON_ERROR_STOP=1 -v start_at="$START" -v reset_at="$RESET" -v coding="$CODING_NAMESPACE" -v review="$REVIEW_NAMESPACE" -f export.sql > factory.json`.
   Calls without completions count toward unknown usage.
3. Save the applicable model and speed weights in rates.json. For example,
   `{"version":"synthetic-v1","models":{"gpt-6.2-sol":{"fast":[2,1,4]}}}`.
   Replace the synthetic weights with your versioned rates in a common unit
   per token, ordered as uncached input, cached input and output.
4. Run `python3 compare.py --quota quota.json --rates rates.json --factory factory.json --t3 t3.json`.
   Omit an unavailable aggregate or rates argument. JSON null means unknown.
   Compare each source's tokens with input plus output in its matching export
   rows. Cached input is already included. Each group shows the number of
   records and how many lack usage. The provider moves the reset of a window by
   a second or two, so one model can have a group for each reset that it had.
   Unassignable records make the source total unknown. Provider percentage and
   weighted estimates have separate units.

The command writes only to stdout. Reverting the code leaves locally saved
exports and reports in place.
