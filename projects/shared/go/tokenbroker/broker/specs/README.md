# OAuth grant specs

`grant_lifecycle.tla` models one OAuth grant in the token broker
([`broker.go`](../broker.go)). A refresh spends the grant's refresh token and
returns the next one, so a rotation that the broker loses costs a device login.
The model covers storage and provider failures, crashes, a second broker and a
login during a refresh.

**A clean model check proves the model, not the Go code.**
[`grant_lifecycle_replay_test.go`](../grant_lifecycle_replay_test.go) runs each
counterexample and 2,000 random schedules against two real brokers. A change to
the protocol updates the model and the replay traces in the same PR.

## What is modelled

One flight per broker owns the grant:

```mermaid
stateDiagram-v2
    [*] --> load: Start
    load --> resave: a rotation is unsaved
    load --> call: due or forced
    load --> [*]: not due
    resave --> [*]: Saved, SaveFails
    call --> save: Rotate
    call --> reread: Refuse, spent token
    call --> judge: Refuse, revoked login
    call --> [*]: CallFails
    reread --> [*]: storage holds a fresh rotation
    reread --> confirm: else
    confirm --> save: Rotate
    confirm --> judge: Refuse, revoked login
    confirm --> [*]: Refuse, spent token
    judge --> [*]: Judge
    save --> [*]: Saved, SaveFails
```

- A version is `<<login, rotation>>`. A write commits only a newer version.
- A broker keeps a rotation that storage refuses. The next flight saves it
  first, and `RetryWrite` saves it when no request comes.
- `LoginSave` waits for the flight. It proposes the generation after the stored
  one and keeps that proposal when it tries again.
- `Recheck` ends a refusal when storage holds a newer grant.

## Invariants

| Invariant | Plain English |
| --- | --- |
| `StoredNeverGoesBack` | No write replaces a grant with an older one. |
| `SpendsOnlyStoredTokens` | The provider gets only refresh tokens that storage held. |
| `LiveTokenIsKept` | The refresh token that works is in storage or in a broker's memory, unless a crash or a lost reply took it. |
| `NoWastedRotation` | Each rotation answers a due grant or a forced request. |
| `NoTokenOfReplacedLogin` | No ordinary request gets a token of a login that storage replaced before the request. |
| `FlightEnds`, `LoginEnds`, `RefusalEnds`, `RotationIsWritten` | A step of the broker can end each wait: a flight, a login that storage refused, a refusal after a newer grant, an unsaved rotation. |
| `TypeOK` | Variables stay in their domains. |

`grant_lifecycle.cfg` passes with 133,956 distinct states.
`grant_lifecycle_witness.cfg` must violate `NoRecoveryAfterLogin` in 10 steps:
a new login rotates while its broker still writes a rotation of the login
before it. Each `grant_lifecycle_bug_<bug>.cfg` must fail:

| Bug | Broken protocol | Violates |
| --- | --- | --- |
| `rotate_unsaved` | A flight rotates again before the last rotation is durable. | `SpendsOnlyStoredTokens`, 6 steps |
| `late_reader` | A flight rotates for a request that read the grant before the last rotation. | `NoWastedRotation`, 2 steps |
| `rotate_winner` | The loser of a race spends the winner's fresh token. | `NoWastedRotation`, 8 steps |
| `remembered_token` | A request gets the last token without a look at storage. | `NoTokenOfReplacedLogin`, 6 steps |
| `latched_login` | A refusal stays after storage holds a new login. | `RefusalEnds`, 7 steps |
| `login_not_retried` | A login that storage refused waits for an operator. | `LoginEnds`, 2 steps |
| `wedged_flight` | A panic in the provider call keeps the flight open. | `FlightEnds`, 3 steps |
| `drop_unsaved` | The broker forgets a rotation that storage refused. | `LiveTokenIsKept`, 4 steps |
| `no_writer` | Only a request saves an unsaved rotation. | `RotationIsWritten`, 4 steps |
| `blind_write` | The background writer does not compare versions. | `StoredNeverGoesBack`, 7 steps |

`broker.go` had the first seven bugs until HOME-1374. The last three remove a
protection that it had.

## Assumptions

The model is correct only if these hold.
[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its Go
symbol, and `grant_lifecycle_lint_test` checks that the symbols exist.

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | The provider accepts one refresh token per login. It refuses a spent token without a revocation of the login. If it revokes, two brokers that refresh at the same time lose the grant. The factory broker runs one replica with `Recreate`. | `Adapter.RefreshToken`, `tokenError` |
| A2 | A read returns the last commit. A write compares versions and commits in one step (`resourceVersion`). | `CompareGrantVersion`, `SecretStore.LoadGrantContext`, `SecretStore.SaveGrantIfNewerContext` |
| A3 | Device logins run one at a time. With parallel logins on two brokers, an older pending login can replace a newer one. | `Broker.SaveGrant` |

## Code anchors

[`tla-manifest.lock.json`](tla-manifest.lock.json) holds the hashes of the
symbols that [`tla-manifest.toml`](tla-manifest.toml) anchors, and
`grant_lifecycle_drift_test` prints each anchor that changed
([procedure](../../../../../factory/connector/specs/README.md#code-anchors)).

## Not modelled

- Who shares a flight and who leaves it. `TestOnlySharersLeaveARefresh` checks
  that. A forced request that joins a flight at its end can get the token of a
  login that the other broker has just replaced. Its next request does not.
- Time: the wait limits of requests and statuses, the pause between two
  ordinary rotations and the retry intervals. `broker_test.go` checks them.
- A response without an access token, and an unsaved rotation that is due again
  when a flight saves it.
- A planned stop. The process does not wait for an unsaved rotation, so a stop
  has the effect of `Crash`.

## Run

```
ci test -- //projects/shared/go/tokenbroker/broker/...
```

Each config has a `tlc_test` and an `_everystate` sibling. For more schedules
than the test plays, run `FuzzGrantLifecycle` with `-fuzzminimizetime 20x`.

## Replay a counterexample in Go

| Model action | Replay step |
| --- | --- |
| `Start(b, FALSE)`, `Start(b, TRUE)` | `Start b`, `Force b` |
| `CallFails` | `CallFails`, `CallPanics`, or `RotateLost` for a lost reply |
| `SaveFails` | `SaveFails` for the whole flight, `WriteFails` or `ReplyLost` for one attempt |
| `LoginSave` | `LoginSave`, `LoginFails` |
| other actions | the step of the same name |

The harness checks the first four invariants after each step. At the end,
`settle` lets each call succeed and requires that nothing waits, which covers
the `ENABLED` invariants.
