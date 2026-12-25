# Discord safety, authorization and redaction audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `a9c69256f6`](https://github.com/jomcgi-org/homelab/blob/a9c69256f6c3d138fedb5911c98d0c89043bcde8/docs/audits/2026-12-12-w8-invariants-factory-discord.md)._

Source review at `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Evidence links identify implementation and test bodies. Test cases below describe assertions in the checkout. Runtime enforcement and deployed policy values were not measured.

## Prioritized follow-ups

**P1 · Resolve the retention deadline.** Unsettled input becomes eligible for storage after one hour. The expiry test explicitly expects storage. Exercise a delayed refusal spanning that deadline and check every retained copy. Specify whether unresolved content may leave the bridge before classification. [ingest.go:66](../../projects/factory/discord/ingest.go#L66-L68), [ingest.go:222](../../projects/factory/discord/ingest.go#L222-L238), [retention_test.go:86](../../projects/factory/discord/retention_test.go#L86-L100).

**P2 · Bound aggregate channel placement work.** Each unknown channel can start a lookup. The pending-message cap applies separately to each channel. Add a multi-channel test with blocked reads and verify a defined total bound, fail-closed overflow and recovery after reads finish. [operator.go:96](../../projects/factory/discord/operator.go#L96-L117), [operator.go:125](../../projects/factory/discord/operator.go#L125-L153).

**P2 · Exercise image redirect policy.** Initial and redirected URLs share an HTTPS host, port and userinfo check. Add a transport-level redirect-chain case and assert that a refused destination receives zero requests and the attachment is reported missing. [images.go:116](../../projects/factory/discord/images.go#L116-L146), [images_test.go:71](../../projects/factory/discord/images_test.go#L71-L140).

**Message admission.** The bridge places operator channels before public routing. Operator identity is bound to a configured user ID, with bot, webhook and forwarded content excluded. Unknown parents hold messages pending lookup. [bridge.go:248](../../projects/factory/discord/bridge.go#L248-L313), [operator.go:83](../../projects/factory/discord/operator.go#L83-L166), [operator_test.go:291](../../projects/factory/discord/operator_test.go#L291).

**Redaction across time.** Ingestion and settlement are separate. A refusal must affect subsequent context, stored lines and history reconstruction. The deadline exception above matters even when the ordinary refusal path succeeds. [bridge.go:407](../../projects/factory/discord/bridge.go#L407-L455), [ingest.go:222](../../projects/factory/discord/ingest.go#L222-L238), [retention_test.go:149](../../projects/factory/discord/retention_test.go#L149).

**Off-record turns.** Mode selection and expiry control which session handles a turn. Footer recognition lets historical readers identify an off-record reply after in-memory state disappears. [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85-L117), [unsafe.go:254](../../projects/factory/discord/unsafe.go#L254-L311), [unsafe_test.go:344](../../projects/factory/discord/unsafe_test.go#L344).

**Server-bound tools.** The bridge records session placement before a tool call. Tool authorization depends on binding the authenticated actor to that placement and enforcing the storage silo for the requested operation. [sessions.go:11](../../projects/factory/discord/sessions.go#L11-L60), [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210-L354), [notes/notes_test.go:251](../../projects/factory/discord/notes/notes_test.go#L251).

**Database isolation.** History SQL selects a server-specific connection and prepares a single statement inside a read-only transaction with a timeout. The database grants and row policies are part of this boundary. [archive/sql.go:54](../../projects/factory/discord/archive/sql.go#L54-L101), [archive/store.go:69](../../projects/factory/discord/archive/store.go#L69-L162), [archive/sql_test.go:70](../../projects/factory/discord/archive/sql_test.go#L70).

**Publishing.** An artifact tool call crosses an actor authentication boundary. Sharing adds a separate reaction and channel-key check before signing a private object link. [artifacts/mcp.go:75](../../projects/factory/discord/artifacts/mcp.go#L75-L137), [share.go:187](../../projects/factory/discord/share.go#L187-L230), [artifacts/share_test.go:93](../../projects/factory/discord/artifacts/share_test.go#L93).

**Browser rendering.** Notes pass through URL filtering before rendering. Graph data enters an HTML script element, so its serialization also needs an escaping test. [notesview/render.go:111](../../projects/factory/discord/notesview/render.go#L111-L203), [notesview/templates/graph.html:4](../../projects/factory/discord/notesview/templates/graph.html#L4-L6), [notesview/notesview_test.go:359](../../projects/factory/discord/notesview/notesview_test.go#L359).

**Diagram rendering.** The renderer checks chart objects recursively, filters diagram syntax, and inspects generated SVG before rasterization. A test of PNG transport alone exercises a different boundary. [render/src/main.rs:35](../../projects/factory/discord/render/src/main.rs#L35-L94), [render/src/main.rs:395](../../projects/factory/discord/render/src/main.rs#L395-L455), [render_test.go:129](../../projects/factory/discord/render_test.go#L129).

## Boundary and coverage inventory

### actions_test.go

- Parse Actions Is Strict. [actions_test.go:14](../../projects/factory/discord/actions_test.go#L14-L46) · [actions.go:114](../../projects/factory/discord/actions.go#L114), [actions.go:135](../../projects/factory/discord/actions.go#L135), [actions.go:152](../../projects/factory/discord/actions.go#L152).
- Take Actions Takes One Of Each Kind. [actions_test.go:48](../../projects/factory/discord/actions_test.go#L48-L63) · [actions.go:186](../../projects/factory/discord/actions.go#L186), [actions.go:249](../../projects/factory/discord/actions.go#L249).
- RESTAction Calls. [actions_test.go:65](../../projects/factory/discord/actions_test.go#L65-L106) · [rest.go:197](../../projects/factory/discord/rest.go#L197), [rest.go:206](../../projects/factory/discord/rest.go#L206), [rest.go:108](../../projects/factory/discord/rest.go#L108), [rest.go:225](../../projects/factory/discord/rest.go#L225).
- ATurn Replies In The Thread Then Reacts And Pins. [actions_test.go:162](../../projects/factory/discord/actions_test.go#L162-L178).
- Refused Actions Fail Softly. [actions_test.go:180](../../projects/factory/discord/actions_test.go#L180-L200).
- An Action Only Answer. [actions_test.go:202](../../projects/factory/discord/actions_test.go#L202-L219).
- Without An Actor Blocks Stay Text. [actions_test.go:221](../../projects/factory/discord/actions_test.go#L221-L227).

### archive/archive_test.go

- Joe Reader Sees Only Joe. [archive/archive_test.go:110](../../projects/factory/discord/archive/archive_test.go#L110-L143) · [archive/store.go:69](../../projects/factory/discord/archive/store.go#L69).
- Upsert Is Idempotent And Keeps The Newest Edit. [archive/archive_test.go:145](../../projects/factory/discord/archive/archive_test.go#L145-L174) · [archive/store.go:163](../../projects/factory/discord/archive/store.go#L163), [archive/read.go:231](../../projects/factory/discord/archive/read.go#L231).
- Edit And Delete. [archive/archive_test.go:176](../../projects/factory/discord/archive/archive_test.go#L176-L222) · [archive/store.go:233](../../projects/factory/discord/archive/store.go#L233), [archive/store.go:252](../../projects/factory/discord/archive/store.go#L252), [archive/store.go:163](../../projects/factory/discord/archive/store.go#L163), [archive/read.go:231](../../projects/factory/discord/archive/read.go#L231).
- Reconcile Marks Missing Messages Deleted. [archive/archive_test.go:224](../../projects/factory/discord/archive/archive_test.go#L224-L245) · [archive/store.go:280](../../projects/factory/discord/archive/store.go#L280), [archive/read.go:185](../../projects/factory/discord/archive/read.go#L185), [archive/store.go:327](../../projects/factory/discord/archive/store.go#L327).
- Search Filters. [archive/archive_test.go:247](../../projects/factory/discord/archive/archive_test.go#L247-L298) · [archive/read.go:116](../../projects/factory/discord/archive/read.go#L116).
- Around And Day. [archive/archive_test.go:300](../../projects/factory/discord/archive/archive_test.go#L300-L325) · [archive/read.go:185](../../projects/factory/discord/archive/read.go#L185), [archive/read.go:231](../../projects/factory/discord/archive/read.go#L231).
- Scope. [archive/archive_test.go:327](../../projects/factory/discord/archive/archive_test.go#L327-L358) · [archive/read.go:116](../../projects/factory/discord/archive/read.go#L116), [archive/read.go:185](../../projects/factory/discord/archive/read.go#L185), [archive/read.go:231](../../projects/factory/discord/archive/read.go#L231).
- Caps. [archive/archive_test.go:360](../../projects/factory/discord/archive/archive_test.go#L360-L385) · [archive/store.go:163](../../projects/factory/discord/archive/store.go#L163), [archive/read.go:116](../../projects/factory/discord/archive/read.go#L116).
- Purge. [archive/archive_test.go:387](../../projects/factory/discord/archive/archive_test.go#L387-L399) · [archive/store.go:299](../../projects/factory/discord/archive/store.go#L299), [archive/read.go:116](../../projects/factory/discord/archive/read.go#L116).
- MCPAuth. [archive/archive_test.go:440](../../projects/factory/discord/archive/archive_test.go#L440-L467).
- MCPCalls. [archive/archive_test.go:469](../../projects/factory/discord/archive/archive_test.go#L469-L499) · [archive/mcp.go:162](../../projects/factory/discord/archive/mcp.go#L162).
- Proposal Confirmation. [archive/archive_test.go:503](../../projects/factory/discord/archive/archive_test.go#L503-L552) · [archive/proposals.go:43](../../projects/factory/discord/archive/proposals.go#L43), [archive/proposals.go:86](../../projects/factory/discord/archive/proposals.go#L86), [archive/proposals.go:120](../../projects/factory/discord/archive/proposals.go#L120).
- Day Cursor At Text Budget. [archive/archive_test.go:554](../../projects/factory/discord/archive/archive_test.go#L554-L590) · [archive/store.go:163](../../projects/factory/discord/archive/store.go#L163), [archive/read.go:231](../../projects/factory/discord/archive/read.go#L231).
- Malformed Day Arguments. [archive/archive_test.go:592](../../projects/factory/discord/archive/archive_test.go#L592-L608) · [archive/mcp.go:286](../../projects/factory/discord/archive/mcp.go#L286).

### archive/failures_test.go

- Record Failure Keeps Nothing Of AGloves Off Turn. [archive/failures_test.go:15](../../projects/factory/discord/archive/failures_test.go#L15-L53) · [archive/failures.go:60](../../projects/factory/discord/archive/failures.go#L60), [archive/failures.go:133](../../projects/factory/discord/archive/failures.go#L133).
- Failures Window Limit And Retention. [archive/failures_test.go:55](../../projects/factory/discord/archive/failures_test.go#L55-L87) · [archive/failures.go:60](../../projects/factory/discord/archive/failures.go#L60), [archive/failures.go:133](../../projects/factory/discord/archive/failures.go#L133).
- Failure Table Grants. [archive/failures_test.go:91](../../projects/factory/discord/archive/failures_test.go#L91-L113) · [archive/failures.go:60](../../projects/factory/discord/archive/failures.go#L60), [archive/store.go:299](../../projects/factory/discord/archive/store.go#L299).
- Turn Failures Tool. [archive/failures_test.go:115](../../projects/factory/discord/archive/failures_test.go#L115-L132) · [archive/failures.go:60](../../projects/factory/discord/archive/failures.go#L60).

### archive/sql_test.go

- SQLAggregates. [archive/sql_test.go:34](../../projects/factory/discord/archive/sql_test.go#L34-L67).
- SQLRow Security. [archive/sql_test.go:70](../../projects/factory/discord/archive/sql_test.go#L70-L146).
- SQLRejects. [archive/sql_test.go:148](../../projects/factory/discord/archive/sql_test.go#L148-L195).
- SQLTimeout. [archive/sql_test.go:197](../../projects/factory/discord/archive/sql_test.go#L197-L222).
- SQLCaps. [archive/sql_test.go:224](../../projects/factory/discord/archive/sql_test.go#L224-L247).
- MCPSQL. [archive/sql_test.go:249](../../projects/factory/discord/archive/sql_test.go#L249-L267).

### archive_test.go

- Archiver Live Events. [archive_test.go:109](../../projects/factory/discord/archive_test.go#L109-L166) · [archive.go:169](../../projects/factory/discord/archive.go#L169).
- Archiver Drops When The Queue Is Full. [archive_test.go:168](../../projects/factory/discord/archive_test.go#L168-L181) · [archive.go:169](../../projects/factory/discord/archive.go#L169).
- Archiver Page. [archive_test.go:183](../../projects/factory/discord/archive_test.go#L183-L218) · [archive.go:329](../../projects/factory/discord/archive.go#L329).

### artifacts/artifacts_test.go

- Rejects Callers Without AValid Actor JWT. [artifacts/artifacts_test.go:126](../../projects/factory/discord/artifacts/artifacts_test.go#L126-L139).
- Rejects Browser Origins. [artifacts/artifacts_test.go:141](../../projects/factory/discord/artifacts/artifacts_test.go#L141-L154).
- Initialize And Tools List. [artifacts/artifacts_test.go:156](../../projects/factory/discord/artifacts/artifacts_test.go#L156-L170).
- Template Pages Load Only From Lib. [artifacts/artifacts_test.go:174](../../projects/factory/discord/artifacts/artifacts_test.go#L174-L217) · [artifacts/mcp.go:167](../../projects/factory/discord/artifacts/mcp.go#L167).
- Put List Delete. [artifacts/artifacts_test.go:219](../../projects/factory/discord/artifacts/artifacts_test.go#L219-L258) · [artifacts/mcp.go:167](../../projects/factory/discord/artifacts/mcp.go#L167).
- Put Refusals. [artifacts/artifacts_test.go:260](../../projects/factory/discord/artifacts/artifacts_test.go#L260-L298) · [artifacts/mcp.go:167](../../projects/factory/discord/artifacts/mcp.go#L167).
- Content Type Comes From The Extension. [artifacts/artifacts_test.go:300](../../projects/factory/discord/artifacts/artifacts_test.go#L300-L310) · [artifacts/artifacts.go:80](../../projects/factory/discord/artifacts/artifacts.go#L80).
- Private Files Go Under Private. [artifacts/artifacts_test.go:314](../../projects/factory/discord/artifacts/artifacts_test.go#L314-L339) · [artifacts/mcp.go:167](../../projects/factory/discord/artifacts/mcp.go#L167).
- Put Decoded Size. [artifacts/artifacts_test.go:341](../../projects/factory/discord/artifacts/artifacts_test.go#L341-L380) · [artifacts/s3.go:36](../../projects/factory/discord/artifacts/s3.go#L36).
- Clean Path Boundaries. [artifacts/artifacts_test.go:382](../../projects/factory/discord/artifacts/artifacts_test.go#L382-L402) · [artifacts/artifacts.go:80](../../projects/factory/discord/artifacts/artifacts.go#L80).

### artifacts/lint_test.go

- Lint Passes The House Pages. [artifacts/lint_test.go:16](../../projects/factory/discord/artifacts/lint_test.go#L16-L41) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- Lint Warns Without The House Stylesheet. [artifacts/lint_test.go:43](../../projects/factory/discord/artifacts/lint_test.go#L43-L54) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- Lint Names Emoji. [artifacts/lint_test.go:56](../../projects/factory/discord/artifacts/lint_test.go#L56-L66) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- Lint Warns On APrivate Palette. [artifacts/lint_test.go:68](../../projects/factory/discord/artifacts/lint_test.go#L68-L88) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- The Template Links The Newest House. [artifacts/lint_test.go:90](../../projects/factory/discord/artifacts/lint_test.go#L90-L105) · [artifacts/lint.go:28](../../projects/factory/discord/artifacts/lint.go#L28).
- Lint Warns On An Old House Version. [artifacts/lint_test.go:107](../../projects/factory/discord/artifacts/lint_test.go#L107-L115) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- Lint Names Colour Literals. [artifacts/lint_test.go:117](../../projects/factory/discord/artifacts/lint_test.go#L117-L152) · [artifacts/lint.go:58](../../projects/factory/discord/artifacts/lint.go#L58).
- Put Returns Warnings And Stores The File. [artifacts/lint_test.go:154](../../projects/factory/discord/artifacts/lint_test.go#L154-L177) · [artifacts/mcp.go:167](../../projects/factory/discord/artifacts/mcp.go#L167).

### artifacts/share_test.go

- Presign Matches The AWSExample. [artifacts/share_test.go:14](../../projects/factory/discord/artifacts/share_test.go#L14-L21) · [artifacts/share.go:73](../../projects/factory/discord/artifacts/share.go#L73).
- Link Signs The Forwarded Request. [artifacts/share_test.go:37](../../projects/factory/discord/artifacts/share_test.go#L37-L73) · [artifacts/share.go:41](../../projects/factory/discord/artifacts/share.go#L41), [artifacts/s3.go:79](../../projects/factory/discord/artifacts/s3.go#L79), [artifacts/share.go:73](../../projects/factory/discord/artifacts/share.go#L73).
- Link Refuses Bad Lifetimes And An Empty Key. [artifacts/share_test.go:75](../../projects/factory/discord/artifacts/share_test.go#L75-L91) · [artifacts/share.go:41](../../projects/factory/discord/artifacts/share.go#L41), [artifacts/artifacts.go:47](../../projects/factory/discord/artifacts/artifacts.go#L47).
- Share Key Allows Only The Current Channel. [artifacts/share_test.go:93](../../projects/factory/discord/artifacts/share_test.go#L93-L123) · [artifacts/share.go:101](../../projects/factory/discord/artifacts/share.go#L101), [artifacts/artifacts.go:47](../../projects/factory/discord/artifacts/artifacts.go#L47).
- Link Escapes Key. [artifacts/share_test.go:125](../../projects/factory/discord/artifacts/share_test.go#L125-L149) · [artifacts/share.go:41](../../projects/factory/discord/artifacts/share.go#L41), [artifacts/s3.go:79](../../projects/factory/discord/artifacts/s3.go#L79).

### artifacts/sigv4_test.go

- Signature Is Stable. [artifacts/sigv4_test.go:14](../../projects/factory/discord/artifacts/sigv4_test.go#L14-L39) · [artifacts/s3.go:36](../../projects/factory/discord/artifacts/s3.go#L36), [artifacts/s3.go:79](../../projects/factory/discord/artifacts/s3.go#L79).

### backfill_test.go

- Backfill Runs After Ready Then Each Interval. [backfill_test.go:116](../../projects/factory/discord/backfill_test.go#L116-L167).
- Backfill Survives AFailing Server. [backfill_test.go:169](../../projects/factory/discord/backfill_test.go#L169-L187).
- Backfill Skips Days The Ingestor Stored. [backfill_test.go:189](../../projects/factory/discord/backfill_test.go#L189-L215) · [history.go:676](../../projects/factory/discord/history.go#L676), [hindsight.go:84](../../projects/factory/discord/hindsight.go#L84), [bridge.go:51](../../projects/factory/discord/bridge.go#L51).
- Import Turns AWorker Panic Into An Error. [backfill_test.go:224](../../projects/factory/discord/backfill_test.go#L224-L232) · [history.go:354](../../projects/factory/discord/history.go#L354).
- Parse Policy Checks Ingest Since. [backfill_test.go:234](../../projects/factory/discord/backfill_test.go#L234-L242) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Backfill Paces Every Call. [backfill_test.go:245](../../projects/factory/discord/backfill_test.go#L245-L273) · [history.go:354](../../projects/factory/discord/history.go#L354).

### blocked_test.go

- Content Blocked Needs AFailed Task With The Reason. [blocked_test.go:18](../../projects/factory/discord/blocked_test.go#L18-L35) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [agent.go:63](../../projects/factory/discord/agent.go#L63).
- ALimited Turn Says When To Try Again. [blocked_test.go:39](../../projects/factory/discord/blocked_test.go#L39-L65) · [bridge.go:383](../../projects/factory/discord/bridge.go#L383), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [bridge.go:1034](../../projects/factory/discord/bridge.go#L1034), [bridge.go:1070](../../projects/factory/discord/bridge.go#L1070).
- ABlocked Turn Says So And Leaves The Message Out Of Later Turns. [blocked_test.go:70](../../projects/factory/discord/blocked_test.go#L70-L96).
- Kagent Operator Drops ASession The Filter Refused. [blocked_test.go:119](../../projects/factory/discord/blocked_test.go#L119-L166) · [agent.go:63](../../projects/factory/discord/agent.go#L63), [operator.go:323](../../projects/factory/discord/operator.go#L323), [operator.go:409](../../projects/factory/discord/operator.go#L409), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).

### bridge_test.go

- Only ATagged Message In An Allowlisted Server Starts ATurn. [bridge_test.go:94](../../projects/factory/discord/bridge_test.go#L94-L119) · [bridge.go:248](../../projects/factory/discord/bridge.go#L248).
- An Untagged Message Is Neither Answered Nor Retained. [bridge_test.go:121](../../projects/factory/discord/bridge_test.go#L121-L132) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ATurn Recalls The Server And Replies Without Mentions. [bridge_test.go:134](../../projects/factory/discord/bridge_test.go#L134-L165).
- The Prompt Carries The Server And Channel. [bridge_test.go:169](../../projects/factory/discord/bridge_test.go#L169-L197) · [places.go:60](../../projects/factory/discord/places.go#L60).
- AFailed Turn Replies AFixed Text And Retains Nothing. [bridge_test.go:199](../../projects/factory/discord/bridge_test.go#L199-L206) · [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Limits And Repeats Start No Turn. [bridge_test.go:208](../../projects/factory/discord/bridge_test.go#L208-L241) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Reply Is Clipped And Never Empty. [bridge_test.go:243](../../projects/factory/discord/bridge_test.go#L243-L254) · [rest.go:108](../../projects/factory/discord/rest.go#L108).
- Server And Global Limits And Old Messages Start No Turn. [bridge_test.go:285](../../projects/factory/discord/bridge_test.go#L285-L327) · [policy.go:98](../../projects/factory/discord/policy.go#L98), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- Notices Do Not Block The Gateway. [bridge_test.go:331](../../projects/factory/discord/bridge_test.go#L331-L375) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AWorker Shows Typing While ATurn Runs. [bridge_test.go:387](../../projects/factory/discord/bridge_test.go#L387-L398) · [bridge.go:522](../../projects/factory/discord/bridge.go#L522).
- Operator Skips User And Server Limits. [bridge_test.go:401](../../projects/factory/discord/bridge_test.go#L401-L437) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).

### catchup_test.go

- Catch Up Answers Joes Unanswered Tags Once. [catchup_test.go:47](../../projects/factory/discord/catchup_test.go#L47-L104) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [catchup.go:40](../../projects/factory/discord/catchup.go#L40), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Catch Up Needs Joes ID. [catchup_test.go:107](../../projects/factory/discord/catchup_test.go#L107-L113) · [catchup.go:40](../../projects/factory/discord/catchup.go#L40).
- Catch Up Leaves Gloves Off Tags Unanswered. [catchup_test.go:117](../../projects/factory/discord/catchup_test.go#L117-L160) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [catchup.go:40](../../projects/factory/discord/catchup.go#L40), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Catch Up Fails Closed Without The Earlier Page. [catchup_test.go:166](../../projects/factory/discord/catchup_test.go#L166-L189) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [catchup.go:40](../../projects/factory/discord/catchup.go#L40), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Catch Up Skips Tag With Reply On Fourth Page. [catchup_test.go:205](../../projects/factory/discord/catchup_test.go#L205-L236) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [discord.go:32](../../projects/factory/discord/discord.go#L32), [catchup.go:40](../../projects/factory/discord/catchup.go#L40), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Catch Up Answers ATag With An Unfinished Live Message. [catchup_test.go:240](../../projects/factory/discord/catchup_test.go#L240-L271) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [catchup.go:40](../../projects/factory/discord/catchup.go#L40), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Catch Up Keeps ARunning Turns Live Message. [catchup_test.go:275](../../projects/factory/discord/catchup_test.go#L275-L298) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [catchup.go:40](../../projects/factory/discord/catchup.go#L40).

### channel_test.go

- ATurn After The Channel Was Retained Still Gets The Friends Messages. [channel_test.go:90](../../projects/factory/discord/channel_test.go#L90-L109) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:211](../../projects/factory/discord/ingest.go#L211), [ingest.go:276](../../projects/factory/discord/ingest.go#L276).
- Lines Stop At Bosuns Last Message And Are Oldest First. [channel_test.go:111](../../projects/factory/discord/channel_test.go#L111-L125).
- Lines Are Capped Newest Kept. [channel_test.go:127](../../projects/factory/discord/channel_test.go#L127-L179) · [archive.go:298](../../projects/factory/discord/archive.go#L298).
- ARestarted Bridge Gets The Channel From Discord. [channel_test.go:183](../../projects/factory/discord/channel_test.go#L183-L191).
- AFailed History Read Falls Back To The Ingest Buffer. [channel_test.go:193](../../projects/factory/discord/channel_test.go#L193-L203) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [bridge.go:269](../../projects/factory/discord/bridge.go#L269).
- AServer Without Ingest Reads No History. [channel_test.go:205](../../projects/factory/discord/channel_test.go#L205-L216).
- Lines Carry Reply To Placeholders And Names And Skip Bots. [channel_test.go:218](../../projects/factory/discord/channel_test.go#L218-L251) · [places.go:60](../../projects/factory/discord/places.go#L60).

### clients_test.go

- Hindsight Recalls The Server And Retains In The Channel. [clients_test.go:27](../../projects/factory/discord/clients_test.go#L27-L87) · [hindsight.go:111](../../projects/factory/discord/hindsight.go#L111), [hindsight.go:134](../../projects/factory/discord/hindsight.go#L134), [hindsight.go:144](../../projects/factory/discord/hindsight.go#L144).
- Gateway Identifies Dispatches And Stops On AFatal Code. [clients_test.go:91](../../projects/factory/discord/clients_test.go#L91-L184) · [bridge.go:248](../../projects/factory/discord/bridge.go#L248), [gateway.go:109](../../projects/factory/discord/gateway.go#L109), [explore.go:64](../../projects/factory/discord/explore.go#L64), [discord.go:131](../../projects/factory/discord/discord.go#L131).
- Kagent Turn Answers And Deletes Its Session. [clients_test.go:200](../../projects/factory/discord/clients_test.go#L200-L250).
- Policy Requires Every Limit. [clients_test.go:253](../../projects/factory/discord/clients_test.go#L253-L271) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Clear Commands Empties The Applications Commands. [clients_test.go:275](../../projects/factory/discord/clients_test.go#L275-L301) · [rest.go:257](../../projects/factory/discord/rest.go#L257).
- Discord Turn Metadata. [clients_test.go:314](../../projects/factory/discord/clients_test.go#L314-L340) · [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Gateway Reconnect. [clients_test.go:342](../../projects/factory/discord/clients_test.go#L342-L471) · [bridge.go:248](../../projects/factory/discord/bridge.go#L248), [gateway.go:340](../../projects/factory/discord/gateway.go#L340).

### cmd/discord-bridge/backfill_test.go

- New Backfill Reads The Environment. [cmd/discord-bridge/backfill_test.go:12](../../projects/factory/discord/cmd/discord-bridge/backfill_test.go#L12-L40) · [cmd/discord-bridge/backfill.go:23](../../projects/factory/discord/cmd/discord-bridge/backfill.go#L23).

### credits_test.go

- Credits Exhausted Is Only The No Credits Reason. [credits_test.go:67](../../projects/factory/discord/credits_test.go#L67-L80) · [credits.go:36](../../projects/factory/discord/credits.go#L36).
- No Credits Notice And Joes Retry. [credits_test.go:84](../../projects/factory/discord/credits_test.go#L84-L118) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARetry With No Credits Posts The Notice Again. [credits_test.go:121](../../projects/factory/discord/credits_test.go#L121-L140) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARetry After The Window Ends Does Not Reopen It. [credits_test.go:144](../../projects/factory/discord/credits_test.go#L144-L165) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:147](../../projects/factory/discord/ingest.go#L147), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARetry Expires. [credits_test.go:167](../../projects/factory/discord/credits_test.go#L167-L180) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:147](../../projects/factory/discord/ingest.go#L147), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARate Limit Is APlain Failure. [credits_test.go:183](../../projects/factory/discord/credits_test.go#L183-L193) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- No Credits For The Offer Line Is Silent But The Replay Shows It. [credits_test.go:197](../../projects/factory/discord/credits_test.go#L197-L220) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [offer.go:142](../../projects/factory/discord/offer.go#L142), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AFull Retry Store Asks Joe To Resend. [credits_test.go:224](../../projects/factory/discord/credits_test.go#L224-L240) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- The No Credits Notice Text. [credits_test.go:243](../../projects/factory/discord/credits_test.go#L243-L247).

### decisions_test.go

- Escalation Delivery. [decisions_test.go:19](../../projects/factory/discord/decisions_test.go#L19-L135) · [decisions.go:70](../../projects/factory/discord/decisions.go#L70), [decisions.go:187](../../projects/factory/discord/decisions.go#L187).
- Escalation Interaction. [decisions_test.go:137](../../projects/factory/discord/decisions_test.go#L137-L226) · [decisions.go:187](../../projects/factory/discord/decisions.go#L187).

### drain_test.go

- Drain Finishes The In Flight Turn And Takes No New One. [drain_test.go:28](../../projects/factory/discord/drain_test.go#L28-L57) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [drain.go:25](../../projects/factory/discord/drain.go#L25), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Drain Stops Waiting After The Grace. [drain_test.go:61](../../projects/factory/discord/drain_test.go#L61-L73) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [drain.go:25](../../projects/factory/discord/drain.go#L25), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- An Empty Tag Recalls The Reply Or Nothing. [drain_test.go:77](../../projects/factory/discord/drain_test.go#L77-L100) · [drain.go:69](../../projects/factory/discord/drain.go#L69).

### event_test.go

- Parse Event Is Strict. [event_test.go:13](../../projects/factory/discord/event_test.go#L13-L49) · [event.go:66](../../projects/factory/discord/event.go#L66), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [event.go:119](../../projects/factory/discord/event.go#L119).
- Create Event Posts AServer Only Event. [event_test.go:51](../../projects/factory/discord/event_test.go#L51-L84) · [event.go:66](../../projects/factory/discord/event.go#L66), [event.go:151](../../projects/factory/discord/event.go#L151).
- ATurn Creates One Event And Links It. [event_test.go:104](../../projects/factory/discord/event_test.go#L104-L120).
- ARefused Event Fails Softly. [event_test.go:122](../../projects/factory/discord/event_test.go#L122-L140).
- An Event Link Survives ALong Answer. [event_test.go:142](../../projects/factory/discord/event_test.go#L142-L151).

### explore_test.go

- Parse Explore Accepts Only Public Repo Syntax. [explore_test.go:18](../../projects/factory/discord/explore_test.go#L18-L55) · [explore.go:86](../../projects/factory/discord/explore.go#L86).
- Take Actions Takes One Explore Block. [explore_test.go:57](../../projects/factory/discord/explore_test.go#L57-L67) · [actions.go:186](../../projects/factory/discord/actions.go#L186), [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Git Hub Public Trusts Only APublic Answer. [explore_test.go:69](../../projects/factory/discord/explore_test.go#L69-L102) · [explore.go:265](../../projects/factory/discord/explore.go#L265).
- Explore Chunks Split And Clip. [explore_test.go:104](../../projects/factory/discord/explore_test.go#L104-L118) · [explore.go:499](../../projects/factory/discord/explore.go#L499).
- ANew Research Runs In Its Thread And Feeds Bosun. [explore_test.go:235](../../projects/factory/discord/explore_test.go#L235-L282) · [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:383](../../projects/factory/discord/bridge.go#L383).
- AFollow Up Wakes The Same Session. [explore_test.go:284](../../projects/factory/discord/explore_test.go#L284-L304) · [operator.go:409](../../projects/factory/discord/operator.go#L409), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:383](../../projects/factory/discord/bridge.go#L383).
- Research Refuses Private Repos And Holds Its Limit. [explore_test.go:306](../../projects/factory/discord/explore_test.go#L306-L329) · [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:383](../../projects/factory/discord/bridge.go#L383).
- Sweep Deletes Old And Extra Sessions But Not Busy Ones. [explore_test.go:331](../../projects/factory/discord/explore_test.go#L331-L359) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [explore.go:362](../../projects/factory/discord/explore.go#L362), [explore.go:408](../../projects/factory/discord/explore.go#L408).
- Explore Request IDNever Meets Other Sessions. [explore_test.go:361](../../projects/factory/discord/explore_test.go#L361-L368) · [explore.go:324](../../projects/factory/discord/explore.go#L324), [operator.go:332](../../projects/factory/discord/operator.go#L332), [operator.go:323](../../projects/factory/discord/operator.go#L323).
- Policy Reads Explore. [explore_test.go:370](../../projects/factory/discord/explore_test.go#L370-L387) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- AFailed Bosun Turn Keeps The Research Results. [explore_test.go:389](../../projects/factory/discord/explore_test.go#L389-L401) · [explore.go:692](../../projects/factory/discord/explore.go#L692), [explore.go:64](../../projects/factory/discord/explore.go#L64).
- ABusy Research Spends No Limit. [explore_test.go:403](../../projects/factory/discord/explore_test.go#L403-L419) · [explore.go:362](../../projects/factory/discord/explore.go#L362), [explore.go:580](../../projects/factory/discord/explore.go#L580), [explore.go:739](../../projects/factory/discord/explore.go#L739).
- Parse Explore Tidies Repo Search. [explore_test.go:421](../../projects/factory/discord/explore_test.go#L421-L426) · [explore.go:86](../../projects/factory/discord/explore.go#L86).
- Search Picks The Public Match Caches And Holds The Limit. [explore_test.go:428](../../projects/factory/discord/explore_test.go#L428-L480) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [explore.go:199](../../projects/factory/discord/explore.go#L199).
- ARepo Search Says Which Repository It Chose. [explore_test.go:484](../../projects/factory/discord/explore_test.go#L484-L501) · [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:383](../../projects/factory/discord/bridge.go#L383).
- ARepo Search With No Match Asks Joe And Spends No Limit. [explore_test.go:503](../../projects/factory/discord/explore_test.go#L503-L521) · [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:383](../../projects/factory/discord/bridge.go#L383), [explore.go:739](../../projects/factory/discord/explore.go#L739).

### failure_test.go

- Classify Failure. [failure_test.go:20](../../projects/factory/discord/failure_test.go#L20-L59) · [archive.go:502](../../projects/factory/discord/archive.go#L502), [explore.go:64](../../projects/factory/discord/explore.go#L64), [failure.go:94](../../projects/factory/discord/failure.go#L94), [agent.go:63](../../projects/factory/discord/agent.go#L63).
- Failure Detail Drops Free Text. [failure_test.go:64](../../projects/factory/discord/failure_test.go#L64-L78) · [failure.go:94](../../projects/factory/discord/failure.go#L94), [archive.go:502](../../projects/factory/discord/archive.go#L502), [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Every Reason Has AReply Line. [failure_test.go:80](../../projects/factory/discord/failure_test.go#L80-L95) · [failure.go:157](../../projects/factory/discord/failure.go#L157).
- AFailed Turn Says Why And Is Recorded. [failure_test.go:117](../../projects/factory/discord/failure_test.go#L117-L136) · [archive.go:502](../../projects/factory/discord/archive.go#L502), [failure.go:177](../../projects/factory/discord/failure.go#L177), [failure.go:157](../../projects/factory/discord/failure.go#L157).
- ABlocked Turn Is Recorded As Policy Block. [failure_test.go:139](../../projects/factory/discord/failure_test.go#L139-L150).
- AFailed Gloves Off Turn Keeps Only The Reason. [failure_test.go:154](../../projects/factory/discord/failure_test.go#L154-L174) · [archive.go:502](../../projects/factory/discord/archive.go#L502), [failure.go:177](../../projects/factory/discord/failure.go#L177), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- No Credits Is Recorded And Keeps The Notice. [failure_test.go:177](../../projects/factory/discord/failure_test.go#L177-L192) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Turn Metrics Start At Zero. [failure_test.go:194](../../projects/factory/discord/failure_test.go#L194-L201) · [failure.go:177](../../projects/factory/discord/failure.go#L177).

### history_test.go

- Import Stores One Chronological Document Per Channel Day. [history_test.go:133](../../projects/factory/discord/history_test.go#L133-L163).
- Import Filters Channels Caps And Skips Unreadable Channels. [history_test.go:165](../../projects/factory/discord/history_test.go#L165-L213).
- Hindsight Document Calls. [history_test.go:217](../../projects/factory/discord/history_test.go#L217-L246) · [history.go:660](../../projects/factory/discord/history.go#L660), [history.go:676](../../projects/factory/discord/history.go#L676), [hindsight.go:84](../../projects/factory/discord/hindsight.go#L84).
- Import Is Apart From Live Documents. [history_test.go:250](../../projects/factory/discord/history_test.go#L250-L259) · [history.go:676](../../projects/factory/discord/history.go#L676), [hindsight.go:84](../../projects/factory/discord/hindsight.go#L84).
- Threads List Every Parent Kind. [history_test.go:263](../../projects/factory/discord/history_test.go#L263-L298) · [history.go:191](../../projects/factory/discord/history.go#L191).
- Import Retries Transient Retain Failures. [history_test.go:328](../../projects/factory/discord/history_test.go#L328-L374) · [history.go:178](../../projects/factory/discord/history.go#L178).
- Import Stops Retrying When Cancelled. [history_test.go:376](../../projects/factory/discord/history_test.go#L376-L394) · [history.go:178](../../projects/factory/discord/history.go#L178).

### images_test.go

- Fetch Scales Large Images Through The Media Proxy. [images_test.go:71](../../projects/factory/discord/images_test.go#L71-L96) · [images.go:49](../../projects/factory/discord/images.go#L49).
- Fetch Falls Back To The Original And Reports Misses. [images_test.go:98](../../projects/factory/discord/images_test.go#L98-L121) · [images.go:49](../../projects/factory/discord/images.go#L49).
- Fetch Keeps The Turn Limits. [images_test.go:123](../../projects/factory/discord/images_test.go#L123-L137) · [images.go:49](../../projects/factory/discord/images.go#L49).
- AServer Agent Turn Sends Images. [images_test.go:141](../../projects/factory/discord/images_test.go#L141-L169).
- Kagent Operator Sends Images As Raw Parts. [images_test.go:172](../../projects/factory/discord/images_test.go#L172-L191).
- Direct Reply After Restart Drops Refused Attachment And Quote. [images_test.go:193](../../projects/factory/discord/images_test.go#L193-L228).

### ingest_test.go

- An Untagged Human Message Is Stored With No Turn And No Reply. [ingest_test.go:85](../../projects/factory/discord/ingest_test.go#L85-L108) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- Ingest Skips What Is Not AHuman Message Of The Server. [ingest_test.go:110](../../projects/factory/discord/ingest_test.go#L110-L144) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- Ingest Is Off Without An Ingestor. [ingest_test.go:146](../../projects/factory/discord/ingest_test.go#L146-L153) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269).
- ATagged Turn Gets Recent Lines Without Waiting And Retains Only The Reply. [ingest_test.go:155](../../projects/factory/discord/ingest_test.go#L155-L202) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- Recent Keeps The Newest Lines Within Bounds And Sees AFlush In Progress. [ingest_test.go:204](../../projects/factory/discord/ingest_test.go#L204-L225) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [ingest.go:276](../../projects/factory/discord/ingest.go#L276), [ingest.go:96](../../projects/factory/discord/ingest.go#L96).
- ARepeated Message IDIs Stored Once. [ingest_test.go:227](../../projects/factory/discord/ingest_test.go#L227-L237) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- AFailed Retain Keeps The Lines In Order For The Next Flush. [ingest_test.go:239](../../projects/factory/discord/ingest_test.go#L239-L255) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- ADocument Holds One UTCDay. [ingest_test.go:257](../../projects/factory/discord/ingest_test.go#L257-L271) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [ingest.go:211](../../projects/factory/discord/ingest.go#L211), [hindsight.go:54](../../projects/factory/discord/hindsight.go#L54).
- Channels Flush On Window Lines And Bytes. [ingest_test.go:273](../../projects/factory/discord/ingest_test.go#L273-L291) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [ingest.go:344](../../projects/factory/discord/ingest.go#L344).
- ABusy Memory Drops The Oldest Lines. [ingest_test.go:293](../../projects/factory/discord/ingest_test.go#L293-L306) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- Run Stores What Is Left When It Stops. [ingest_test.go:308](../../projects/factory/discord/ingest_test.go#L308-L324) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- Only An Ingest Policy Asks For The Message Content Intent. [ingest_test.go:326](../../projects/factory/discord/ingest_test.go#L326-L338) · [gateway.go:31](../../projects/factory/discord/gateway.go#L31), [gateway.go:357](../../projects/factory/discord/gateway.go#L357).
- The Policy Reads Ingest. [ingest_test.go:340](../../projects/factory/discord/ingest_test.go#L340-L349) · [policy.go:111](../../projects/factory/discord/policy.go#L111).

### layout_test.go

- Layout Splits The Answer At Rules. [layout_test.go:34](../../projects/factory/discord/layout_test.go#L34-L44) · [rest.go:108](../../projects/factory/discord/rest.go#L108), [layout.go:24](../../projects/factory/discord/layout.go#L24).
- Layout Keeps Images In Place With No Container. [layout_test.go:46](../../projects/factory/discord/layout_test.go#L46-L56) · [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:108](../../projects/factory/discord/rest.go#L108), [layout.go:24](../../projects/factory/discord/layout.go#L24).
- Layout Past The Component Limit Keeps The Replys Own Parts. [layout_test.go:58](../../projects/factory/discord/layout_test.go#L58-L64) · [rest.go:108](../../projects/factory/discord/rest.go#L108), [layout.go:24](../../projects/factory/discord/layout.go#L24).
- Layout Leaves APoll Alone. [layout_test.go:66](../../projects/factory/discord/layout_test.go#L66-L70) · [poll.go:179](../../projects/factory/discord/poll.go#L179), [layout.go:24](../../projects/factory/discord/layout.go#L24).
- Post Sends Top Level Parts With No Pings. [layout_test.go:72](../../projects/factory/discord/layout_test.go#L72-L95) · [rest.go:108](../../projects/factory/discord/rest.go#L108).

### mentions_test.go

- Resolve Names Every Mention Form. [mentions_test.go:19](../../projects/factory/discord/mentions_test.go#L19-L51).
- Resolve Uses Learned Users And Role Events. [mentions_test.go:53](../../projects/factory/discord/mentions_test.go#L53-L65) · [mentions.go:103](../../projects/factory/discord/mentions.go#L103), [places.go:60](../../projects/factory/discord/places.go#L60).
- User Lookup Reads An Unnamed User Once And Remembers AMissing One. [mentions_test.go:84](../../projects/factory/discord/mentions_test.go#L84-L97) · [mentions.go:191](../../projects/factory/discord/mentions.go#L191).
- ATurn Names Mentions In The Message And Its Reply. [mentions_test.go:99](../../projects/factory/discord/mentions_test.go#L99-L129) · [bridge.go:407](../../projects/factory/discord/bridge.go#L407), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- ARetained Exchange Without Ingest Names Mentions. [mentions_test.go:131](../../projects/factory/discord/mentions_test.go#L131-L141).
- The History Import Stores Names Not IDs. [mentions_test.go:143](../../projects/factory/discord/mentions_test.go#L143-L167).

### notes/notes_test.go

- Rejects Callers Without AValid Actor JWT. [notes/notes_test.go:219](../../projects/factory/discord/notes/notes_test.go#L219-L226).
- Tools List Names No Server Argument. [notes/notes_test.go:228](../../projects/factory/discord/notes/notes_test.go#L228-L247).
- Each Session Works In Its Own Servers Vault. [notes/notes_test.go:251](../../projects/factory/discord/notes/notes_test.go#L251-L274) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Write Append List Search. [notes/notes_test.go:276](../../projects/factory/discord/notes/notes_test.go#L276-L320) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Reserved Folders Are Read Only. [notes/notes_test.go:322](../../projects/factory/discord/notes/notes_test.go#L322-L334) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Delete Moves To Trash. [notes/notes_test.go:338](../../projects/factory/discord/notes/notes_test.go#L338-L376) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210), [notes/notes.go:96](../../projects/factory/discord/notes/notes.go#L96).
- Memory Write Checks The Version. [notes/notes_test.go:380](../../projects/factory/discord/notes/notes_test.go#L380-L415) · [notes/notes.go:516](../../projects/factory/discord/notes/notes.go#L516), [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210), [notes/notes.go:96](../../projects/factory/discord/notes/notes.go#L96).
- Concurrent Appends Keep Every Line. [notes/notes_test.go:418](../../projects/factory/discord/notes/notes_test.go#L418-L439) · [notes/notes.go:429](../../projects/factory/discord/notes/notes.go#L429), [notes/notes.go:96](../../projects/factory/discord/notes/notes.go#L96), [notes/notes.go:289](../../projects/factory/discord/notes/notes.go#L289).
- Storage Errors Reach The Caller As ATool Error. [notes/notes_test.go:441](../../projects/factory/discord/notes/notes_test.go#L441-L449) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Clean Path. [notes/notes_test.go:451](../../projects/factory/discord/notes/notes_test.go#L451-L476) · [notes/notes.go:151](../../projects/factory/discord/notes/notes.go#L151).
- List Pages Past Hidden Folders. [notes/notes_test.go:480](../../projects/factory/discord/notes/notes_test.go#L480-L495).
- ABridge Failure Is AStorage Error. [notes/notes_test.go:498](../../projects/factory/discord/notes/notes_test.go#L498-L510) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Deep Notes Can Be Read Back From Trash And History. [notes/notes_test.go:513](../../projects/factory/discord/notes/notes_test.go#L513-L536) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Handoff Note Is Per Channel And Overwritten. [notes/notes_test.go:541](../../projects/factory/discord/notes/notes_test.go#L541-L579) · [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Gloves Off Notes Never Reach The Normal Agent. [notes/notes_test.go:584](../../projects/factory/discord/notes/notes_test.go#L584-L651) · [notes/notes.go:96](../../projects/factory/discord/notes/notes.go#L96), [notes/notes.go:71](../../projects/factory/discord/notes/notes.go#L71), [notes/mcp.go:210](../../projects/factory/discord/notes/mcp.go#L210).
- Gloves Off Has No Memory Or Handoff. [notes/notes_test.go:655](../../projects/factory/discord/notes/notes_test.go#L655-L672).
- Append At Note Limit. [notes/notes_test.go:674](../../projects/factory/discord/notes/notes_test.go#L674-L709) · [notes/notes.go:390](../../projects/factory/discord/notes/notes.go#L390), [notes/notes.go:429](../../projects/factory/discord/notes/notes.go#L429), [notes/notes.go:289](../../projects/factory/discord/notes/notes.go#L289).
- Literal Search. [notes/notes_test.go:711](../../projects/factory/discord/notes/notes_test.go#L711-L739) · [notes/notes.go:390](../../projects/factory/discord/notes/notes.go#L390), [notes/notes.go:323](../../projects/factory/discord/notes/notes.go#L323).
- Delete Empty Note. [notes/notes_test.go:741](../../projects/factory/discord/notes/notes_test.go#L741-L759) · [notes/notes.go:390](../../projects/factory/discord/notes/notes.go#L390), [notes/notes.go:477](../../projects/factory/discord/notes/notes.go#L477), [notes/notes.go:289](../../projects/factory/discord/notes/notes.go#L289), [notes/notes.go:238](../../projects/factory/discord/notes/notes.go#L238).

### notesview/notesview_test.go

- Hidden Folders Never Appear. [notesview/notesview_test.go:88](../../projects/factory/discord/notesview/notesview_test.go#L88-L130) · [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128), [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57).
- Listing Pages Past Hidden Keys. [notesview/notesview_test.go:132](../../projects/factory/discord/notesview/notesview_test.go#L132-L152) · [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128).
- Server Comes Only From The Path. [notesview/notesview_test.go:154](../../projects/factory/discord/notesview/notesview_test.go#L154-L194) · [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57).
- Wikilinks Resolve Like Obsidian With Backlinks. [notesview/notesview_test.go:196](../../projects/factory/discord/notesview/notesview_test.go#L196-L249) · [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128), [notesview/vault.go:81](../../projects/factory/discord/notesview/vault.go#L81), [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57).
- XSSCorpus Renders Inert. [notesview/notesview_test.go:325](../../projects/factory/discord/notesview/notesview_test.go#L325-L357) · [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57), [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128), [notesview/render.go:207](../../projects/factory/discord/notesview/render.go#L207).
- Graph Data Is Escaped JSON. [notesview/notesview_test.go:359](../../projects/factory/discord/notesview/notesview_test.go#L359-L373) · [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57).
- Security Headers And No Cookies. [notesview/notesview_test.go:375](../../projects/factory/discord/notesview/notesview_test.go#L375-L405) · [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57), [notesview/server.go:88](../../projects/factory/discord/notesview/server.go#L88).
- Search Finds Names And Text. [notesview/notesview_test.go:407](../../projects/factory/discord/notesview/notesview_test.go#L407-L423) · [notesview/server.go:57](../../projects/factory/discord/notesview/server.go#L57), [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128).
- Index Is Cached For TTL. [notesview/notesview_test.go:425](../../projects/factory/discord/notesview/notesview_test.go#L425-L443) · [notesview/vault.go:128](../../projects/factory/discord/notesview/vault.go#L128).
- Safe URL. [notesview/notesview_test.go:445](../../projects/factory/discord/notesview/notesview_test.go#L445-L473) · [notesview/render.go:111](../../projects/factory/discord/notesview/render.go#L111).
- Inert Catches Active Markup. [notesview/notesview_test.go:476](../../projects/factory/discord/notesview/notesview_test.go#L476-L489).
- List Final Page Boundary. [notesview/notesview_test.go:491](../../projects/factory/discord/notesview/notesview_test.go#L491-L522) · [notesview/vault.go:158](../../projects/factory/discord/notesview/vault.go#L158).
- Snippet Formatting Boundaries. [notesview/notesview_test.go:524](../../projects/factory/discord/notesview/notesview_test.go#L524-L540) · [notesview/server.go:302](../../projects/factory/discord/notesview/server.go#L302).

### notification_test.go

- Notification. [notification_test.go:14](../../projects/factory/discord/notification_test.go#L14-L56) · [notification.go:32](../../projects/factory/discord/notification.go#L32).
- Notification Replay After Restart. [notification_test.go:94](../../projects/factory/discord/notification_test.go#L94-L128) · [notification.go:32](../../projects/factory/discord/notification.go#L32), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- Retrospective Replay Across Midnight. [notification_test.go:130](../../projects/factory/discord/notification_test.go#L130-L154) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [notification.go:32](../../projects/factory/discord/notification.go#L32).

### offer_test.go

- ABlocked Turn Offers Gloves Off. [offer_test.go:84](../../projects/factory/discord/offer_test.go#L84-L109) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [offer.go:142](../../projects/factory/discord/offer.go#L142), [unsafe.go:94](../../projects/factory/discord/unsafe.go#L94).
- Joes Gloves Reaction Replays The Blocked Message Off The Record. [offer_test.go:113](../../projects/factory/discord/offer_test.go#L113-L170) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).
- AGloves Offer Expires. [offer_test.go:172](../../projects/factory/discord/offer_test.go#L172-L191) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:147](../../projects/factory/discord/ingest.go#L147), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- An Ended Offer Forgets The Message. [offer_test.go:194](../../projects/factory/discord/offer_test.go#L194-L208) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [offer.go:205](../../projects/factory/discord/offer.go#L205).
- ABlocked Turn Without Gloves Off Says Blocked. [offer_test.go:210](../../projects/factory/discord/offer_test.go#L210-L235) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- The Gloves Off Model Writes The Offer Line. [offer_test.go:265](../../projects/factory/discord/offer_test.go#L265-L300) · [offer.go:142](../../projects/factory/discord/offer.go#L142), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Clean Offer Line. [offer_test.go:302](../../projects/factory/discord/offer_test.go#L302-L316) · [offer.go:75](../../projects/factory/discord/offer.go#L75).

### operator_test.go

- Operator Turns Take Only Joes Own Live Messages. [operator_test.go:163](../../projects/factory/discord/operator_test.go#L163-L198) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- ARestored Session Gets Only Joes Earlier Messages. [operator_test.go:202](../../projects/factory/discord/operator_test.go#L202-L249) · [operator.go:216](../../projects/factory/discord/operator.go#L216).
- AThread Keeps One Session Across Turns And Restarts. [operator_test.go:253](../../projects/factory/discord/operator_test.go#L253-L286) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Channels Are Placed Before Anything Passes. [operator_test.go:291](../../projects/factory/discord/operator_test.go#L291-L335) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [bridge.go:269](../../projects/factory/discord/bridge.go#L269).
- Operator Channels Stay Closed Without Joes ID. [operator_test.go:350](../../projects/factory/discord/operator_test.go#L350-L367) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- The Operator Channel Asks For AThread. [operator_test.go:371](../../projects/factory/discord/operator_test.go#L371-L383) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- No Operator Leaves The Public Path As It Was. [operator_test.go:387](../../projects/factory/discord/operator_test.go#L387-L413) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [bridge.go:1135](../../projects/factory/discord/bridge.go#L1135), [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Policy Places The Operator In An Allowlisted Server. [operator_test.go:415](../../projects/factory/discord/operator_test.go#L415-L426) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Kagent Operator Restores The Thread Session. [operator_test.go:555](../../projects/factory/discord/operator_test.go#L555-L601) · [operator.go:409](../../projects/factory/discord/operator.go#L409), [operator.go:323](../../projects/factory/discord/operator.go#L323).
- Kagent Operator Checks And Repairs The Session. [operator_test.go:604](../../projects/factory/discord/operator_test.go#L604-L618) · [operator.go:323](../../projects/factory/discord/operator.go#L323), [operator.go:409](../../projects/factory/discord/operator.go#L409).
- Kagent Operator Task Read Error. [operator_test.go:620](../../projects/factory/discord/operator_test.go#L620-L654) · [failure.go:94](../../projects/factory/discord/failure.go#L94).

### places_test.go

- Places Follow Guild And Channel Events. [places_test.go:9](../../projects/factory/discord/places_test.go#L9-L33) · [places.go:60](../../projects/factory/discord/places.go#L60), [archive.go:410](../../projects/factory/discord/archive.go#L410).

### planner_test.go

- Private Planner Route. [planner_test.go:11](../../projects/factory/discord/planner_test.go#L11-L89) · [planner.go:27](../../projects/factory/discord/planner.go#L27), [bridge.go:1012](../../projects/factory/discord/bridge.go#L1012), [planner.go:75](../../projects/factory/discord/planner.go#L75).

### poll_test.go

- Parse Poll Accepts Only Discord Sized Polls. [poll_test.go:13](../../projects/factory/discord/poll_test.go#L13-L57) · [poll.go:88](../../projects/factory/discord/poll.go#L88).
- Polls Takes The First Valid Block Only. [poll_test.go:59](../../projects/factory/discord/poll_test.go#L59-L77) · [poll.go:156](../../projects/factory/discord/poll.go#L156), [poll.go:168](../../projects/factory/discord/poll.go#L168).
- APoll Message Body Has No Components V2 Flag. [poll_test.go:79](../../projects/factory/discord/poll_test.go#L79-L105) · [poll.go:88](../../projects/factory/discord/poll.go#L88), [rest.go:129](../../projects/factory/discord/rest.go#L129), [poll.go:179](../../projects/factory/discord/poll.go#L179).
- ATurn Posts The Text Then The Poll And Stores Its Name. [poll_test.go:107](../../projects/factory/discord/poll_test.go#L107-L131).
- ARefused Poll Is Not Named In Memory. [poll_test.go:142](../../projects/factory/discord/poll_test.go#L142-L150).
- ARefused Poll Alone Replies AFixed Text. [poll_test.go:152](../../projects/factory/discord/poll_test.go#L152-L161).
- AFailed Turn Posts No Poll. [poll_test.go:163](../../projects/factory/discord/poll_test.go#L163-L170).

### preview_test.go

- Preview Text Hides Blocks The Bridge Acts On. [preview_test.go:18](../../projects/factory/discord/preview_test.go#L18-L35) · [preview.go:88](../../projects/factory/discord/preview.go#L88).
- Live Preview Throttles Its Edits. [preview_test.go:90](../../projects/factory/discord/preview_test.go#L90-L136) · [preview.go:132](../../projects/factory/discord/preview.go#L132), [preview.go:151](../../projects/factory/discord/preview.go#L151).
- Live Preview Skips AShort Answer. [preview_test.go:139](../../projects/factory/discord/preview_test.go#L139-L149) · [preview.go:132](../../projects/factory/discord/preview.go#L132), [preview.go:151](../../projects/factory/discord/preview.go#L151).
- ATurn Finishes Its Live Message. [preview_test.go:182](../../projects/factory/discord/preview_test.go#L182-L205) · [preview.go:53](../../projects/factory/discord/preview.go#L53).
- ATurn Posts The Answer When The Final Edit Fails. [preview_test.go:209](../../projects/factory/discord/preview_test.go#L209-L219).
- ARefused Turn Deletes Its Live Message. [preview_test.go:223](../../projects/factory/discord/preview_test.go#L223-L233).
- AGloves Off Live Message Carries Its Footer. [preview_test.go:237](../../projects/factory/discord/preview_test.go#L237-L255) · [preview.go:132](../../projects/factory/discord/preview.go#L132), [preview.go:151](../../projects/factory/discord/preview.go#L151), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85), [preview.go:53](../../projects/factory/discord/preview.go#L53).
- Kagent Operator Streams And Falls Back To Polling. [preview_test.go:304](../../projects/factory/discord/preview_test.go#L304-L332) · [preview.go:66](../../projects/factory/discord/preview.go#L66), [operator.go:546](../../projects/factory/discord/operator.go#L546).
- RESTEdits And Deletes Messages. [preview_test.go:336](../../projects/factory/discord/preview_test.go#L336-L377) · [rest.go:108](../../projects/factory/discord/rest.go#L108), [rest.go:146](../../projects/factory/discord/rest.go#L146), [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:154](../../projects/factory/discord/rest.go#L154).
- ALong Live Message Keeps Its Marker. [preview_test.go:380](../../projects/factory/discord/preview_test.go#L380-L388) · [rest.go:108](../../projects/factory/discord/rest.go#L108), [preview.go:41](../../projects/factory/discord/preview.go#L41), [preview.go:53](../../projects/factory/discord/preview.go#L53), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).

### proposals_test.go

- Decision Proposals Post Once And Joe Confirms. [proposals_test.go:59](../../projects/factory/discord/proposals_test.go#L59-L142) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [share.go:187](../../projects/factory/discord/share.go#L187).

### remember_test.go

- Remember Fact. [remember_test.go:43](../../projects/factory/discord/remember_test.go#L43-L68) · [remember.go:26](../../projects/factory/discord/remember.go#L26).
- Joes Remember Is Retained As AFact And Answered. [remember_test.go:70](../../projects/factory/discord/remember_test.go#L70-L89).
- Only Joes Remember Is Retained. [remember_test.go:91](../../projects/factory/discord/remember_test.go#L91-L118).
- AFailed Remember Still Answers. [remember_test.go:120](../../projects/factory/discord/remember_test.go#L120-L131) · [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Remember Falls Back To Retain. [remember_test.go:134](../../projects/factory/discord/remember_test.go#L134-L141).
- Blocked Remember Writes No Fact. [remember_test.go:143](../../projects/factory/discord/remember_test.go#L143-L149).

### render_test.go

- Visuals Renders Blocks And Keeps Refused Ones As Text. [render_test.go:26](../../projects/factory/discord/render_test.go#L26-L43) · [render.go:49](../../projects/factory/discord/render.go#L49).
- Visuals Stops At The Image Limit And Without ARenderer. [render_test.go:45](../../projects/factory/discord/render_test.go#L45-L54) · [render.go:49](../../projects/factory/discord/render.go#L49).
- With Images Places Images Where They Were Drawn. [render_test.go:56](../../projects/factory/discord/render_test.go#L56-L66) · [render.go:49](../../projects/factory/discord/render.go#L49), [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:108](../../projects/factory/discord/rest.go#L108).
- Visuals Drops Marks The Agent Wrote. [render_test.go:68](../../projects/factory/discord/render_test.go#L68-L73) · [render.go:49](../../projects/factory/discord/render.go#L49).
- With Images Keeps Images When Text Is Cut. [render_test.go:75](../../projects/factory/discord/render_test.go#L75-L81) · [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:108](../../projects/factory/discord/rest.go#L108).
- With Images Adds One Gallery And Drops Empty Text. [render_test.go:83](../../projects/factory/discord/render_test.go#L83-L97) · [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:108](../../projects/factory/discord/rest.go#L108).
- Send Uploads Files As Multipart. [render_test.go:99](../../projects/factory/discord/render_test.go#L99-L127) · [rest.go:129](../../projects/factory/discord/rest.go#L129), [render.go:124](../../projects/factory/discord/render.go#L124), [rest.go:108](../../projects/factory/discord/rest.go#L108).
- HTTPRenderer Accepts Only APNG. [render_test.go:129](../../projects/factory/discord/render_test.go#L129-L146) · [render.go:166](../../projects/factory/discord/render.go#L166).
- ATurn Replies With Images And Stores Their Names. [render_test.go:148](../../projects/factory/discord/render_test.go#L148-L159).

### replies_test.go

- Request Replies Answer Once In Allowed Servers. [replies_test.go:18](../../projects/factory/discord/replies_test.go#L18-L105) · [explore.go:64](../../projects/factory/discord/explore.go#L64).
- Request Replies Retry Blocked Window. [replies_test.go:107](../../projects/factory/discord/replies_test.go#L107-L177) · [decisions.go:70](../../projects/factory/discord/decisions.go#L70).

### requests/decisions_test.go

- Decision Tools Record Joes Turn. [requests/decisions_test.go:15](../../projects/factory/discord/requests/decisions_test.go#L15-L108) · [requests/mcp.go:362](../../projects/factory/discord/requests/mcp.go#L362), [requests/decisions.go:182](../../projects/factory/discord/requests/decisions.go#L182), [requests/decisions.go:202](../../projects/factory/discord/requests/decisions.go#L202).

### requests/requests_test.go

- Create Request From Joes Turn. [requests/requests_test.go:100](../../projects/factory/discord/requests/requests_test.go#L100-L131) · [requests/mcp.go:362](../../projects/factory/discord/requests/mcp.go#L362).
- Create Request Refusals. [requests/requests_test.go:133](../../projects/factory/discord/requests/requests_test.go#L133-L166) · [requests/mcp.go:362](../../projects/factory/discord/requests/mcp.go#L362), [requests/store.go:64](../../projects/factory/discord/requests/store.go#L64).
- Status Shows Issue And PRs. [requests/requests_test.go:168](../../projects/factory/discord/requests/requests_test.go#L168-L204) · [requests/mcp.go:362](../../projects/factory/discord/requests/mcp.go#L362).
- Bridge Turns. [requests/requests_test.go:208](../../projects/factory/discord/requests/requests_test.go#L208-L229) · [requests/turns.go:31](../../projects/factory/discord/requests/turns.go#L31).
- Unreplied And Mark Replied. [requests/requests_test.go:231](../../projects/factory/discord/requests/requests_test.go#L231-L267) · [requests/store.go:71](../../projects/factory/discord/requests/store.go#L71), [requests/store.go:164](../../projects/factory/discord/requests/store.go#L164), [requests/store.go:205](../../projects/factory/discord/requests/store.go#L205).
- Create Request Description Boundary. [requests/requests_test.go:269](../../projects/factory/discord/requests/requests_test.go#L269-L288) · [requests/mcp.go:362](../../projects/factory/discord/requests/mcp.go#L362).
- Retry Request After Filing. [requests/requests_test.go:290](../../projects/factory/discord/requests/requests_test.go#L290-L323) · [requests/store.go:71](../../projects/factory/discord/requests/store.go#L71), [requests/store.go:205](../../projects/factory/discord/requests/store.go#L205), [requests/store.go:92](../../projects/factory/discord/requests/store.go#L92).

### retention_test.go

- ARefused Message Never Leaves Live Storage. [retention_test.go:27](../../projects/factory/discord/retention_test.go#L27-L67) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:211](../../projects/factory/discord/ingest.go#L211), [ingest.go:276](../../projects/factory/discord/ingest.go#L276), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- An Answered Message Is Released To Hindsight. [retention_test.go:69](../../projects/factory/discord/retention_test.go#L69-L84) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- AHeld Line Is Released After Max Hold. [retention_test.go:87](../../projects/factory/discord/retention_test.go#L87-L99) · [ingest.go:109](../../projects/factory/discord/ingest.go#L109), [ingest.go:211](../../projects/factory/discord/ingest.go#L211), [ingest.go:147](../../projects/factory/discord/ingest.go#L147).
- Archiver Forget Clears ARow For Good. [retention_test.go:127](../../projects/factory/discord/retention_test.go#L127-L147) · [archive.go:169](../../projects/factory/discord/archive.go#L169), [archive.go:329](../../projects/factory/discord/archive.go#L329).
- Backfill Repairs Dropped Forget. [retention_test.go:149](../../projects/factory/discord/retention_test.go#L149-L164) · [archive.go:169](../../projects/factory/discord/archive.go#L169), [archive.go:329](../../projects/factory/discord/archive.go#L329).
- AGloves Reaction With No Place Keeps The Offer. [retention_test.go:168](../../projects/factory/discord/retention_test.go#L168-L195) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARetry Reaction With No Place Keeps The Notice. [retention_test.go:198](../../projects/factory/discord/retention_test.go#L198-L222) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- ARenewed Notice Gets Its Own Lifetime. [retention_test.go:225](../../projects/factory/discord/retention_test.go#L225-L241) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:147](../../projects/factory/discord/ingest.go#L147), [share.go:187](../../projects/factory/discord/share.go#L187), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- Backfill Leaves Out AMessage With APlain Blocked Reply. [retention_test.go:245](../../projects/factory/discord/retention_test.go#L245-L267).
- Archive Page Leaves Out AMessage With APlain Blocked Reply. [retention_test.go:271](../../projects/factory/discord/retention_test.go#L271-L294) · [archive.go:329](../../projects/factory/discord/archive.go#L329).
- ADuplicate Delivery Keeps The Hold. [retention_test.go:299](../../projects/factory/discord/retention_test.go#L299-L330) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:211](../../projects/factory/discord/ingest.go#L211), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).

### seed_test.go

- ANew Channel Session Is Seeded With The Recent Thread. [seed_test.go:73](../../projects/factory/discord/seed_test.go#L73-L104).
- The Seed Is Bounded In Characters. [seed_test.go:107](../../projects/factory/discord/seed_test.go#L107-L125).
- The Seed Leaves Blocked Messages Out. [seed_test.go:131](../../projects/factory/discord/seed_test.go#L131-L166) · [bridge.go:1078](../../projects/factory/discord/bridge.go#L1078).
- Derive Epoch. [seed_test.go:191](../../projects/factory/discord/seed_test.go#L191-L206) · [epoch.go:87](../../projects/factory/discord/epoch.go#L87), [operator.go:343](../../projects/factory/discord/operator.go#L343).
- Revision Epoch Caches And Keeps The Last Epoch. [seed_test.go:210](../../projects/factory/discord/seed_test.go#L210-L241) · [explore.go:64](../../projects/factory/discord/explore.go#L64), [epoch.go:54](../../projects/factory/discord/epoch.go#L54), [epoch.go:87](../../projects/factory/discord/epoch.go#L87), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- ANew Revision Moves Each Channel On Its Next Turn. [seed_test.go:246](../../projects/factory/discord/seed_test.go#L246-L289) · [epoch.go:87](../../projects/factory/discord/epoch.go#L87), [operator.go:343](../../projects/factory/discord/operator.go#L343), [operator.go:409](../../projects/factory/discord/operator.go#L409), [ingest.go:100](../../projects/factory/discord/ingest.go#L100).
- ABlocked Turn Bumps The Generation In Its Epoch. [seed_test.go:293](../../projects/factory/discord/seed_test.go#L293-L314) · [agent.go:63](../../projects/factory/discord/agent.go#L63), [epoch.go:87](../../projects/factory/discord/epoch.go#L87), [operator.go:409](../../projects/factory/discord/operator.go#L409), [operator.go:343](../../projects/factory/discord/operator.go#L343).
- The Seed Leaves Gloves Off Turns Out. [seed_test.go:319](../../projects/factory/discord/seed_test.go#L319-L345) · [unsafe.go:65](../../projects/factory/discord/unsafe.go#L65).
- The Seed Leaves ARefusal And Its Offer Out. [seed_test.go:350](../../projects/factory/discord/seed_test.go#L350-L378) · [bridge.go:1078](../../projects/factory/discord/bridge.go#L1078), [offer.go:136](../../projects/factory/discord/offer.go#L136).
- ASeed Quotes Neither The Offer Nor The Refusal. [seed_test.go:383](../../projects/factory/discord/seed_test.go#L383-L412) · [bridge.go:1078](../../projects/factory/discord/bridge.go#L1078), [offer.go:136](../../projects/factory/discord/offer.go#L136).

### server_agents_test.go

- AServer Agent Keys Its Sessions By Channel. [server_agents_test.go:63](../../projects/factory/discord/server_agents_test.go#L63-L112) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Channel Sessions Run In Parallel But One Turn At ATime Each. [server_agents_test.go:116](../../projects/factory/discord/server_agents_test.go#L116-L147) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Policy Places Server Agents In Allowlisted Servers. [server_agents_test.go:149](../../projects/factory/discord/server_agents_test.go#L149-L161) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Kagent Server Agent Uses The Channel Request ID. [server_agents_test.go:165](../../projects/factory/discord/server_agents_test.go#L165-L178).
- Operator Only Answers Joe In Every Server. [server_agents_test.go:183](../../projects/factory/discord/server_agents_test.go#L183-L236) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Joe Note Only For Joes User ID. [server_agents_test.go:241](../../projects/factory/discord/server_agents_test.go#L241-L263).
- Operator Only Without The Operator IDAnswers Nobody. [server_agents_test.go:266](../../projects/factory/discord/server_agents_test.go#L266-L286) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AReply To Bosun Is ATag And Carries What It Replies. [server_agents_test.go:291](../../projects/factory/discord/server_agents_test.go#L291-L345) · [bridge.go:850](../../projects/factory/discord/bridge.go#L850), [bridge.go:248](../../projects/factory/discord/bridge.go#L248), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Policy Reads Users. [server_agents_test.go:347](../../projects/factory/discord/server_agents_test.go#L347-L359) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Session Epoch Starts New Channel Sessions. [server_agents_test.go:363](../../projects/factory/discord/server_agents_test.go#L363-L380) · [operator.go:343](../../projects/factory/discord/operator.go#L343), [operator.go:332](../../projects/factory/discord/operator.go#L332), [policy.go:111](../../projects/factory/discord/policy.go#L111).

### sessions_test.go

- The Bridge Records Each Sessions Server Before Its Turn. [sessions_test.go:38](../../projects/factory/discord/sessions_test.go#L38-L74) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Session Places Serves Known Sessions Only. [sessions_test.go:76](../../projects/factory/discord/sessions_test.go#L76-L110) · [sessions.go:39](../../projects/factory/discord/sessions.go#L39), [bridge.go:269](../../projects/factory/discord/bridge.go#L269).
- Session Places Stays Bounded. [sessions_test.go:112](../../projects/factory/discord/sessions_test.go#L112-L123) · [sessions.go:39](../../projects/factory/discord/sessions.go#L39).

### share_test.go

- AShare Block Asks Joe And Only Joes Tick Makes The Link. [share_test.go:57](../../projects/factory/discord/share_test.go#L57-L105) · [archive.go:298](../../projects/factory/discord/archive.go#L298), [share.go:187](../../projects/factory/discord/share.go#L187).
- ALate Tick Makes No Link. [share_test.go:107](../../projects/factory/discord/share_test.go#L107-L116) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [share.go:187](../../projects/factory/discord/share.go#L187), [archive.go:298](../../projects/factory/discord/archive.go#L298).
- Share Refuses AFile Outside The Channel. [share_test.go:118](../../projects/factory/discord/share_test.go#L118-L135) · [archive.go:298](../../projects/factory/discord/archive.go#L298).
- Share Is Off Without Joe Or ASigner. [share_test.go:137](../../projects/factory/discord/share_test.go#L137-L150).
- Parse Share. [share_test.go:152](../../projects/factory/discord/share_test.go#L152-L175) · [share.go:70](../../projects/factory/discord/share.go#L70), [share.go:104](../../projects/factory/discord/share.go#L104).

### tables_test.go

- Visuals Draws ATable Where It Was. [tables_test.go:29](../../projects/factory/discord/tables_test.go#L29-L56) · [render.go:49](../../projects/factory/discord/render.go#L49).
- Visuals Falls Back To AMonospace Table. [tables_test.go:58](../../projects/factory/discord/tables_test.go#L58-L92) · [render.go:49](../../projects/factory/discord/render.go#L49).
- Find Tables Ignores Code And Prose. [tables_test.go:94](../../projects/factory/discord/tables_test.go#L94-L111) · [tables.go:87](../../projects/factory/discord/tables.go#L87).
- Find Tables Follows Fence Length. [tables_test.go:113](../../projects/factory/discord/tables_test.go#L113-L119) · [tables.go:87](../../projects/factory/discord/tables.go#L87).
- Visuals Stops Calling ADown Renderer. [tables_test.go:128](../../projects/factory/discord/tables_test.go#L128-L134) · [render.go:49](../../projects/factory/discord/render.go#L49).
- Display Width Counts Emoji As Two. [tables_test.go:136](../../projects/factory/discord/tables_test.go#L136-L142) · [tables.go:182](../../projects/factory/discord/tables.go#L182).

### targets_test.go

- Action Targets Parse. [targets_test.go:9](../../projects/factory/discord/targets_test.go#L9-L27) · [actions.go:114](../../projects/factory/discord/actions.go#L114), [actions.go:135](../../projects/factory/discord/actions.go#L135), [actions.go:152](../../projects/factory/discord/actions.go#L152), [actions.go:170](../../projects/factory/discord/actions.go#L170).
- Context Messages Carry IDs. [targets_test.go:45](../../projects/factory/discord/targets_test.go#L45-L54).
- Actions Target Messages In The Turn. [targets_test.go:56](../../projects/factory/discord/targets_test.go#L56-L67).
- ATarget Not In The Turn Is Ignored. [targets_test.go:69](../../projects/factory/discord/targets_test.go#L69-L81).
- Pin With ABad Target Pins Nothing And Pin Without One Pins The Answer. [targets_test.go:83](../../projects/factory/discord/targets_test.go#L83-L92).
- Reply To Replied Needs AReply. [targets_test.go:94](../../projects/factory/discord/targets_test.go#L94-L102) · [channel.go:224](../../projects/factory/discord/channel.go#L224).

### unsafe_test.go

- Parse Mode Command. [unsafe_test.go:15](../../projects/factory/discord/unsafe_test.go#L15-L56) · [unsafe.go:219](../../projects/factory/discord/unsafe.go#L219).
- Gloves Off Window Uses The Default And Caps Joes Time. [unsafe_test.go:58](../../projects/factory/discord/unsafe_test.go#L58-L67) · [unsafe.go:360](../../projects/factory/discord/unsafe.go#L360).
- Unsafe Mode Turns Stay In Their Own Silo. [unsafe_test.go:134](../../projects/factory/discord/unsafe_test.go#L134-L188) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [unsafe.go:65](../../projects/factory/discord/unsafe.go#L65), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).
- Gloves Go Back On When The Time Is Up. [unsafe_test.go:192](../../projects/factory/discord/unsafe_test.go#L192-L211) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [ingest.go:147](../../projects/factory/discord/ingest.go#L147), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- The Timer Posts The Gloves On GIF. [unsafe_test.go:213](../../projects/factory/discord/unsafe_test.go#L213-L233) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [unsafe.go:398](../../projects/factory/discord/unsafe.go#L398), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- An Old Timer Posts Nothing. [unsafe_test.go:236](../../projects/factory/discord/unsafe_test.go#L236-L250) · [ingest.go:100](../../projects/factory/discord/ingest.go#L100), [unsafe.go:398](../../projects/factory/discord/unsafe.go#L398), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- Unsafe Mode Is Joes Alone. [unsafe_test.go:252](../../projects/factory/discord/unsafe_test.go#L252-L266) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).
- Unsafe Mode Not Set Up Says So. [unsafe_test.go:268](../../projects/factory/discord/unsafe_test.go#L268-L283) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AReply To Joes Gloves Off Message Quotes Nothing. [unsafe_test.go:289](../../projects/factory/discord/unsafe_test.go#L289-L311) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- The Normal Context Drops Unsafe Turns. [unsafe_test.go:313](../../projects/factory/discord/unsafe_test.go#L313-L340) · [unsafe.go:65](../../projects/factory/discord/unsafe.go#L65), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- The Archive Skips Unsafe Turns. [unsafe_test.go:344](../../projects/factory/discord/unsafe_test.go#L344-L378) · [unsafe.go:65](../../projects/factory/discord/unsafe.go#L65), [archive.go:169](../../projects/factory/discord/archive.go#L169), [tables.go:157](../../projects/factory/discord/tables.go#L157), [bridge.go:850](../../projects/factory/discord/bridge.go#L850).
- The Policy Reads Unsafe. [unsafe_test.go:385](../../projects/factory/discord/unsafe_test.go#L385-L403) · [policy.go:111](../../projects/factory/discord/policy.go#L111).
- Is Unsafe Reply Needs The Footer As The Last Line. [unsafe_test.go:405](../../projects/factory/discord/unsafe_test.go#L405-L419) · [unsafe.go:65](../../projects/factory/discord/unsafe.go#L65), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).
- AGloves Off Turn Gets The Normal Prompt And Session Place. [unsafe_test.go:451](../../projects/factory/discord/unsafe_test.go#L451-L495) · [explore.go:692](../../projects/factory/discord/explore.go#L692), [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AGloves Off Turn Acts But Stays One Way. [unsafe_test.go:499](../../projects/factory/discord/unsafe_test.go#L499-L542) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85), [ingest.go:211](../../projects/factory/discord/ingest.go#L211).
- AGloves Off Share Carries The Footer. [unsafe_test.go:546](../../projects/factory/discord/unsafe_test.go#L546-L576) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85), [share.go:187](../../projects/factory/discord/share.go#L187), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AGloves Off Turn Sends No Images. [unsafe_test.go:580](../../projects/factory/discord/unsafe_test.go#L580-L598) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498).
- AGloves Off Answer Always Marks Joes Message. [unsafe_test.go:617](../../projects/factory/discord/unsafe_test.go#L617-L651) · [bridge.go:269](../../projects/factory/discord/bridge.go#L269), [bridge.go:498](../../projects/factory/discord/bridge.go#L498), [unsafe.go:85](../../projects/factory/discord/unsafe.go#L85).

### v2_test.go

- AComponents V2 Message Has Its Text And Images. [v2_test.go:28](../../projects/factory/discord/v2_test.go#L28-L44).
- Bosun Sees Its Own Last Reply In The Lines And The Reply Context. [v2_test.go:48](../../projects/factory/discord/v2_test.go#L48-L81).
- AFriends Image Attachment Is An Image. [v2_test.go:83](../../projects/factory/discord/v2_test.go#L83-L93).

## Build, runtime and presentation surfaces

The index includes process wiring, storage adapters, manifests, UI inputs and fixtures. A file reference alone records scope and does not establish a runtime guarantee.

- [BUILD:44](../../projects/factory/discord/BUILD#L44-L48).

- [actions.go:31](../../projects/factory/discord/actions.go#L31-L35).

- [agent.go:33](../../projects/factory/discord/agent.go#L33-L37).

- [archive.go:24](../../projects/factory/discord/archive.go#L24-L28).

- [archive/BUILD:1](../../projects/factory/discord/archive/BUILD#L1-L5).

- [archive/failures.go:21](../../projects/factory/discord/archive/failures.go#L21-L25).

- [archive/mcp.go:32](../../projects/factory/discord/archive/mcp.go#L32-L36).

- [archive/proposals.go:32](../../projects/factory/discord/archive/proposals.go#L32-L36).

- [archive/read.go:21](../../projects/factory/discord/archive/read.go#L21-L25).

- [archive/sql.go:20](../../projects/factory/discord/archive/sql.go#L20-L24).

- [archive/store.go:53](../../projects/factory/discord/archive/store.go#L53-L57).

- [artifacts/BUILD:1](../../projects/factory/discord/artifacts/BUILD#L1-L5).

- [artifacts/artifacts.go:26](../../projects/factory/discord/artifacts/artifacts.go#L26-L30).

- [artifacts/brief.md:3](../../projects/factory/discord/artifacts/brief.md#L3-L7).

- [artifacts/examples/comparison.html:10](../../projects/factory/discord/artifacts/examples/comparison.html#L10-L14).

- [artifacts/examples/explainer.html:10](../../projects/factory/discord/artifacts/examples/explainer.html#L10-L14).

- [artifacts/examples/report.html:10](../../projects/factory/discord/artifacts/examples/report.html#L10-L14).

- [artifacts/lint.go:14](../../projects/factory/discord/artifacts/lint.go#L14-L18).

- [artifacts/mcp.go:24](../../projects/factory/discord/artifacts/mcp.go#L24-L28).

- [artifacts/s3.go:30](../../projects/factory/discord/artifacts/s3.go#L30-L34).

- [artifacts/share.go:23](../../projects/factory/discord/artifacts/share.go#L23-L27).

- [artifacts/template.html:12](../../projects/factory/discord/artifacts/template.html#L12-L16).

- [backfill.go:1](../../projects/factory/discord/backfill.go#L1-L5).

- [bridge.go:68](../../projects/factory/discord/bridge.go#L68-L72).

- [catchup.go:13](../../projects/factory/discord/catchup.go#L13-L17).

- [channel.go:11](../../projects/factory/discord/channel.go#L11-L15).

- [cmd/bosun-artifacts/BUILD:7](../../projects/factory/discord/cmd/bosun-artifacts/BUILD#L7-L11).

- [cmd/bosun-artifacts/main.go:44](../../projects/factory/discord/cmd/bosun-artifacts/main.go#L44-L48).

- [cmd/bosun-history/BUILD:7](../../projects/factory/discord/cmd/bosun-history/BUILD#L7-L11).

- [cmd/bosun-history/main.go:5](../../projects/factory/discord/cmd/bosun-history/main.go#L5-L9).

- [cmd/bosun-libs/BUILD:7](../../projects/factory/discord/cmd/bosun-libs/BUILD#L7-L11).

- [cmd/bosun-libs/main.go:60](../../projects/factory/discord/cmd/bosun-libs/main.go#L60-L64).

- [cmd/bosun-notes-view/BUILD:7](../../projects/factory/discord/cmd/bosun-notes-view/BUILD#L7-L11).

- [cmd/bosun-notes-view/main.go:34](../../projects/factory/discord/cmd/bosun-notes-view/main.go#L34-L38).

- [cmd/bosun-requests/BUILD:7](../../projects/factory/discord/cmd/bosun-requests/BUILD#L7-L11).

- [cmd/bosun-requests/main.go:1](../../projects/factory/discord/cmd/bosun-requests/main.go#L1-L5).

- [cmd/discord-bridge/BUILD:13](../../projects/factory/discord/cmd/discord-bridge/BUILD#L13-L17).

- [cmd/discord-bridge/archive.go:100](../../projects/factory/discord/cmd/discord-bridge/archive.go#L100-L104).

- [cmd/discord-bridge/backfill.go:20](../../projects/factory/discord/cmd/discord-bridge/backfill.go#L20-L24).

- [cmd/discord-bridge/main.go:39](../../projects/factory/discord/cmd/discord-bridge/main.go#L39-L43).

- [cmd/discord-bridge/operator.go:101](../../projects/factory/discord/cmd/discord-bridge/operator.go#L101-L105).

- [cmd/discord-bridge/share.go:13](../../projects/factory/discord/cmd/discord-bridge/share.go#L13-L17).

- [credits.go:31](../../projects/factory/discord/credits.go#L31-L35).

- [decisions.go:25](../../projects/factory/discord/decisions.go#L25-L29).

- [discord.go:10](../../projects/factory/discord/discord.go#L10-L14).

- [drain.go:9](../../projects/factory/discord/drain.go#L9-L13).

- [epoch.go:1](../../projects/factory/discord/epoch.go#L1-L5).

- [event.go:15](../../projects/factory/discord/event.go#L15-L19).

- [explore.go:24](../../projects/factory/discord/explore.go#L24-L28).

- [failure.go:42](../../projects/factory/discord/failure.go#L42-L46).

- [gateway.go:55](../../projects/factory/discord/gateway.go#L55-L59).

- [hindsight.go:39](../../projects/factory/discord/hindsight.go#L39-L43).

- [history.go:29](../../projects/factory/discord/history.go#L29-L33).

- [images.go:92](../../projects/factory/discord/images.go#L92-L96).

- [ingest.go:36](../../projects/factory/discord/ingest.go#L36-L40).

- [layout.go:1](../../projects/factory/discord/layout.go#L1-L5).

- [libs/BUILD:1](../../projects/factory/discord/libs/BUILD#L1-L5).

- [libs/house/house-1.css:2](../../projects/factory/discord/libs/house/house-1.css#L2-L6).

- [libs/house/house-1.js:3](../../projects/factory/discord/libs/house/house-1.js#L3-L7).

- [libs/house/house-2.css:2](../../projects/factory/discord/libs/house/house-2.css#L2-L6).

- [libs/house/house-2.js:3](../../projects/factory/discord/libs/house/house-2.js#L3-L7).

- [libs/libs.bzl:1](../../projects/factory/discord/libs/libs.bzl#L1-L5).

- [libs/selftest/architecture.html:10](../../projects/factory/discord/libs/selftest/architecture.html#L10-L14).

- [libs/sri_test.py:13](../../projects/factory/discord/libs/sri_test.py#L13-L17).

- [mentions.go:55](../../projects/factory/discord/mentions.go#L55-L59).

- [notes/BUILD:1](../../projects/factory/discord/notes/BUILD#L1-L5).

- [notes/mcp.go:23](../../projects/factory/discord/notes/mcp.go#L23-L27).

- [notes/notes.go:44](../../projects/factory/discord/notes/notes.go#L44-L48).

- [notes/places.go:47](../../projects/factory/discord/notes/places.go#L47-L51).

- [notesview/BUILD:1](../../projects/factory/discord/notesview/BUILD#L1-L5).

- [notesview/render.go:20](../../projects/factory/discord/notesview/render.go#L20-L24).

- [notesview/server.go:16](../../projects/factory/discord/notesview/server.go#L16-L20).

- [notesview/static/graph.js:142](../../projects/factory/discord/notesview/static/graph.js#L142-L146).

- [notesview/static/notes.css:1](../../projects/factory/discord/notesview/static/notes.css#L1-L5).

- [notesview/templates/graph.html:1](../../projects/factory/discord/notesview/templates/graph.html#L1-L5).

- [notesview/templates/home.html:1](../../projects/factory/discord/notesview/templates/home.html#L1-L5).

- [notesview/templates/layout.html:1](../../projects/factory/discord/notesview/templates/layout.html#L1-L5).

- [notesview/templates/note.html:1](../../projects/factory/discord/notesview/templates/note.html#L1-L5).

- [notesview/templates/search.html:1](../../projects/factory/discord/notesview/templates/search.html#L1-L5).

- [notesview/vault.go:121](../../projects/factory/discord/notesview/vault.go#L121-L125).

- [notification.go:24](../../projects/factory/discord/notification.go#L24-L28).

- [offer.go:18](../../projects/factory/discord/offer.go#L18-L22).

- [operator.go:19](../../projects/factory/discord/operator.go#L19-L23).

- [places.go:8](../../projects/factory/discord/places.go#L8-L12).

- [planner.go:18](../../projects/factory/discord/planner.go#L18-L22).

- [policy.go:33](../../projects/factory/discord/policy.go#L33-L37).

- [poll.go:87](../../projects/factory/discord/poll.go#L87-L91).

- [preview.go:44](../../projects/factory/discord/preview.go#L44-L48).

- [proposals.go:38](../../projects/factory/discord/proposals.go#L38-L42).

- [remember.go:1](../../projects/factory/discord/remember.go#L1-L5).

- [render.go:23](../../projects/factory/discord/render.go#L23-L27).

- [render/BUILD:1](../../projects/factory/discord/render/BUILD#L1-L5).

- [render/Cargo.lock:9](../../projects/factory/discord/render/Cargo.lock#L9-L13).

- [render/Cargo.toml:1](../../projects/factory/discord/render/Cargo.toml#L1-L5).

- [render/README.md:21](../../projects/factory/discord/render/README.md#L21-L25).

- [render/apko.lock.json:5](../../projects/factory/discord/render/apko.lock.json#L5-L9).

- [render/apko.yaml:1](../../projects/factory/discord/render/apko.yaml#L1-L5).

- [render/fidelity.py:14](../../projects/factory/discord/render/fidelity.py#L14-L18).

- [render/goldens/LICENSE:5](../../projects/factory/discord/render/goldens/LICENSE#L5-L9).

- [render/goldens/bar.json:1](../../projects/factory/discord/render/goldens/bar.json#L1-L5).

- [render/goldens/busy.mmd:1](../../projects/factory/discord/render/goldens/busy.mmd#L1-L5).

- [render/goldens/capabilities.table.json:1](../../projects/factory/discord/render/goldens/capabilities.table.json#L1-L5).

- [render/goldens/class.mmd:1](../../projects/factory/discord/render/goldens/class.mmd#L1-L5).

- [render/goldens/flowchart.mmd:1](../../projects/factory/discord/render/goldens/flowchart.mmd#L1-L5).

- [render/goldens/gantt.mmd:1](../../projects/factory/discord/render/goldens/gantt.mmd#L1-L5).

- [render/goldens/line.json:1](../../projects/factory/discord/render/goldens/line.json#L1-L5).

- [render/goldens/pie.mmd:1](../../projects/factory/discord/render/goldens/pie.mmd#L1-L4).

- [render/goldens/sequence.mmd:1](../../projects/factory/discord/render/goldens/sequence.mmd#L1-L5).

- [render/goldens/state.mmd:1](../../projects/factory/discord/render/goldens/state.mmd#L1-L5).

- [render/src/main.rs:16](../../projects/factory/discord/render/src/main.rs#L16-L20).

- [render/src/table.rs:2](../../projects/factory/discord/render/src/table.rs#L2-L6).

- [render/theme/mermaid.json:1](https://github.com/jomcgi-org/homelab/blob/746fb0a7def8f26c107b19d4f64887d033207a36/projects/factory/discord/render/theme/mermaid.json#L1-L5).

- [render/theme/vega-lite.json:1](https://github.com/jomcgi-org/homelab/blob/746fb0a7def8f26c107b19d4f64887d033207a36/projects/factory/discord/render/theme/vega-lite.json#L1-L5).

- [replies.go:28](../../projects/factory/discord/replies.go#L28-L32).

- [requests/BUILD:1](../../projects/factory/discord/requests/BUILD#L1-L5).

- [requests/decisions.go:20](../../projects/factory/discord/requests/decisions.go#L20-L24).

- [requests/mcp.go:29](../../projects/factory/discord/requests/mcp.go#L29-L33).

- [requests/replies.go:1](../../projects/factory/discord/requests/replies.go#L1-L5).

- [requests/store.go:1](../../projects/factory/discord/requests/store.go#L1-L5).

- [requests/turns.go:38](../../projects/factory/discord/requests/turns.go#L38-L42).

- [rest.go:38](../../projects/factory/discord/rest.go#L38-L42).

- [server-agents.md:17](../../projects/factory/discord/server-agents.md#L17-L21).

- [sessions.go:33](../../projects/factory/discord/sessions.go#L33-L37).

- [share.go:33](../../projects/factory/discord/share.go#L33-L37).

- [tables.go:37](../../projects/factory/discord/tables.go#L37-L41).

- [unsafe.go:17](../../projects/factory/discord/unsafe.go#L17-L21).
