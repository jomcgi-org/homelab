# Runner deletion alerts

| Alert | Fires when |
| --- | --- |
| `RunnerDeletionStuck` | A CI runner stays in `DELETING` for more than 600 seconds (warning). |

A runner can hold its worker while Substrate unpacks a snapshot. The
`bazel-scaleset` controller retries each pending delete every 15 seconds,
including after its own restart.
Check the number of pending deletes in `ate_ci_runner_deleting_actors`.

Read the controller log and the API server log for the same actor.

```bash
kubectl -n ate-system logs deployment/bazel-scaleset-ate-ci-runner --since=15m
kubectl -n ate-system logs -l app=ate-api-server --since=15m --tail=-1 | grep DeleteActor
```

`Aborted` means another operation is active. Check that it finishes.
For `PermissionDenied`, check that `bazel-scaleset-bridge` still has editor
access to `bazel-rbe`. Confirm that the oldest deletion age returns to zero.
