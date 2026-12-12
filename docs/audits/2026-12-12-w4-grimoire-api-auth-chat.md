# Grimoire API boundaries and interrupted chat turns

Source revision `368dd20570d5830e3776023ab16ff28082aaef4b`. Paths below are relative to `projects/grimoire/api/`. Findings describe possible outcomes from the code. Production frequency and rollout state are unverified.

## Who can read what

| Surface | Authority and data boundary |
| --- | --- |
| Public corpus | The app mounts public reads, admission, then the bundle. The reads require a signed, unexpired admission cookie. Issuance makes one Turnstile request with a six-second timeout. Verification failure returns 503, a rejected challenge returns 401. The cookie establishes admission without identifying a campaign member. See `grimoire/app.py:7-19`, `grimoire/router_public.py:11-26`, `grimoire/admission.py:20-72`. |
| Public book content | Public tests distinguish missing books from readable books, withhold restricted prose even in search previews, and exclude private entity mentions from a readable page. The chart selects the corpus database role. See `grimoire/router_public_test.py:341-388`, `grimoire/router_public_test.py:427-449`, `grimoire/router_public_test.py:503-530`, `../corpus/chart/values.yaml:70-76`. |
| Friends corpus | The router requires authenticated email and private caching. Its handlers use a corpus session for shared book content including scans. Campaign and corpus DSNs specify separate roles even within the campaign workload. See `grimoire/corpus_friends.py:1-15`, `grimoire/corpus_friends.py:26-43`, `grimoire/corpus_friends.py:369-401`, `../campaign/chart/values.yaml:140-155`. |
| Campaign identity | A signed identity can arrive through the dedicated header, browser cookie, bearer principal or Access assertion. The dependency requires a standing human and checks any projected email against the verified identity. Issued principals also need application permission when enforcement is enabled. Token-authorized join endpoints and the anonymous landing have separate contracts. See `grimoire/access.py:49-131`, `grimoire/app_campaign.py:1-26`. |
| Chat | Chart default is disabled. The template supplies the switch and only the literal true setting mounts chat. Credential presence gets past the initial 401 gate. Verified account and live membership checks follow. Missing, expired, foreign and revoked sessions converge on the same 404. See `../campaign/chart/values.yaml:46-48`, `../campaign/chart/templates/campaign.yaml:23-36`, `grimoire/app_campaign.py:55-67`, `grimoire_chat/router.py:65-125`, `grimoire_chat/router.py:164-176`, `grimoire_chat/router_test.py:108-180`. |

The friends corpus session falls back to the main engine when its dedicated DSN is absent. PostgreSQL still opens a read-only transaction. Entity selection and response projection remain responsible for row and field visibility (`grimoire/db.py:15-36`, `grimoire/corpus_friends.py:275-302`, `grimoire/router_public_test.py:645-715`).

## A turn checks visibility before consulting the opening cache

```mermaid
flowchart TD
    A[post_chat_message] -->|checks ownership and budgets| B[_turn_stream]
    B -->|retrieves visible passages| C[retrieve]
    C -->|provides fingerprint for lookup| D[opening cache]
    D -->|replays matching text| E[_replay_cached]
    D -->|miss requires slot| F[stream_chat]
    F -->|streams deltas then usage| G[assistant message and counters]
    E -->|persists replay| G
```

The diagram follows `grimoire_chat/router.py:368-387`, `grimoire_chat/router.py:423-470`, `grimoire_chat/router.py:496-545` and `grimoire_chat/router.py:596-627`. A busy miss emits an SSE event before writing a message. PostgreSQL slot acquisition sheds work on lock errors and the slot release path handles invalidation (`grimoire_chat/limits.py:204-281`).

Chat reads membership and grants in a repeatable-read PostgreSQL session separate from the transcript writer. Entity resolution uses the viewer's visible entities and projection, while sourcebook chunks resolve to truncated book content. The opening cache includes campaign, account, permission stamp and retrieved context. Stored history or a summary suppresses opening replay. Tests exercise withdrawals, changed visibility and cross-caller replay (`grimoire_chat/db.py:17-33`, `grimoire_chat/retrieval.py:179-197`, `grimoire_chat/retrieval.py:250-290`, `grimoire_chat/router.py:128-161`, `grimoire_chat/router.py:425-457`, `grimoire_chat/router_test.py:351-414`, `grimoire_chat/router_test.py:480-559`). A withdrawal during an existing snapshot takes effect on a subsequent request. The PostgreSQL snapshot test covers that timing (`grimoire_chat/postgres_test.py:195-218`).

When history grows, compaction runs under the inference slot before the new user row is written. It filters the saved summary by its grant stamp and commits the replacement separately. Closing the generator unwinds the slot through its finally block. The HTTP client and upstream response have asynchronous context managers. Timely cleanup after a real downstream disconnect still depends on the response iterator being cancelled or closed. Test that boundary through ASGI with a stalled upstream as well as between token frames (`grimoire_chat/router.py:468-494`, `grimoire_chat/router.py:555-572`, `grimoire_chat/sessions.py:217-251`, `grimoire_chat/inference.py:148-177`).

## Failure signals and error exposure

Signing-key fetches are serialized. A failed fetch starts a cooldown that also applies to forced refreshes. Unexpected fetch errors log exception types and HTTP status. Inference requires a configured URL and model, and limits bearer transmission to HTTPS or local loopback (`auth/jwks.py:99-150`, `grimoire_chat/inference.py:82-112`).

The public app substitutes a fixed 500 body and marks it private. Campaign maps invalid text representations to a generic 404 and rethrows other database errors. Chat hides inference exceptions behind a stable SSE code and logs the traceback with the session ID. HTTP status alone misses these stream failures and busy responses. Successful generation logs turn count, total tokens, prompt and completion tokens, and whether usage was estimated. A retrieval exception logs a separate event and allows an ungrounded answer (`grimoire/app.py:14-29`, `grimoire/app_campaign.py:38-44`, `grimoire_chat/router.py:459-466`, `grimoire_chat/router.py:539-572`, `grimoire_chat/retrieval.py:401-451`). The served log follows the terminal yield, so counting it assumes the generator resumes after delivery (`grimoire_chat/router.py:539-554`).

The auth error handler exposes structured detail and reason. Its failure logger records the reason. The shared principal middleware can emit subject, path and groups to logs and identity attributes to traces. Those fields deserve separate access and retention review from aggregate outcome counts. The JWKS diagnostics test checks that secrets stay out of logging (`auth/dependencies.py:101-115`, `auth/middleware.py:74-108`, `auth/verifier_test.py:760-783`).

## Ranked follow-ups

Rank reflects potential impact on persistent state and client recovery. Effort estimates are engineering judgments.

| Rank | Impact / effort | Failure and recommended change | Acceptance check |
| --- | --- | --- | --- |
| 1 | High / medium | A user message commits before the first inference delta. Assistant persistence and counter updates are separate commits. Cancellation between them can leave an unmatched prompt or an uncharged reply. Replay also yields before recording completion. Introduce a turn ID and durable terminal state, and finalize reply and charge atomically. Preserve the forensic user entry. See `grimoire_chat/router.py:485-526`, `grimoire_chat/router.py:596-625`, `grimoire_chat/sessions.py:109-137`. | Disconnect after the first token on both paths, retry the same turn, then inspect transcript, counters and slot availability. |
| 2 | High / medium | Admission reads session counters before generation. Final accounting increments an ORM row from its loaded values. Overlapping requests for one session can both pass the same budget check. Serialize admission per session with a durable reservation shared by cache hits and misses. See `grimoire_chat/router.py:368-385`, `grimoire_chat/router.py:450-466`, `grimoire_chat/sessions.py:122-137`. | Synchronize two turns at the last available turn on PostgreSQL. Assert one admission and one charge. |
| 3 | Medium / small | The client has connect and read timeouts, but consumes lines until a terminator or EOF. A continuously active stream can hold the slot beyond the read timeout. Malformed JSON is skipped and ordinary EOF after partial text can reach success accounting and cache storage. Add an overall deadline and require a supported completion signal before finalization. See `grimoire_chat/inference.py:44-52`, `grimoire_chat/inference.py:148-192`, `grimoire_chat/router.py:507-545`, `grimoire_chat/router.py:555-572`. | Simulate steady deltas past deadline and EOF after one delta. Check stream error, upstream closure, slot release and absence of a cached partial reply. |
| 4 | Medium / small | Permission-stamp construction precedes the transcript error handler. A database failure there can terminate an already-started response without a terminal frame. Extend the sanitized read-error boundary over stamp construction and count terminal outcomes by bounded reason. See `grimoire_chat/router.py:128-145`, `grimoire_chat/router.py:381-397`, `grimoire_chat/router.py:423-438`. | Inject a stamp-read error alongside the existing transcript-read case in `grimoire_chat/router_test.py:249-268`. Assert a generic error frame, no raw exception and no inference call. |
