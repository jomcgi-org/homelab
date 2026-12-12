# Broker HTTP and worker lifetimes

This source audit follows outbound HTTP calls, background workers and error returns under `projects/factory/broker/`. The links identify the reviewed main revision. The priorities reflect possible effects in code. Runtime frequency and production impact remain unmeasured.

## High priority: keep upstream comment errors out of logs

`answerError` decodes up to 64 KiB of a failed REST response and embeds the upstream message in an error. `CommentProxy.failCall` selects a public code with `errors.Is`. Its default branch passes the original error to `fail`, which writes it to the warning log. The caller receives only the public code. An upstream message that quotes submitted text can therefore copy that text into logs. [REST response and logging boundary](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/comments.go#L324-L360)

`graphqlError.Error` caps the number and length of reasons. Short sensitive strings still fit. Its separate `Is` method already supports forbidden-error classification from the reason type. Preserve that classification and log the operation, HTTP status and an allowlisted reason. This costs operators the upstream explanation. Exercise REST and GraphQL failures with a unique marker in the upstream message. Capture both the logger and response writer. Assert the marker appears in neither and a forbidden GraphQL response still maps to 403. [GraphQL error classification](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/comments.go#L455-L489)

## Medium priority: give the quota recorder a shutdown path

`newQuotaRecorder` starts one goroutine per recorder. `recordAccount` coalesces observations and signals a buffered channel. `quotaRecorder.run` ranges over that channel with no cancellation case. After the last producer disappears, the receiver can retain the store and logger until process exit. Worker count follows recorder creation, not request count. [Recorder construction and loop](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/relay.go#L879-L930)

Give the recorder a service cancellation signal and a completion channel. Stop producers before the final flush. Waiting for a slow store can extend shutdown, so give the final write a deadline or explicitly discard pending observations. Test an idle recorder and one with a pending observation. Cancel each owner and require completion within the test deadline. Verify the chosen final-write policy with a blocking store.

## Medium priority: shut down sibling listeners on bind failure

`run` starts each listener in a goroutine. Its buffered channel has room for every listener result. On a signal, the function creates an independent 30-second shutdown budget. On a listener error it returns before calling Shutdown on any sibling. Process exit releases sockets, but an active sibling request loses its graceful shutdown window. [Listener ownership in run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/cmd/broker/main.go#L151-L183)

Route both exit paths through shared cleanup and preserve the original listener error. This can delay startup failure reporting while a sibling drains. Occupy one listener address, start another with an active handler and verify cleanup closes the sibling before returning the bind error.

## Request and service cancellation

The verifier, grant manager, usage reader and token minter receive the service context. Each periodic loop selects on cancellation. [Worker startup](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/cmd/broker/main.go#L112-L138) [Verifier.Run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/actorjwt/verifier.go#L163-L177) [Manager.Run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/grant/manager.go#L331-L344) [UsageRefresher.Run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/usage.go#L59-L75) [Minter.Run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/minter.go#L64-L80)

`Manager.startLogin` bounds the initial device request to 30 seconds under the HTTP request. After acceptance, `completeLogin` gets 15 minutes under the manager context. Closing the browser can therefore leave the accepted operation running. The persistence retry also runs asynchronously, but its call carries no context argument. The mutex and pending state suppress duplicate starts. [Grant login ownership](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/grant/manager.go#L379-L429)

**Medium priority.** Carry the service deadline through the persistence retry. Cancellation during a save needs a recoverable pending state. Block a fake persistence operation, cancel the service and check that the worker exits and the next retry can finish the save.

`App.revoke` deliberately detaches from caller cancellation and applies a fresh 30-second deadline. A canceled mint request can still revoke a rejected token. The caller can wait for that cleanup budget. [App.Mint and App.revoke](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/app.go#L100-L208)

## HTTP body ownership

| Call path | Owner after a successful transport call |
| --- | --- |
| OIDC discovery and keys | `Verifier.getJSON` defers close before checking status and caps decoding at 1 MiB. Discovery and key-set errors wrap their causes with `%w`. [Verifier fetches](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/actorjwt/verifier.go#L193-L244) |
| Installation tokens | `App.Mint` defers close before processing the token. `App.revoke` closes immediately after the transport returns. [Token requests](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/app.go#L114-L208) |
| Review comments | `CommentProxy.send` transfers the response to its caller. Both `findOnPage` and `call` defer close before decoding or returning a status error. [Pagination](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/comments.go#L150-L163) [Transport and call](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/github/comments.go#L269-L324) |
| Codex relay | `Relay.serve` drains and closes the first 401 before refresh and closes a second 401 before returning. Other responses reach a deferred close. [Retry branches](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/relay.go#L351-L392) [Bounded drain](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/relay.go#L854-L857) |
| Claude relay | `Claude.forward` transfers the body and attempt cancellation to a wrapper. `Claude.serve` defers close before handling upstream status. [Forward](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/claude.go#L364-L418) [Response owner](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/claude.go#L228-L245) |
| Usage refresh | `UsageRefresher.read` derives a timeout from its caller and defers the bounded drain after transport success. [Usage read](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/usage.go#L135-L177) |

**Low priority.** Add a close-counting transport test across retry, malformed JSON and downstream disconnect paths. The traced calls have a close owner. Early close can sacrifice connection reuse when unread bytes remain. An unconditional full drain would let an upstream delay completion. Preserve the current drain bound and assert one close per returned body. For streaming, also assert attempt cancellation on close. The shared `responseBody.Close` stops the idle timer, cancels the attempt and closes the underlying reader. [Attempt lifetime](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/broker/relay/relay.go#L538-L613)
