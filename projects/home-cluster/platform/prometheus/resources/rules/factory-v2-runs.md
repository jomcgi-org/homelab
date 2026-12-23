# factory-v2-runs alerts

| Alert | Fires when |
| --- | --- |
| `FactoryV2StepFailing` | One step (a Temporal activity) of a v2 workflow has failed 5 times in 8 hours with no retry left (warning). A final timeout counts as a failure |
| `FactoryV2StepRetrying` | For 30 minutes, at least 2 attempts of one step have failed in each 15 minutes, and the run repeats the step (warning) |
| `FactoryV2SchedulesStopped` | Temporal is up, and for 25 minutes no scheduled pass has succeeded (critical). The most frequent pass runs every 2 minutes |

`FactoryV2StepFailing` clears when fewer than 5 failures remain in the last 8
hours, so it can stay on for some hours after the correction.

`FactoryV2StepRetrying` covers the steps that a run repeats for up to 24 hours,
because a final failure would come once a day: the steps of a pass on
`author-apply` or `intsec-apply`, and the stop of a work item. The schedule of
the pass starts no other run in that time. The run goes on by itself when the
service works again. The errors of `intsec-apply` are private, so keep them out
of GitHub.

Read the errors of the step in the log of its worker. After a restart of the
worker, the older lines are in Honeycomb, dataset `factory-k8s-logs`.

```bash
kubectl -n factory logs deploy/<worker> --since=8h | grep 'ActivityType <step> '
```

Each line has a `WorkflowID`:

| `WorkflowID` | Run |
| --- | --- |
| `pr-review/<owner>/<repo>/<number>` | The review of a pull request |
| `wi/<binding>/<project>/<issue>` | The work on a tracker issue |
| `pass/<name>-<time>` | A scheduled pass |

- One pull request repeats. The `github-reconcile` pass starts its review again
  every 10 minutes, and each review costs a model turn. `gh pr ready --undo
  <number>` makes the pull request a draft, and a draft gets no review. Correct
  the cause, then mark it ready.
- Many runs fail with the same error. The step or a service that it calls is
  broken. The error names it.

For `FactoryV2SchedulesStopped`, read the logs of `author-runner`, which runs
the passes, and `author-apply`. If both wait for work, read the log of
`temporal-server` and the health of its database, `temporal-db`.
