# Run provenance

Factory v2 records the inputs of a turn before the turn starts, and its files
when it commits. The records are in schema `factory_v2` of the database with the
same name, and `turn_id` joins them.

| Fact | Column |
| --- | --- |
| Role, workflow, atespace, pool and actor | `turn_grant` |
| CLI and model, the base commit of a coder turn, and the effort of a scheduled pass | `turn_grant.assignment` |
| Models that the broker admits | `turn_grant.model_allowlist` |
| The prompt and each other input file | `turn_grant.input_keys`: name, object key and SHA-256 |
| The result files | `turn_commit.manifest_json` |
| Commit, merge base, rules and findings of a stored review | `review_candidate` |

Two turns had the same prompt if the SHA-256 of `prompt.md` is the same. The
files are in bucket `factory-bundles`, and INTSEC uses `factory-intsec-bundles`.

## Runs of factory v1

The database `factory_connector` holds six inputs of each v1 coder and reviewer
run from 2026-11-19 to 2026-12-13: `model`, `reasoning_effort`, `arm`,
`base_sha`, `prompt_hash` and `task_class` in the tables `run` and
`delivery_attempt`. An older run has null values. The [last
version](https://github.com/jomcgi-org/homelab/blob/2d5803b6828ac7a87d2b44bc8904cd3e4e9589c6/projects/factory/run-provenance.md)
of this page defines each value and explains the trial of the coder arms
([HOME-245](https://factory-plan.jomcgi.dev/factory/issue/HOME-245)).
