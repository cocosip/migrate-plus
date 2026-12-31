# KingbaseES Driver Design

Status: implemented and included in the distributed CLI. Unit tests use sqlmock;
the opt-in integration suite was run against a single-node KingbaseES
V009R001C010 (V9R1C10) deployment with four independent instances in `oracle`,
`mysql`, `pg` and `sqlserver` compatibility modes over TLS. All four modes
passed the executed integration subtests. Connection examples, account setup,
test commands and remaining limits belong to the
[KingbaseES driver guide](../database/kingbase/README.md).

This document extends [the project architecture](DESIGN.md).

## 1. Scope and decisions

Add `database/kingbase` as an upstream `database.Driver` registered as
`kingbase`, using the pure-Go client
[`github.com/cocosip/go-kingbase`](https://github.com/cocosip/go-kingbase)
selected by the user. Applications keep using `github.com/golang-migrate/migrate/v4`
for sources, version transitions, scheduling, dirty errors and recovery. No
root facade, new migration engine, shared parser framework, dialect translator
or database-specific CLI dispatcher is added.

One package and one `kingbase://` scheme serve all four compatibility modes:
`pg`, `oracle`, `mysql` and `sqlserver`. KingbaseES fixes `database_mode` at
`initdb` time, so different modes in one deployment are separate
instances/ports; the driver still auto-detects the mode from the authenticated
server session's `database_mode` setting. Separate packages per mode would
duplicate connection ownership and state handling, and wrapping the upstream
PostgreSQL, Oracle or MySQL drivers would use the wrong client/protocol
assumptions. The driver rejects an unsupported mode instead of falling back.
It relies on the go-kingbase client for protocol framing, authentication,
type decoding and mode-aware client behaviour, while using standard SQL and
`pg_catalog` queries shared by the four modes for migration state, metadata and
locking.

Non-goals: SQL dialect translation between modes, automatic reconnect or
write replay, schema/database/user creation, forced cascading deletion, and
any claim beyond the tested server builds, modes and topologies.

## 2. Dependency findings

| Item | Finding / decision |
|---|---|
| Repository | `cocosip/go-kingbase` (GitHub) |
| Module / package | `github.com/cocosip/go-kingbase`, package `kingbase` (imported as `kb`) |
| Pinned dependency | `v0.4.0`, revision `b315bd15b9eb690cfef4a48dd9a46f76a74d2619` |
| License | Apache-2.0, `NOTICE` copyright 2026 The go-kingbase Authors; see [third-party notices](../THIRD_PARTY_NOTICES.md) |
| Go baseline | `go 1.27.0`, standard library only (no external module dependencies) |
| Connector API | `kb.ParseConfig(dsn)` / `kb.NewConnector(cfg)` + `sql.OpenDB`; the native `kingbase` SQL driver registration is not used |
| DSN grammar | URL (`kingbase://`, `postgres://`, `postgresql://`) and libpq key=value; our `Open` accepts only `kingbase://` |
| TLS | `sslmode` defaults to `require`; explicit `disable` is required for plaintext; no fallback |
| Compatibility mode | `compatibilityMode=auto\|pg\|oracle\|mysql\|sqlserver` (aliases such as `compatibility_mode`, `mode`, `database_mode`) declares client semantics and is verified by the client against server evidence; it never changes the server |
| Server metadata | `ConnectionMetadata(*sql.Conn)` exposes configured/effective mode, verification and raw version diagnostics |
| Errors | `*kb.Error` carries `Code`, `Severity`, `SeverityNonLocal` and protocol fields; `*kb.UncertainError` marks a sent command whose outcome is unknown |
| Placeholders | `?` is rewritten to `$n` by the client in every mode; PG mode also binds `:n` positional placeholders in occurrence order and `$name` named placeholders, while compatibility modes keep native `:n`/`@var` pass-through; `sql.Out` and other client features exist but are not used by the migration driver |
| Batches | One query string may carry several statements; a statement without arguments uses the simple-query path |

`go-kingbase` is pinned without a local `replace` or `GOPRIVATE`. Keep the
project's Go 1.27 minimum, Go 1.27 CI and `CGO_ENABLED=0` builds. The
client's Apache-2.0 license and NOTICE are recorded in
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md); client source is consumed
as a Go module dependency rather than copied into this repository.
The v0.4.0 bump on 2026-12-31 adds PG-mode `:n`/`$name` placeholder handling,
live TLS acceptance for `require`, `verify-ca` and `verify-full` with client
certificate material, and offline regression cases; the migration driver uses
`?` placeholders and requires no source changes.

## 3. Connection, URL and ownership

| File | Responsibility |
|---|---|
| `config.go` | Migration options, native parsing, table/timeout validation, mode capabilities |
| `kingbase.go` | Registration, ownership, server metadata, advisory locks, state, Run, error classification |
| `sql.go` | Lexical preflight and mode-aware quoting |
| `drop.go` | Scoped catalog collection, dependency preflight, supported object cleanup |

`parseURL` requires the `kingbase` scheme and no fragment/opaque part, parses
query parameters for validation, removes `x-migrations-table` and
`x-statement-timeout` from the raw query without re-encoding or reordering the
remaining segments, and rejects duplicate or empty migration options, unknown
`x-*` options, invalid tables, invalid timeout values and
conflicting/native-invalid parameters. Native options retain their original
percent-encoding and alias order: `%20` stays a space, `+` stays a literal plus,
and the last alias wins. The remaining URL is passed to `kb.ParseConfig`; any
native parse error is masked with a fixed message so URL passwords are not
echoed. The resulting
`*kb.Config` must select the PG wire protocol and must not request read-only
target routing. The client's default TLS policy (`require`) applies unless the
URL explicitly sets `sslmode`. The client's `KINGBASE_*` environment fallback
is native behaviour and is not disabled by the migration driver.

`WithInstance(*sql.DB, *Config)` accepts a pool whose connections speak the
KingbaseES PG-derived protocol and provide the required `pg_catalog` and
advisory-lock functions. It reserves one physical `*sql.Conn` for all driver
work. Success transfers pool ownership: `Close` closes the session and pool.
Failed construction discards its reserved connection but leaves the caller's
pool open. A nil pool, invalid table name or negative timeout is rejected
before a connection is reserved. `Config` exposes `MigrationsTable` (default
`schema_migrations`, ASCII identifier, at most 63 bytes, case preserved and
quoted) and `StatementTimeout` (context timeout for each operation, including
whole files, individual lock attempts and the state `COMMIT` through the
`BeginTx` context in v0.2.1).

The driver reads server identity through ordinary SQL rather than calling
`kb.ConnectionMetadata`, so `WithInstance` is not tied to the concrete
go-kingbase connection type and works with compatible pools. The authenticated
server's `database_mode` remains the source of truth for mode selection.

## 4. Server configuration and capabilities

Initialization runs one metadata query resolving `version()`,
`current_database()`, `current_schema()`, `database_mode`,
`max_identifier_length`, `standard_conforming_strings`, `transaction_read_only`
and `client_encoding`, followed by a `pg_namespace` lookup for the schema OID.
It requires:

- a product banner containing `KingbaseES` (case-insensitive); a PostgreSQL
  banner is rejected with a pointer to the upstream postgres driver;
- a mode among `pg`, `oracle`, `mysql` and `sqlserver`;
- a non-system schema: `pg_*`, `information_schema`, `sys`, `sys_*`,
  `sysaudit`, `sysmac` and `wmsys` are rejected;
- a writable session (`transaction_read_only` is `off`);
- UTF8 `client_encoding` and a recognized `standard_conforming_strings` value
  for the lexical preflight;
- a migrations table within the server identifier limit;
- an existing schema OID.

Capabilities are re-resolved before each nonempty file so session changes
cannot silently invalidate lexical assumptions. Database, schema and table are
bound for the driver's lifetime; table DDL always uses quoted, schema-qualified
identifiers.

## 5. Locking and failure lifecycle

Lock uses `pg_try_advisory_lock(?::bigint)` on the reserved session, retrying
contention every 100 ms until acquisition, caller timeout, statement timeout or
`Close`. Lock identity comes from upstream
`database.GenerateAdvisoryLockId(database, schema, table)`. Unlock requires the
server to confirm `pg_advisory_unlock` returned true; otherwise held state is
preserved. Reentrant `Lock` and `Unlock` without a lock return upstream
`ErrLocked`/`ErrNotLocked`. Initialization acquires the same lock around
state-table setup, bounded by `migrate.DefaultLockTimeout`.

`discard()` marks the driver broken and destroys the reserved physical
connection through `sql.Conn.Raw` returning `driver.ErrBadConn`; after a
discard every method fails with `sql.ErrConnDone` until a new driver is
constructed. Fatal classifications are transport errors (`ErrBadConn`,
`ErrConnDone`, EOF, `net.Error`), context cancellation/deadline, go-kingbase
`*kb.UncertainError`, and `*kb.Error` with SQLSTATE class `08` or
FATAL/PANIC severity (localized or non-local severity). Ordinary server errors
keep the session usable and are wrapped in upstream `database.Error` with the
offending query; inspect `OrigErr` for the native error (upstream's type has no
`Unwrap`).

## 6. Version state and migration execution

The state table is created under the migration lock as
`CREATE TABLE <schema>.<table> ("version" BIGINT NOT NULL PRIMARY KEY, "dirty"
SMALLINT NOT NULL CHECK ("dirty" IN (0, 1)))`. An existing relation must be a
permanent ordinary table (`relkind 'r'`, `relpersistence 'p'`); temporary,
unlogged and other relation kinds are rejected. Its columns are validated by
catalog type OIDs: non-null primary-key `version` with OID 20 (int8) and
non-null integer `dirty` (OID 20, 21 or 23); extra columns are rejected. These
OIDs and the permanent-table shape were confirmed in all four modes on the
tested deployment. `Version` returns upstream `NilVersion` for empty history
and rejects corrupt or multiple rows. `SetVersion` commits DELETE + conditional
INSERT inside one transaction, preserves dirty version `-1`, and discards the
session when begin/commit fails or a rollback error leaves the outcome
uncertain.

`Run` reads the whole file unchanged, refreshes capabilities, runs the lexical
preflight, and executes the file as one native simple query. The client exposes
no transaction-status API on the reserved session. After successful execution,
`Run` probes with `SAVEPOINT`: success means the script left a transaction
open; SQLSTATE `25P01` means the session is idle. Other probe errors fail the
migration. When the session is not confirmed idle — a failed script, an open
transaction or an uncertain probe — `Run` issues `ROLLBACK` to clear open or
aborted transactions, with a five-second timeout covering the probe and
rollback; a confirmed idle session skips the rollback. Unfinished transactions
return an error so upstream retains dirty state. A failed rollback discards the
session. Idle probes can log an expected `25P01` error. Explicit
`BEGIN ... COMMIT` pairs remain valid SQL and commit normally; SQL Server mode
requires its native `BEGIN TRANSACTION` / `COMMIT TRANSACTION` syntax, while
the driver's cleanup `ROLLBACK` was accepted in that mode too.

Do not assume atomic DDL across modes/builds. Earlier statements may already
have committed when a file fails. Repair actual database state before upstream
`force`; force does not undo SQL.

## 7. SQL and protocol boundaries

The lexical preflight rejects NUL bytes, non-UTF8 scripts, unterminated
quotes/comments/dollar quotes, top-level `COPY`, client backslash commands,
`DELIMITER`, `SOURCE`, `SPOOL`, `PROMPT`, standalone `/`, and unquoted
procedural bodies (`DECLARE`/`BEGIN` blocks or routine bodies outside native
quoting). It understands nested comments, quoted identifiers, ordinary and
escape strings, dollar-quoted bodies, escape-string continuation across
newlines/line comments, and mode-specific quoting: `q'...'` alternative quotes
in Oracle and MySQL modes, backticks in MySQL mode and brackets (with `]]`) in
SQL Server mode. Escape handling follows the session's live
`standard_conforming_strings`. It is not a complete SQL validator and does not
translate SQL between compatibility modes.

SQL Server mode has server-side batch restrictions: statements such as
`CREATE VIEW` and `CREATE FUNCTION` must be the only statement in a batch (live
evidence: `ERROR: 'CREATE VIEW' must be the only statement in the batch.
(SQLSTATE 42601)` and the equivalent `CREATE FUNCTION` error), and `CREATE SCHEMA`
must be the first statement. Because `Run` sends each file as one batch, SQL
Server-mode migration files must be structured accordingly (for example, put
such DDL in its own file). This is a server rule, not a driver splitting or
rewrite rule.
Write scripts for the connected mode; no cross-mode dialect portability is
promised.

Configure lexical settings before migration; scripts must not change their
meaning while a file is being parsed. Avoid changing authentication, routing,
database or lock ownership, including `DISCARD ALL` and advisory-unlock calls.
A fuzz target covers the tokenizer. Protocol tests exercise go-kingbase against
the real server through the integration suite; SQL mocks cover state/error
paths without a database.

## 8. Drop boundary

`Drop` removes supported tables, views, materialized views, sequences, native
functions/procedures and user-defined types/domains in the original schema,
including the state table. Catalog collection uses the `pg_catalog` tables
shared by the four modes: `pg_class` relations (extension-owned and
index/toast/composite relations excluded), `pg_proc` routines with identity
arguments and `pg_type` types/domains; `pg_constraint` foreign keys are dropped
first; a recursive `pg_depend` walk classifies internal/auto/extension/external
dependencies; topological ordering refuses cycles and external or
extension-owned dependencies before any DDL runs. Only native `RESTRICT` is
used, never `CASCADE`. Materialized views force a catalog re-list after their
removal. Types auto-dependent on a table in the schema (for example the
`Enum_<oid>`/`Set_<oid>` types generated by MySQL-mode `ENUM`/`SET` columns) are
not roots and disappear with their owning table; explicit enum/domain types are
still roots. Compatibility-only dictionary objects that do not appear in
`pg_catalog` are outside this Drop scope and must be removed explicitly.
Concurrent catalog changes or a later permission/DDL error can leave partial
cleanup.

## 9. Delivery and verification

Delivered with this design:

- `database/kingbase/` package: `kingbase.go`, `config.go`, `sql.go`,
  `drop.go`, `README.md`, unit tests (`kingbase_test.go`, `config_test.go`,
  `sql_test.go` with fuzzing, `drop_test.go`, `lock_test.go`,
  `regression_test.go`) and env-gated `integration_test.go`;
- `go.mod`/`go.sum` with the pinned client and `go mod tidy`;
- CLI composition: blank import and doc comment in `cmd/migrate-plus/main.go`,
  registry and composed-help tests in `cmd/migrate-plus/main_test.go`;
- `cmd/migrate-test` acceptance profiles: KingbaseES PG/Oracle/MySQL/SQLServer
  entries in `internal/acceptance/profiles.go`, native catalog/session adapters,
  four fixture sets under `internal/acceptance/fixtures/kingbase-*`, example
  targets in `examples/migration-targets.example.json` and unit tests;
- documentation: this design, the package README, root `README.md`,
  `docs/DESIGN.md`, and `THIRD_PARTY_NOTICES.md`;
- repository checks: `go build ./...`, `go test ./... -count=1`,
  `golangci-lint run ./...`, `git diff --check`, with repository-local caches.

### Real-server verification

On 2026-12-16 the integration suite ran against a single-node development
KingbaseES deployment: product banner `KingbaseES V009R001C010` (V9R1C10),
kernel `server_version` 12.1, four independent instances on ports 54321–54324
using `oracle`, `mysql`, `pg` and `sqlserver` compatibility modes, TLS enabled
and `sslmode=require` used by the tests, non-administrator business account in
disposable schemas of the `appdb` database. For each mode the following passed:

- upstream `database/testing` conformance;
- native advisory lock contention, acquisition/release, and survival across
  DDL, commit and rollback (including retention until `Close` releases it);
- durable version state, defensive rollback of unfinished transactions, and
  continued session usability after a failed statement;
- upstream dirty-state handling, `Force(1)` and `Down`;
- `StatementTimeout` discarding the session and releasing its lock;
- reopening existing dirty history;
- catalog-driven `Drop` removing parent/child tables with a local foreign key,
  a view, a sequence used as a column default, a composite type and overloaded
  functions.

On 2026-12-16 the four new `cmd/migrate-test` profiles were first run with the
production drivers and upstream engine on disposable schemas (single-schema run;
schemas recreated empty before each run; TLS `sslmode=require`):

| Profile | Pass | Skipped | Not applicable | Fail/blocked |
| --- | ---: | ---: | ---: | ---: |
| kingbase-pg | 246 | 21 | 0 | 0 |
| kingbase-oracle | 220 | 16 | 0 | 0 |
| kingbase-mysql | 265 | 19 | 2 | 0 |
| kingbase-sqlserver | 238 | 23 | 0 | 0 |

All executed cases and cleanups passed; the runner still exits 1 and reports
`complete=false` because skipped cases (built-in native capability placeholders,
external fault injection, cross-schema without a second target, and
mode-specific compatibility gaps) plus explicit not_applicable entries leave
coverage incomplete, as for the other product profiles. Real-mode discoveries
documented in the package guide: Oracle mode treats `''` as NULL, caps
`TIMESTAMP(9)` at microseconds and lacks RAW/BLOB/DBMS_LOB/Oracle object DDL
support; MySQL mode treats bare `CAST AS CHAR` as `CHAR(1)`, applies non-strict
NULL handling to `NOT NULL` columns, and implements `ENUM`/`SET` with auto-owned
`Enum_<oid>`/`Set_<oid>` types; SQL Server mode requires single-statement batches
for `CREATE VIEW`/`CREATE FUNCTION`, T-SQL `CAST` literals for temporal values
and `0x` literals for binary values, and lacks PostgreSQL arrays/INTERVAL. These
are compatibility restrictions of this deployment, not portable SQL;
skipped/not_applicable entries are not support claims. The package guide records
the later paired-schema run with `go-kingbase v0.2.1`, where each profile gained
one executed pass and one fewer skip; both runs had zero fail/blocked cases.

These results cover this server build, topology, account class, TLS mode and
the SQL exercised by the suite. Not verified: other KingbaseES builds,
compatibility behavior beyond the four tested modes, multi-host/failover or
`target_session_attrs` read-write selection, plaintext connections, TLS
certificate verification modes beyond `sslmode=require`, authentication methods
other than the deployed SCRAM, administrator accounts, concurrent-migration
behavior beyond the lock tests, compatibility-only dictionary objects outside
`pg_catalog`, and the skipped/not_applicable acceptance capabilities listed in
the reports. Unit tests alone do not establish real-server compatibility.

The v0.4.0 dependency update was validated by repository build, unit tests and
golangci-lint, and the client's documented live TLS acceptance now covers
`verify-full`; no new real-server migration-driver run was performed for that
bump, so the integration and acceptance counts above remain evidence from the
earlier client versions recorded with them.

## 10. Sources and unresolved evidence

The dependency was updated to v0.4.0 on 2026-12-31 after checking its changelog
and module metadata. Inspected on 2026-12-16:

- `go-kingbase` repository README, `docs/go-driver-usage.md`, `config.go`,
  `mode.go`, `identity.go`, `errors.go`, `connector.go`, `placeholders.go`,
  `transaction.go` and `session.go` at `v0.2.1` (module path, Go baseline,
  dependency-free `go.mod`, API, DSN options, mode verification, error and
  batch behavior, Apache-2.0 license/NOTICE);
- the v0.2.1 change binding transaction `COMMIT`/`ROLLBACK` to the
  `BeginTx` context, plus live integration re-run in all four modes after the
  upgrade;
- the supplied KingbaseES deployment manual for the four-instance topology,
  modes, connection parameters and server-side limitations;
- live probes on the supplied deployment confirming, in all four modes:
  `database_mode` values, `pg_catalog` and advisory-lock availability,
  `SAVEPOINT` idle SQLSTATE `25P01`, multiple-statement execution via the
  client, quoted-identifier and mode-specific quote support (`q'...'`,
  backticks, brackets), state-table catalog OIDs (`version` 20, `dirty` 21),
  `relkind`/`relpersistence`, transactional state writes and catalog-driven
  Drop of views, sequences, types and functions. A live probe also confirmed
  the SQL Server-mode batch restriction for `CREATE VIEW`/`CREATE SCHEMA`.

The driver's preflight is deliberately lexical, not a full mode-specific SQL
parser; nested or unusual quoting accepted by a future server build may need
the preflight updated alongside new live evidence.
