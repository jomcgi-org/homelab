# Factory itsaplan integration tests

`//projects/factory/tests/itsaplan:integration_test` runs in normal PR CI.
It exercises the chart adapter against itsaplan v1.13.0's real route guard,
authorization, comment, issue-update and run-enqueue services. PostgreSQL
triggers fail or suppress the enqueue after the delegate write to verify
transaction rollback and recovery. Other cases check concurrent retries,
agent-to-agent delegation with `runnerScope: team`, eligibility and recovery
after a full Todo column has capacity again.

The launcher also applies all migrations of the database `factory_connector`
to a second database, with the fixtures of the migrations that change data.

```sh
bazel test //projects/factory/tests/itsaplan:integration_test
```

`MODULE.bazel` pins the upstream commit. `fixture.bzl` fetches Bun 1.4.4 by
SHA-256 and installs the API's dependencies from upstream's frozen lockfile
with lifecycle scripts disabled. This happens during repository fetching,
before the test runs. The fixture archive preserves Bun's package links.
The test itself needs no downloads, Docker daemon or external service.

The launcher extracts a writable upstream copy and adds the chart's adapter
files, except `index.ts`. It creates a private PostgreSQL 16 from `@postgres_test`.
It chooses a local port, creates and migrates `factory_test` and `connector_test`, runs the suite
and stops PostgreSQL in cleanup. Credentials are synthetic. Caller-supplied
database URLs are ignored. Missing fixtures or any suite failure fail the
target; the test has no skip or manual tag.

For local pytest, build the migration list with
`go build -o /tmp/migrationlist ./projects/factory/tests/itsaplan/migrationlist`
and export `MIGRATION_LIST=/tmp/migrationlist`. Supply `BUN_BIN`, `ITSAPLAN_ARCHIVE` (an archive of the
pinned checkout with its locked API dependencies installed), `PG_BIN` and
`PG_SHARE`. The same launcher still creates and deletes its own database.

```sh
python3 -m pytest -q -s projects/factory/tests/itsaplan/integration_test.py
```

The chart's `deferred_test` target also retains the portable in-memory
fault-injection suite. Revalidate both targets before changing the pinned
itsaplan release; the adapter refuses other versions at startup.

The reader conformance case registers the fixture's loopback HTTP endpoint
with the pinned Codex binary using `codex mcp add` and
`--bearer-token-env-var` in a temporary Codex home. Through app-server it
starts an ephemeral thread, discovers the server with `mcpServerStatus/list`
and calls the advertised tools with `mcpServer/tool/call`. The read-only
project role can follow issue links and read comment activity. The tracker
returns 403 for a valid comment submission with the same fixture key.
Local pytest also requires `READER_CODEX` pointing to the harness executable.
