# actor-starts alerts

| Alert | Fires when |
| --- | --- |
| `SandboxActorsNotStarting` | For 45 minutes no actor of an atespace has started, and at least 3 starts failed in each 15 minutes (warning). The atespace is the one of the actor template |

The alert covers every sandbox pool: factory turns, the code runner, builds and
Discord agents. A start that finds every worker busy (`ResourceExhausted`) does
not count.

The error of a failed start is in the log of the API server, which keeps only
some minutes. Follow it while the alert fires:

```bash
kubectl -n ate-system logs -f -l app=ate-api-server | grep '/ResumeActor"' | grep -v '"err":null'
```

`no space left on device` means that the sandbox disk of a node is full. Follow
[AteFilesystemCritical](nodes.md).
