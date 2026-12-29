# Grimoire on the factory cluster

[HOME-257](https://factory-plan.jomcgi.dev/factory/issue/HOME-257) plans the factory migration of the [hub implementation](https://github.com/jomcgi-org/homelab/blob/hub-final/projects/monolith/grimoire/architecture.md) (tag `hub-final`). Keep existing bookmarks through path-specific Worker redirects. HOME-261 can take the catch-all after these routes move.

## Page ownership

Paths in the first table are relative to `jomcgi.dev/app/grimoire`. Preserve path parameters and reader anchors across redirects.

| Current page or handler | Destination |
| --- | --- |
| / | Static R2 landing in the Astryx site. Publish original pitch and navigation only. Review existing story assets before reuse. |
| /library | Live library at grimoire.jomcgi.dev/library behind Turnstile. |
| /book/[book], /book/[book]/read, /book/[book]/c/[chunk] | Live gated reader, read handler and chunk permalink. |
| /world, /entities, /entity/[id], /adventure/[id], /explore | Live gated corpus views, including graph, lists and detail responses. |
| /api/[...path] | Drop generic proxy. Move clients to same-origin, explicitly routed gated reads. |
| /chat | Static R2 replay. |
| /chat/s/[id] | Drop arbitrary shares (410). Never redirect to a stored transcript. |
| /chat/session, /chat/message, /chat/share, /chat/fork | Drop public chat handlers. |

The private operator sheet at `private.jomcgi.dev/grimoire` moves to a live Access-protected operator route. The friends routes below answer at the root of grimoire.jomcgi.dev with their existing roles. The anonymous join landing is routed before the authenticated SPA fallback. A link to `friends.jomcgi.dev/grimoire/<path>` redirects (301) to `/<path>` on grimoire.jomcgi.dev with its query string. The Location has no fragment, so the browser keeps the invitation fragment. The public library takes `/library` on the same host later. **Why.** Joe chose the root of grimoire.jomcgi.dev for the app and `/library` for the library on 2026-12-06 ([HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841)).

| Live friends routes on grimoire.jomcgi.dev | Function |
| --- | --- |
| /, /sheets, /feedback, /roadmap | Lobby, sheets and feedback |
| /campaigns/:campaignId/session | Session events, dice, initiative, handouts, inventory and transcripts |
| /campaigns/:campaignId/notes, /campaigns/:campaignId/journal, /campaigns/:campaignId/grants, /campaigns/:campaignId/entities/:entityId | Campaign-scoped reads and writes |
| /explore, /explore/books, /explore/books/:bookId, /explore/adventures/:adventureId, /explore/entities/:entityId, /explore/chunks/:chunkId | Corpus explorer for signed-in friends, with no book-licence check |
| /campaigns/:campaignId/prep | The DM's prep of the campaign's book adventure, with reveals |
| /join (GET, POST), /join/accept, /join/accept/confirm (POST), /join/accept/state (GET) | Invitation and enrollment |
| /platform, /platform/profile | OIDC account and profile |
| /* | Existing unknown-route screen and asset 404 behavior |

## Services and boundaries

Deploy the friends React/TypeScript bundle, operator and corpus Svelte views, and Python FastAPI handlers on factory. Give the corpus read service a separate upstream and read-only database role. Verify Turnstile server-side and issue a short-lived host-scoped admission cookie. Preserve the public router's book-license checks after admission. Copyrighted verbatim text and scans still return 403 on reader, chunk and image requests. Entity detail returns the prose that extraction copied from a book only when every source book of the entity is open: the books of its mention chunks plus `entity.source_book`. The gated fields are spell `description` and `components`, location `description`, NPC `description` and `disposition`, and creature `actions` and `traits`. Otherwise those fields are null and `text_withheld` is true. A mention row returns `mention_text` and `preview` only when the book of its chunk is open. Require admission on every corpus response, including direct JSON, reader fragments, searches and image requests. Disable shared caching there. Serve images by chunk ID through the gated Python image handler using a private S3-compatible bucket. Resolve keys server-side and generate needed derivatives into the same private store. Replace hub /img links before switching readers.

Keep operator APIs behind Cloudflare Access. Preserve the friends gateway's explicit browser_lane.py and auth/browser_cookie.py path allowlists, OIDC issuer/audience validation, same-origin write checks, campaign roles and row-level audience checks. Migrate account enrollment, identity mapping and invitation callbacks with their existing providers. Keep enrollment capabilities single-use. Turnstile grants corpus browsing only.

Use factory Postgres with pgvector for book chunks, entity and play embeddings alongside campaign records. Carry forward dimensions, model identifiers, vector indexes and audience predicates. Run ingestion, extraction and play-embedding jobs as private Python workers with separate service accounts. Configure an internal OpenAI-compatible inference endpoint for authorized server-side jobs and private chat with retrieval scoped to the caller. Private chat requires identity and campaign authorization before retrieval. Disable anonymous session creation. Keep model credentials server-side.

The package at `projects/grimoire/api/grimoire` holds the workers. `python -m grimoire.jobs_main <command>` runs one job: the chunk loader, entity extraction, the verifier report, the play embedder, transcript redaction, the hierarchy backfill or the migration dump. A job reads `DATABASE_URL`, the Garage claim variables (`AWS_ENDPOINT_URL`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION`), `GRIMOIRE_S3_BUCKET`, `EMBEDDING_URL` and the `GRIMOIRE_EXTRACT_*` and `GRIMOIRE_VERIFY_*` settings from the environment. The campaign chart runs each job as a suspended CronJob. Entity extraction counts its attempt at a chunk in `grimoire.chunk_extraction_attempt` before it calls the model. A chunk without a result waits 30 minutes, and the wait doubles up to one day. Chunks that were never tried go first, so a chunk that always fails cannot hold the queue ([HOME-2069](https://factory-plan.jomcgi.dev/factory/issue/HOME-2069)). The model credentials are an open decision in [HOME-1836](https://factory-plan.jomcgi.dev/factory/issue/HOME-1836).

Campaign fact extraction is a job too (`grimoire-extract-facts`). Session end queues one row for each viewer in `grimoire.fact_extraction_job`, the Grimoire-owned queue that replaces the hub's shared routine-jobs table. A row holds identities only. The restored dump has no such table: `grimoire-create-fact-queue` creates it from the model. Run it as the owner login `grimoire_restore` before the campaign routes go on. The owner's default privileges in `projects/grimoire/data/resources/grants.sql` give the runtime logins their access to the new table. Both play jobs are off by default ([HOME-1837](https://factory-plan.jomcgi.dev/factory/issue/HOME-1837)). The play embedder skips its run while `EMBEDDING_URL` is unset. When the embedder refuses a text, the chunk loader and the play embedder store the other vectors, log the key of the text and ask again in the next run. Until the embedder takes the whole text of a chunk, the loader keeps the vector of its beginning. The `content_hash` is then `cut` and the length of that beginning, for example `cut6000`. A chunk with a new text keeps its old vector, with the `content_hash` `stale`, until the new vector is stored. Entity extraction stores an entity and its vector together, so a refused text stops its run and its chunks wait for a later one. Fact extraction claims nothing while `GRIMOIRE_FACT_LIMIT` is 0, and it needs `GRIMOIRE_FACT_BASE_URL` and `GRIMOIRE_FACT_MODEL`. A job gets 3 attempts, counted at the claim, and an endpoint fault on the first job of a run stops the run without a count. The restored `embedding` table holds `voyage-4-nano` vectors at 1024 dimensions. HOME-1852 supplies the endpoint left open in HOME-1837 by deploying that model behind the inference chart’s ClusterIP Service. When embedding is activated, set `EMBEDDING_URL` to `http://inference-embeddings.inference:8080`. The client appends `/v1/embeddings`.

For the public replay, record an operator-scripted conversation in an isolated test campaign with original or explicitly redistributable fixtures and no production retrieval. Export only reviewed speaker labels, display text and relative playback timings. Exclude tool traces, prompts, citations to private sources, identifiers and user sessions. Publish the approved versioned file and page via the HOME-137 cluster-to-R2 sink. Fetch the file on Play as in HOME-198. The page needs no microphone, prompt input or inference endpoint. Give the publisher access only to approved artifacts. Book text, scans, embeddings, derived lore, graph data, summaries and campaign material must never enter public R2, build output, search indexes or replay assets.

## API disposition

Each block lists routes relative to its prefix. Identical paths on different upstreams retain distinct admission policies.

### Live gated corpus under `/api/grimoire`

The FastAPI package at `projects/grimoire/api/grimoire` serves the following reads, including image streaming at `GET /chunks/{chunk_id}/image`.

The same app serves the corpus views: the client-side Svelte bundle at `projects/grimoire/web/corpus`, with the paths of "Page ownership" at the root of the corpus host ([README](web/corpus/README.md)). Its fallback returns the bundle's shell for a view path and never answers under `/api`.

```text
GET /adventures
GET /adventures/{adventure_id}
GET /books
GET /books/{book_id}/adventures
GET /books/{book_id}/read
GET /books/{book_id}/sections
GET /chunks/{chunk_id}
GET /chunks/{chunk_id}/image
GET /entities
GET /entities/{entity_id}
GET /entities/{entity_id}/mentions
GET /entities/{entity_id}/relationships
GET /explore/ego
GET /search
```

`projects/grimoire/corpus` holds the service's image and chart. The Application `grimoire-corpus` deploys the chart with the workload disabled. Setting `enabled` renders the pod, its network policy and its 1Password items. Once the corpus views and read API serve under `/library`, the edge chart can enable `grimoire.libraryRouteEnabled`. Its route uses operator sign-in with its callback under `/library` and forwards that prefix to the corpus Service. The campaign app holds the rest of the host. The pod runs as `grimoire-api` with the database login `grimoire_corpus`. That login has SELECT on the shared corpus only: the tables that [grants.sql](data/resources/grants.sql) lists, without the rows of a campaign's own entities.

### Live campaign and operator API under `/api/grimoire`

The same package holds the campaign services these routes call: dice, initiative, session events, handouts, journal, voices, sheets, character facts, play embeddings and campaign search. `grimoire/app_campaign.py` registers the routes below on its own app, separate from the corpus app. The chart at `projects/grimoire/campaign` defaults every workload off. The deployed `grimoire-campaign` Application runs `api.replicas: 1`, resumes `grimoire-redact-transcripts`, serves `https://grimoire.jomcgi.dev` and enables `feedbackFiling`. Every route on it needs a verified human identity from the app itself, without an edge gate. The alias review routes take the bearer token of an operator. This includes the four library reads (`GET /books`, `/books/{book_id}/sections`, `/books/{book_id}/read` and `/chunks/{chunk_id}/image`), which the hub left to its private gateway. Two routes are open by design, because the join-link token in the body is the authority: `POST /join-links/inspect` and `POST /join-links/enroll`. An operator files feedback as a HOME issue in itsaplan (see "Feedback filing"). A session end queues fact extraction only when `GRIMOIRE_FACT_EXTRACTION_ENABLED` is `true`. Set it after the queue table exists.

The same app serves the friends bundle at `projects/grimoire/web/friends` (`grimoire/web.py`) at the root, the base of the live friends routes in "Page ownership". `GRIMOIRE_FRIENDS_WEB_DIR` names the built bundle. A bundle built for another base fails at startup. The API routes register first, then the join landing, then the fallback. The fallback returns the shell for an app path, a 404 for a missing asset, and never answers under `/api`, `/internal` or `/library`. Every response is `private` and holds no campaign data. The bundle routes check no identity.

`projects/grimoire/campaign` holds the image and chart of the campaign app and the workers. One image runs both: `serve` starts the API and `serve jobs <command>` runs one job. The chart's defaults keep every workload off: the API Deployment has 0 replicas, each worker CronJob is suspended, and the feature switches are false. The Application `grimoire-campaign` turns on the API (1 replica), the cookie origin `browser.origin` and the worker `grimoire-redact-transcripts` (`workers.resume`). The other workers stay suspended: the play embedder and the chunk loader call the embedder ([HOME-1852](https://factory-plan.jomcgi.dev/factory/issue/HOME-1852)), entity extraction and the verifier call a model ([HOME-1836](https://factory-plan.jomcgi.dev/factory/issue/HOME-1836)), fact extraction stays off, and the hierarchy backfill is manual. Chat and fact extraction stay off. The API runs as `grimoire-api` with the login `grimoire_api`. The workers run as `grimoire-worker` with the login `grimoire_worker`. Each workload has its own network policy. The API reads the issuer's JWKS from `factory-auth.jomcgi.dev` in-cluster through the edge Gateway's internal HTTPS listener (port 10443), trusting the `factory-auth-internal` ClusterTrustBundle via `SSL_CERT_FILE`; it has no direct path to the Authentik pods or the internet.

The edge chart (`projects/home-cluster/platform/edge/chart`, `grimoire-route.yaml`) routes the friends lane at the root of grimoire.jomcgi.dev, because only the `edge` namespace may hold a SecurityPolicy. Behind the login policy, it has one rule for each `browser_lane.py` prefix, a 404 at the edge for every other `/api` and `/internal` path, and the app at `/`. An anonymous, rate-limited route takes exactly `/join`, and an anonymous route on friends.jomcgi.dev redirects `/grimoire/<path>`. The operator routes are not on that lane, and stay behind Cloudflare Access. Its `grimoire.enabled` withdraws the lane.

The friends app has a corpus explorer ([HOME-1860](https://factory-plan.jomcgi.dev/factory/issue/HOME-1860)). `grimoire/corpus_friends.py` serves its read-only routes under `/api/grimoire/corpus` on the campaign app, on the browser lane. Each route needs the Grimoire identity. The routes read only the shared corpus (`is_global` entities), as the login `grimoire_corpus` (`CORPUS_DATABASE_URL`) in a read-only transaction. The app does not start without that URL. They apply no book-licence check: entity prose, mention text, chunk text and scans come back in full, and `text_withheld` does not apply. Scans use the corpus app's image path (`grimoire/images.py`). **Why.** Joe decided that the signed-in friends app is a private page for friends only and needs no licence checks ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1860#comment-29058)). The waiver applies only behind the friends sign-in. The anonymous join landing and the corpus app keep their gates. Corpus data, prose, scans and embeddings still never enter public R2, build output, search indexes or replay assets.

A DM can start a campaign from a book adventure ([HOME-1861](https://factory-plan.jomcgi.dev/factory/issue/HOME-1861)). `POST /campaigns` takes an optional `adventure_id`, and `GET, PUT /campaigns/{campaign_id}/adventure` read and change the link, for the DM only. The campaign reads do not return it, so a player does not learn the adventure. The prep view at `/campaigns/:campaignId/prep` lists the adventure's shared entities, NPCs, locations and creatures first, with the grants of each. A reveal uses the existing grant routes, so players see only what a grant gives them. The factory adds the column `campaign.adventure_id` to the restored schema in `data/resources/schema.sql`. **Why.** Joe chose campaigns from book adventures after the explorer ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1860#comment-29058)).

The `auth` package beside it under `api/` verifies identity for those routes. It validates an OIDC token against its issuer and audience, and it accepts a bearer token or a Cloudflare Access assertion. `grimoire/access.py` adds the friends cookie lane, which refuses a write from another origin, and `grimoire/accounts.py` maps a verified identity to its `app_user` row. `PLATFORM_AUTH_ENFORCEMENT_ENABLED` stays off until the `platform_auth` tables exist on the factory database.

Each sheet write requires `X-Grimoire-Expected-User-Id` with the `user.id` from `GET /lobby` when the editor opened. The API returns 422 if the header is missing and 409 if the authenticated account differs. The header grants no access.

`grimoire/join_landing.py` serves the anonymous join landing at `GET` and `POST /join` on the campaign app, after the API routes and before the bundle fallback, so the fallback cannot answer it. The landing moves the invitation token from the URL fragment into an HttpOnly cookie. A hub link (`friends.jomcgi.dev/grimoire/join#<token>`) therefore keeps working: the edge redirects it to `/join` and the browser keeps the fragment. `GRIMOIRE_AUTH_ORIGIN` sets the one enrollment redirect it accepts. The Grimoire Authentik blueprints are in `projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/` and render only when `grimoire.enabled` is set; the factory overlay sets it. A link without a recipient accepts only `GRIMOIRE_AUTH_ISSUER`.

The factory Authentik issues Grimoire tokens: issuer `https://factory-auth.jomcgi.dev/application/o/grimoire/`, client `grimoire-friends`. Only known people may sign in: members of the `discord-<server-id>` groups, operators, admins and accounts a Grimoire enrollment flow created (path `grimoire`). The factory Authentik also takes Discord sign-ups, so campaign creation stays open to everyone who can sign in (Joe, [HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841)). Its provider sends the account's email in lower case as the subject. The Job `grimoire-issuer-rewrite` (`data/resources/issuer.sql`) rewrites each restored `app_user` row that holds the hub issuer to that issuer and its own email as the subject. It skips a row whose email is a legacy `@username` label and logs their count. **Why.** Joe chose the factory issuer for the restored accounts ([HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841)). The factory Authentik cannot reproduce the hub's subjects, and its email scope always sends `email_verified: false`, so `accounts.py` cannot claim a restored row by email. An email is unique in the factory Authentik, and only an administrator changes it. Each enrollment and social sign-up refuses a used address. Social sign-in writes no user field. The edge answers 403 on the user interface and the stock user settings flow, and Authentik's `default_user_change_email` setting stays false (its default; blueprints cannot set it).

Alias review (`aliases.py`) is in the package too. `postgres_fixture.py` is a pytest plugin for the `*_postgres_test.py` files: it starts PostgreSQL 16 with pgvector from `@postgres_test` and creates the tables from the SQLModel metadata. It then adds the hub migration parts that the models do not hold: the `public_reader` role, column defaults, the one-active-session index and the inventory triggers.

```text
GET /alias-candidates
POST /alias-candidates/scan
POST /alias-candidates/{candidate_id}/approve
POST /alias-candidates/{candidate_id}/execute
POST /alias-candidates/{candidate_id}/reject
POST /alias-candidates/{candidate_id}/reopen
GET /books
GET /books/{book_id}/read
GET /books/{book_id}/sections
POST, GET /campaigns
GET /campaigns/{campaign_id}
GET, PUT /campaigns/{campaign_id}/adventure
POST, GET /campaigns/{campaign_id}/characters
POST /campaigns/{campaign_id}/characters/self
GET /campaigns/{campaign_id}/characters/{player_character_id}/sheets
POST /campaigns/{campaign_id}/characters/{player_character_id}/sheets/drafts
GET /campaigns/{campaign_id}/characters/{player_character_id}/sheets/options
PATCH /campaigns/{campaign_id}/characters/{player_character_id}/sheets/{sheet_version_id}
POST /campaigns/{campaign_id}/characters/{player_character_id}/sheets/{sheet_version_id}/approve
POST /campaigns/{campaign_id}/characters/{player_character_id}/sheets/{sheet_version_id}/return
POST /campaigns/{campaign_id}/characters/{player_character_id}/sheets/{sheet_version_id}/submit
GET /campaigns/{campaign_id}/entities
GET /campaigns/{campaign_id}/entities/{entity_id}
POST /campaigns/{campaign_id}/facts/{fact_id}/dispute
GET /campaigns/{campaign_id}/grants
POST /campaigns/{campaign_id}/grants/bulk
POST /campaigns/{campaign_id}/grants/preview
PATCH, DELETE /campaigns/{campaign_id}/grants/{grant_id}
POST /campaigns/{campaign_id}/handouts/uploads
GET, POST /campaigns/{campaign_id}/inventory
GET /campaigns/{campaign_id}/inventory/changes
PATCH, DELETE /campaigns/{campaign_id}/inventory/{item_id}
POST /campaigns/{campaign_id}/inventory/{item_id}/move
POST, GET /campaigns/{campaign_id}/invitations
DELETE /campaigns/{campaign_id}/invitations/{invitation_id}
POST, GET /campaigns/{campaign_id}/join-links
DELETE /campaigns/{campaign_id}/join-links/{link_id}
GET /campaigns/{campaign_id}/journal
GET /campaigns/{campaign_id}/knowledge/search
GET /campaigns/{campaign_id}/members
DELETE /campaigns/{campaign_id}/members/{member_id}
PUT /campaigns/{campaign_id}/members/{member_id}/character
GET, POST /campaigns/{campaign_id}/notes
GET, PATCH, DELETE /campaigns/{campaign_id}/notes/{note_id}
GET, POST /campaigns/{campaign_id}/sessions
PATCH /campaigns/{campaign_id}/sessions/{session_id}
POST, GET /campaigns/{campaign_id}/sessions/{session_id}/events
GET /campaigns/{campaign_id}/sessions/{session_id}/events/{event_id}/image
GET, PUT, DELETE /campaigns/{campaign_id}/sessions/{session_id}/initiative
POST /campaigns/{campaign_id}/sessions/{session_id}/initiative/advance
GET /campaigns/{campaign_id}/sessions/{session_id}/journal
POST /campaigns/{campaign_id}/sessions/{session_id}/rolls
GET, PUT /campaigns/{campaign_id}/sessions/{session_id}/transcript
POST /campaigns/{campaign_id}/sessions/{session_id}/utterances
PUT, DELETE, GET /campaigns/{campaign_id}/transcript/consent
GET, PATCH /campaigns/{campaign_id}/transcript/settings
GET /campaigns/{campaign_id}/voices
PUT, DELETE /campaigns/{campaign_id}/voices/{speaker_key}
GET /chunks/{chunk_id}
GET /chunks/{chunk_id}/image
GET /corpus/adventures
GET /corpus/adventures/{adventure_id}
GET /corpus/books
GET /corpus/books/{book_id}
GET /corpus/chunks/{chunk_id}
GET /corpus/chunks/{chunk_id}/image
GET /corpus/entities
GET /corpus/entities/{entity_id}
GET /corpus/entities/{entity_id}/mentions
GET /corpus/entities/{entity_id}/relationships
GET /corpus/graph
GET /corpus/graph/ego
GET /corpus/search
POST, GET /feedback
GET /feedback/roadmap
POST /feedback/{feedback_id}/dismiss
POST /feedback/{feedback_id}/file
PUT, DELETE /feedback/{feedback_id}/vote
POST /invitations/{invitation_id}/{decision}
POST /join-links/enroll
POST /join-links/inspect
POST /join-links/redeem
GET /lobby
```

### Feedback filing

Joe decided on 2026-12-06 that feedback goes to itsaplan project HOME, not GitHub ([HOME-1859](https://factory-plan.jomcgi.dev/factory/issue/HOME-1859#comment-29000)). Triage stays manual. An operator's "File issue" sends only the operator's title and body, a fixed footer, and the labels `Grimoire` (the Area label) and `feedback` to the Backlog column. The sender's identity, email, page and campaign stay in Grimoire. A HOME issue can reach the public factory storyboard, so the operator writes public text.

```mermaid
flowchart LR
  op[Operator inbox] -->|POST /feedback/id/file| api[Grimoire API]
  api -->|create, x-api-key| plan[itsaplan api :3000]
  roadmap[Roadmap read] -->|every 10 min, GET /issues/id| plan
  plan -->|Done / Canceled column| roadmap
```

The factory chart's itsaplan bootstrap keeps the agent `grimoire-feedback` with work_items read and create in HOME only. It creates the `feedback` label and copies the agent's key into Secret `grimoire/grimoire-feedback-itsaplan`. The API mounts that key and reads it on each call. Its network policy adds only the itsaplan api on port 3000. `grimoire.feedbackFiling.enabled` in the campaign chart and `grimoireFeedback.enabled` in the factory chart are the switches. The row stores the issue's itsaplan id in `feedback.tracker_issue_id` and its HOME number in `issue_number`. `data/resources/schema.sql` adds the column after every sync. The one hub-era row filed on GitHub keeps a null tracker id, its GitHub link and its last state. The roadmap shows no link for a HOME issue, because itsaplan is behind Authentik.

### Internal chat under `/internal/grimoire-chat`

Session, message and transcript move to private live use. Drop share, shared snapshot lookup and fork. Each route needs a verified identity (401 without a credential) and a live membership in the session's campaign. Retrieval uses that member's grants. The campaign app mounts the routes when `GRIMOIRE_CHAT_ENABLED` is `true`. `python -m grimoire_chat.schema` creates the empty `grimoire_chat` tables.

```text
POST /message
POST /session
GET /transcript
```

The shared account calls remain live under `/api/auth/platform`. Preserve these operations, with the existing permissions for each one:

```text
GET /self
GET /management/users
GET /management/invitations
GET /management/invitation
GET /management/permissions
POST /commands
POST /invitations/{invitation_id}/deliver
```

The identity provider calls the enrollment callbacks. Each one carries its own capability and stays off the browser lane:

```text
POST /enrollment/validate
POST /enrollment/complete
POST /enrollment/acknowledge
```

`api/auth/platform` holds the router, its services and the `platform_auth` tables. No API process mounts the router yet. The restored dump holds schema `grimoire` only, so `python -m auth.platform.schema` creates the tables empty, and no hub account row moves.

## Transfer and cutover

The hub is retired ([HOME-262](https://factory-plan.jomcgi.dev/factory/issue/HOME-262)) and serves no Grimoire traffic. The transfer source is the export run `20261121T173132Z` in the private R2 bucket `grimoire`. No newer hub state exists, so the cutover has no freeze, no final delta and no reconcile back to the hub.

```mermaid
flowchart LR
  run[R2 run under migration/] -->|restore Job| db[(grimoire)]
  run -->|object copy, HOME-1827| private[grimoire-private]
  db --> proof[backup restores]
  proof --> corpus[corpus service on, route off]
  private --> corpus
  corpus -->|in-cluster smoke test| route[route on]
```

1. Restore the dump with the [runbook](deploy/README.md#restore-a-dump). The Job compares foreign keys, pgvector indexes and the source inventory.
   Done on 2026-12-05 (Job `grimoire-restore-20261205213500`): 33 tables, 57 valid foreign keys and no pgvector index, as in the source. The inventory matched except the pgvector version line: 0.8.1 on the hub, 0.8.6 here.
2. Copy the run's objects to `grimoire-private` and compare each with `SHA256SUMS` ([HOME-1827](https://factory-plan.jomcgi.dev/factory/issue/HOME-1827)).
   Done on 2026-12-05 (Job `grimoire-object-copy-20261205220500`): 6152 objects match. rclone's first attempt had 156 `object not found` errors and its second attempt succeeded.
3. Restore a factory backup of the restored database and compare its inventory ([runbook](deploy/README.md#restore-a-backup)).
   Done on 2026-12-05: Backup `grimoire-after-restore-20261205` restored into `grimoire-recovered`, and the two inventories (91 lines) were identical.
4. Turn a service on with its route off. Check representative vector searches, reader links and images in the cluster.
5. Turn its route on. Confirm the access boundaries on the production host.

Each service takes steps 4 and 5 on its own. The friends campaign service (`grimoire.jomcgi.dev`) went live first, while `grimoire-corpus` remains off (`enabled: false`, edge `grimoire.libraryRouteEnabled: false`). Enable remaining writers and schedules once their dependencies are ready.

Rollback is the route value: turn it off, and the data stays. For a bad restore, restore the run again into a new database. The retained hub Postgres volumes and object store are the last resort; restoring them needs the hub brought back under [HOME-128](https://factory-plan.jomcgi.dev/factory/issue/HOME-128).

Treat every dump, object manifest, private object copy and restore log as restricted migration material. Scope the transfer identity to private storage. Copyrighted text, scans and book-derived entities, adventures, summaries and embeddings stay outside the public sink throughout.

## Follow-up HOME issues

The slices are filed under [HOME-178](https://factory-plan.jomcgi.dev/factory/issue/HOME-178) in dependency order. Each issue holds its slice's numbered Done when criteria below ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-257#comment-4196)).

### Provision factory data and private runtime

Tracked in [HOME-394](https://factory-plan.jomcgi.dev/factory/issue/HOME-394). [HOME-484](https://factory-plan.jomcgi.dev/factory/issue/HOME-484) adds the hub migration run. A suspended hub CronWorkflow writes the dump, a copy of the bucket's objects and `SHA256SUMS` under `migration/` of the private R2 bucket `grimoire`. The factory restore and a checksum Job read the newest complete run with a read-only R2 key. An on-demand copy Job writes the run's objects to the private Garage bucket `grimoire-private` under their original keys and checks each one against `SHA256SUMS` ([HOME-1827](https://factory-plan.jomcgi.dev/factory/issue/HOME-1827)). The key is staged off until its 1Password item exists. The rehearsal on real data follows [the runbook](deploy/README.md#the-hub-migration-run).

1. A restore Job restores a dump into the factory database, keeping identity relationships and pgvector indexes. CI restores a synthetic dump with pgvector data and checks both. The Job's network policy allows the DNS and database egress it needs.
2. API and worker service accounts reach only required stores and inference endpoints. Their network policies allow only those peers, and the chart grants their database access. Backups are configured, and the runbook says how to restore one.

### Move gated corpus and images

Tracked in [HOME-395](https://factory-plan.jomcgi.dev/factory/issue/HOME-395).

1. Every gated page and API above resolves existing book, entity and adventure IDs including chunk permalinks.
2. Missing or expired admission denies direct content and image reads. Authorized images render with hub imgproxy disabled.

### Move campaign, operator and account tools

Tracked in [HOME-396](https://factory-plan.jomcgi.dev/factory/issue/HOME-396).

1. Test operator, GM, player and nonmember flows through OIDC, invitations, sheets, initiative, handouts, dice, journal, sessions and transcripts.
2. Route inventory leak tests pass and private retrieval respects grants. Workers resume from restored state.

### Publish static landing and replay

Tracked in [HOME-397](https://factory-plan.jomcgi.dev/factory/issue/HOME-397).

1. Reviewed original assets and an approved transcript reach public R2 through HOME-137. Audit the complete artifact manifest for restricted material.
2. Playback loads on intent and completes with the live API offline. Legacy public chat writes and shared snapshot links are retired.

### Cut over

Tracked in [HOME-398](https://factory-plan.jomcgi.dev/factory/issue/HOME-398).

1. The restored database and the copied objects pass their checks, and a factory backup restores.
2. Access boundaries hold on the production hosts.
3. Factory ingestion, campaign writes and static playback work. Record path ownership for HOME-261.
