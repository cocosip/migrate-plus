# openGauss Driver Design

Scope: the `database/opengauss` driver's dependency decisions, server
capabilities, connection ownership, locking, version state, SQL and Drop
boundaries, and verification plan. Usage and operational instructions are in
the [driver guide](../database/opengauss/README.md).

## 1. Scope and decisions

Implement `database/opengauss` as an independent upstream
`github.com/golang-migrate/migrate/v4/database.Driver`, using the pure-Go
openGauss client selected by the user:
[go-opengauss](https://github.com/cocosip/go-opengauss).
Register only `opengauss`; applications continue to use upstream constructors,
sources, migration operations and dirty-state recovery. The distributed CLI
includes the driver. openGauss and Huawei GaussDB are different products on
different support lines; they use separate drivers, and neither is a fallback
for the other. See the [GaussDB design](GAUSSDB_DESIGN.md).

openGauss is PostgreSQL-derived (9.2-era kernel lineage). The user selected the
go-opengauss Go client and asked for the same session-ownership guarantees the
GaussDB driver already provides. The implementation therefore mirrors the
GaussDB driver's structure — one reserved session for migration SQL, state and
locking, no reconnect after fatal errors, strict migration state, catalog-driven
Drop without CASCADE — and changes only what the client or product requires.

The implementation enables **A, B, C, D and PG compatibility modes with
client_encoding UTF8** and valid UTF8 SQL files. It rejects unknown modes. It
checks `pgxc_node` when present and rejects coordinator topologies until
cluster-wide lock scope has been established. Compatibility mode is a fixed
property of each openGauss database; the same binary serves all supported modes
through separate connections.

The following are design defaults, not additional user requirements:

- Use the client's `database/sql` connector (`NewConnectorFromConfig` over
  `ParseDSN`); do not depend on its global `sql.Register` names.
- Use native openGauss metadata, parameters, locking and object definitions.
  Compatibility modes do not select the Oracle, DM or PostgreSQL driver.
- Prefer the client's existing whole-script execution path over a new SQL
  statement splitter. Keep framing and protocol restrictions explicit.
- Make small capability branches only for demonstrated server differences.
  No common database base class, dialect translator or migration engine.

MogDB and other openGauss distributions are not support claims; the server
banner must identify openGauss. Plain PostgreSQL is rejected with a pointer to
the upstream postgres driver.

## 2. Dependency findings and version policy

The dependency was upgraded on 2026-12-31 to the user-selected client
[`github.com/cocosip/go-opengauss`](https://github.com/cocosip/go-opengauss)
at `v0.5.0` (revision `f8db45c5703c391dd8e0d9b88282390a5f1a33b0`). It was
switched on 2026-12-15 from the earlier lib/pq-based connector, which is no
longer used. v0.5.0 exports `Config.Passfile` and `Config.SSLPassword`, fixes
the MD5-SHA256 (request 11) authentication proof, and broadens offline and live
coverage; the module remains standard-library only with a Go 1.27.0 baseline.

| Item | Source finding / design decision |
|---|---|
| Repository | `cocosip/go-opengauss` (github) |
| Declared module | `github.com/cocosip/go-opengauss` |
| Pinned dependency | `github.com/cocosip/go-opengauss v0.5.0` |
| Native package name | `opengauss` (imported as `opq`) |
| Connector API | `NewConnector(dsn)` / `ParseDSN(dsn)` / `NewConnectorFromConfig(Config)` + `sql.OpenDB` |
| URL parsing | `ParseDSN` accepts `postgres://`, `postgresql://`, `opengauss://` |
| Compatibility declaration | `Config.CompatibilityMode` and DSN `compatibilityMode` / `compatibility_mode`: `auto` (default), `A`, `B`, `C`, `PG`, `D`; a concrete declaration is validated against the server when a physical connection opens |
| Identifier quoting on the client | Exported `QuoteIdentifier` still emits standard double quotes; mode-aware quoting (`B` backticks, `U&"..."` for B names containing a backtick, others double quotes) is internal to the client's CopyIn and Listener paths |
| SQL driver registration | `opengauss` (not relied upon) |
| Parameters | Positional `$1`, `$2`, ... |
| Client baseline | `go.mod`: Go 1.27.0; native openGauss wire protocol 3.51 |
| License | MIT (`Copyright (c) 2026 The go-opengauss Authors`) |

The v0.5.0 client uses a `U&"..."` identifier for a B-mode name containing a
backtick because B-mode backtick syntax cannot escape one. It is not a SQL
dialect translator: `$n` placeholders remain unchanged in every mode and
ordinary SQL is passed through. Its recorded live acceptance covers openGauss
7.0.0 in PG, A, B, C and D modes (31-function suite run on 2026-12-30),
including MD5, MD5-SHA256 and SM3 authentication and mutual TLS. The migration
driver does not rely on the client's static
`QuoteIdentifier` for generated state or Drop SQL; it owns mode-aware quoting
for all of its generated SQL, matching the client's `U&"..."` rule for B-mode
names containing backticks. The migration driver separately verified C and D
against openGauss 7.0.0 as recorded below.

The client is pure Go with no external module dependencies: its `go.mod`
contains only the module path and Go 1.27.0 directive. It implements openGauss
authentication (SHA256, MD5-SHA256, SM3, MD5 and cleartext), TLS and COPY
without cgo. The client resolves through the default Go module proxy and
checksum database; no `replace` or `GOPRIVATE` configuration is required. Keep
the project's Go 1.27 minimum, Go 1.27 CI and `CGO_ENABLED=0` builds.
Implementation replaces the pinned dependency and runs `go mod tidy`; unrelated
dependency upgrades are outside this change. Preserve the client's MIT notice
in dependency/release attribution.

## 3. Server configuration and capabilities

Initialization runs one metadata round trip resolving `pg_catalog.version()`,
`current_database()`, `current_schema()`, `sql_compatibility`,
`max_identifier_length`, `standard_conforming_strings`,
`transaction_read_only`, `client_encoding`, and the B-mode
`dolphin.b_compatibility_mode` and `dolphin.sql_mode` settings from
`pg_settings`. It then requires:

- the product banner to identify openGauss (case-insensitive). A `gaussdb`
  banner is rejected with a pointer to the GaussDB driver; a PostgreSQL banner
  with a pointer to the upstream postgres driver;
- a non-system target schema (`pg_*`, `information_schema` rejected);
- A, B, C, D or PG `sql_compatibility` and UTF8 `client_encoding` for the SQL preflight;
- for B mode, present and valid `dolphin.b_compatibility_mode` (`on` or `off`)
  and `dolphin.sql_mode`. Missing or unknown values abort initialization or a
  later refresh rather than guessing how quotes and `#` comments tokenize;
- a writable session (`transaction_read_only` off);
- the migrations table within the server identifier limit;
- a resolvable `pg_namespace` OID for the target schema;
- absence of distributed coordinators: when `pg_catalog.pgxc_node` exists,
  `node_type = 'C'` rows abort initialization. Standalone openGauss instances
  expose no coordinator rows and pass.

Capabilities are re-resolved before each nonempty file so session changes cannot
invalidate the lexical preflight assumptions.

## 4. Public API, URL and ownership

`Open(url)` parses the URL before the client sees it: scheme must be exactly
`opengauss`; `x-migrations-table` and `x-statement-timeout` are removed from the
query; duplicate parameters, empty migration values, fragments, conflicting
database aliases, read-only `target_session_attrs` and non-off
`default_transaction_read_only` are rejected. The remaining URL is handed to
`opq.ParseDSN`, and the resulting `*opq.Config` to `NewConnectorFromConfig` +
`sql.OpenDB`. Native parse errors are masked so URL passwords never leak into
error text.

The native client options `compatibilityMode` and `compatibility_mode` pass
through `parseURL` to `opq.ParseDSN`; a concrete declaration is validated by
go-opengauss when the connection opens. The option declares the fixed database
mode and never changes the server. The migration driver does not add another
mode option to `Config`: it reads the server-reported `sql_compatibility` during
initialization and before each nonempty file, and uses that observed mode for
its own generated SQL. `WithInstance` therefore has the same behavior without
requiring a mode declaration from its caller.

`WithInstance(*sql.DB, *Config)` accepts any pool whose connections speak the
openGauss wire protocol, including pools built from multi-host DSNs by the
caller. It reserves one physical `*sql.Conn` for all driver work. Success
transfers pool ownership: `Close` closes the session and the pool. Failed
construction discards the reserved connection and leaves the caller's pool
open. A nil pool, invalid table name or negative timeout is rejected before any
connection is reserved.

`Config` exposes `MigrationsTable` (default `schema_migrations`, ASCII
identifier, lowercase, at most 63 bytes and within the server limit) and
`StatementTimeout` (applied as a context timeout to every operation, including
whole files and individual lock attempts).

## 5. Locking and failure lifecycle

Lock uses `pg_try_advisory_lock($1::bigint)` on the reserved session, retrying
contention every 100 ms until acquisition, caller timeout, statement timeout or
`Close`. The lock identity comes from upstream
`database.GenerateAdvisoryLockId(database, schema, table)`. Unlock requires the
server to confirm `pg_advisory_unlock` returned true; otherwise held state is
preserved. Reentrant `Lock` and `Unlock` without a lock return the upstream
`ErrLocked`/`ErrNotLocked` sentinels. Initialization acquires the same lock
around state-table setup, bounded by `migrate.DefaultLockTimeout`.

`discard()` marks the driver broken and destroys the reserved physical
connection through `sql.Conn.Raw` returning `driver.ErrBadConn`; `database/sql`
then closes the underlying client connection. After a discard, every method
fails with `sql.ErrConnDone` until the caller constructs a new driver. Errors
classified as fatal are: transport errors (`ErrBadConn`, `ErrConnDone`, EOF,
net.Error), context cancellation/deadline, and native `*opq.Error` with SQLSTATE
class `08` or FATAL/PANIC severity. SQLSTATE class `08` errors from
wire-compatible client pools are matched through the `SQLState() string`
interface, so foreign pools keep connection-failure classification; only the
go-opengauss client contributes severity. Server-level errors are wrapped in upstream
`database.Error` with the offending query.

## 6. Version state and migration execution

Generated identifiers use standard double quotes in A, C, D and PG modes and
backticks in B mode. A B-mode name containing a backtick uses a `U&"..."`
identifier, with embedded backslashes and double quotes doubled. This applies
to the state table, its `version` and `dirty` column identifiers, and all names
used by Drop. Migration scripts themselves are executed unchanged; B mode
requires its native SQL forms (for example backticks and `CONCAT`, because `||`
is logical OR there). The driver does not translate scripts or emulate product
semantics.

The state table is created under the migration lock as
`CREATE TABLE <mode-quoted schema>.<mode-quoted table> (<mode-quoted version>
BIGINT NOT NULL PRIMARY KEY, <mode-quoted dirty> SMALLINT NOT NULL CHECK
(<mode-quoted dirty> IN (0, 1)))`. An existing relation must be a
permanent ordinary table (`relkind 'r'`, `relpersistence 'p'`); unlogged and
temporary tables are rejected. Its `version`/`dirty` columns are validated by
catalog type OIDs (BIGINT primary version, non-null integer dirty) and must not
be identity (`pg_attribute.attidentity`) or generated (`pg_attrdef.adgencol`)
columns. `Version`
rejects corrupt or multiple rows. `SetVersion` commits DELETE + conditional
INSERT inside one transaction, writes dirty state before running each file,
including dirty version -1, and discards the session when a commit is uncertain.

`Run` reads the whole file unchanged, refreshes capabilities, runs the lexical
preflight, then executes the file as one native simple query. Unlike the
GaussDB driver, this client exposes no server transaction-status API on the
reserved session. After successful execution, Run probes with `SAVEPOINT`:
success means the script left a transaction open; SQLSTATE `25P01` means the
session is idle. Other probe errors fail the migration. When the session is not
confirmed idle — a failed script, an open transaction or an uncertain probe —
Run issues a defensive `ROLLBACK` to clear open or aborted transactions, with a
five-second timeout covering the probe and rollback; a confirmed idle session
skips the rollback. Unfinished transactions return an
error so upstream retains dirty state. A failed ROLLBACK discards the session.
Idle probes can log an expected `25P01` error. Explicit
`BEGIN ... COMMIT` pairs remain valid SQL and commit normally.

Do not assume atomic DDL across modes/builds. Earlier statements may already
have committed when a file fails. Repair actual database state before upstream
`force`; force does not undo SQL.

## 7. SQL and protocol boundaries

The preflight is lexical, not a SQL parser. It rejects NUL bytes, non-UTF8
scripts, unterminated quotes/comments/dollar quotes, top-level COPY, psql/gsql
backslash commands, `DELIMITER`, `SOURCE`, `SPOOL`, `PROMPT`, standalone `/`,
and unquoted procedural bodies (`DECLARE`/`BEGIN` blocks outside native
quoting). It understands nested comments, double-quoted identifiers outside B
mode, ordinary, escape and dollar-quoted strings, escape-string continuation
across newlines and line comments, positional `$n` parameters, B-mode backtick
identifiers, and `U&"..."` identifiers for B-mode names containing backticks,
using the session's live `standard_conforming_strings`.

B mode is lexically different: double quotes delimit strings, not identifiers.
The preflight honors backslash escapes inside those strings only when the live
`dolphin.sql_mode` contains `escape_quotes`, while doubled quotes remain valid
in either setting. When the live `dolphin.b_compatibility_mode` is `on`, `#`
starts a line comment; when it is `off`, `#` is not treated as a comment. This
prevents a `\"` escape or `#` comment from hiding a top-level COPY from the
guard. Backticks remain rejected in A, C, D and PG modes.

OpenGauss 7.0.0 A mode does not implement Oracle `q'...'` or `nq'...'`
alternative quoting: the server parses `q`/`nq` as identifiers or typed
literals. The preflight therefore does not treat those forms as quoted strings,
so statements after them remain visible to the COPY guard. C and D use the
standard double-quote and string framing above. A fuzz target covers the
tokenizer.

Protocol tests exercise the go-opengauss client against an in-memory wire backend,
covering idle, open and aborted transaction cleanup and subsequent session reuse.
SQL mocks cover upstream dirty-state handling and error paths; real-server
integration tests remain separate. Configure lexical settings before migration; scripts must
not change their meaning while a file is being parsed. Avoid changing
authentication, routing, database or lock ownership, including `DISCARD ALL`
and advisory-unlock calls.

## 8. Drop boundary

Drop removes supported tables, views/materialized views, sequences, native
functions/procedures and user-defined types/domains in the original schema,
including the state table, using mode-appropriate identifier quoting. Catalog
collection is identical in shape to the
GaussDB driver: `pg_class` relations (extension-owned and index/toast/composite
relations excluded), `pg_proc` routines with identity arguments, `pg_type`
types and domains. In B mode, server-returned routine identity arguments use
backtick quoting with doubled embedded backticks, which the B parser cannot
parse; Drop rewrites those identifier tokens to backticks or `U&"..."` as
appropriate before generating the DDL. `pg_constraint` foreign keys dropped first; a recursive
`pg_depend` walk classifying internal/auto/extension/external dependencies;
topological ordering that refuses cycles and external or extension-owned
dependencies before any DDL runs. Only native `RESTRICT` is used, never
`CASCADE`. Materialized views force a catalog re-list after their removal.
openGauss 7 reports global-cache sequences as relkind `z`/`Z`; these and
`S`/`L` are dropped as sequences. Domains are removed with `DROP TYPE` because
openGauss rejects `DROP DOMAIN` with SQLSTATE `0A000`; this was exercised in A,
B and PG modes.
Concurrent catalog changes or a later permission/DDL error can leave partial
cleanup.

## 9. Delivery and verification

Delivered with this design:

- `database/opengauss/` package: `opengauss.go`, `config.go`, `sql.go`,
  `drop.go`, `README.md`, unit tests (`opengauss_test.go`, `multi_mode_test.go`, `config_test.go`,
  `sql_test.go` with fuzzing, `drop_test.go`, `lock_test.go`,
  `regression_test.go`, `protocol_test.go`) and env-gated `integration_test.go`;
- `go.mod`/`go.sum` with the pinned client and `go mod tidy`;
- CLI composition: blank import and doc comment in `cmd/migrate-plus/main.go`,
  registry and composed-help tests in `cmd/migrate-plus/main_test.go`;
- documentation: this design, the package README, root `README.md`,
  `docs/DESIGN.md`, `docs/MIGRATION_TESTING.md`, `docs/changelog.md`,
  `THIRD_PARTY_NOTICES.md`, and the GaussDB
  documents' openGauss scope statements updated to point here;
- repository checks: `go build ./...`, `go test ./... -count=1`,
  `golangci-lint run ./...`, `git diff --check`, and a `CGO_ENABLED=0` build,
  all with the repository-local caches.

Real-server verification ran on 2026-12-17 against single-node openGauss 7.0.0
(build 2397a86f) in PG, A, B, C and D mode databases with a non-administrator
database owner, TCP `sslmode=disable` and disposable schemas. Earlier PG and A
runs on 2026-12-15 used TLS (`sslmode=require`). The integration command
`go test -tags integration ./database/opengauss -run TestIntegration -count=1 -v`
passed in all five modes (including after the v0.3.1 upgrade), covering upstream conformance, mode-quoted native
scripts and identifiers, matching and mismatching `compatibilityMode`
declarations, lock survival, durable state, defensive rollback, dirty
force/down, timeout disposal, cross-schema dependency handling, catalog Drop
including domains, native type round trips, B-mode escaped double-quoted
strings and `#` comments, rejection of COPY hidden by those forms, and
rejection of identity state columns. B-mode table and column names containing
backtick, double-quote and backslash characters were created, queried and
dropped through the generated `U&"..."` identifiers. A B-mode function taking a
type name containing a backtick was also created and dropped through the
rewritten identity-argument path. The standalone `cmd/migrate-test` A, B, C,
D and PG profiles each passed 247 cases with 0 failures and 0 blocked cases;
conditional capability entries remained skipped (28 for A, 20 for the other
modes), so the runner reports `complete=false` and exits 1, as designed. The
acceptance type assertions use B-mode semantics where they differ from A/PG
(`||` is logical OR, `CHAR(4)` is not padded, `TIMESTAMP` metadata reports with
time zone); these are test expectations, not driver translations. C and D
passed the PG-style fixtures and type assertions without mode-specific
exceptions.

The v0.5.0 dependency update was validated by repository build, unit tests and
golangci-lint; the client's own 2026-12-30 live suite covers all five modes. No
new real-server migration-driver run was performed for that bump, so the
five-mode integration and acceptance results above remain evidence from the
2026-12-17 run (including after the earlier v0.3.1 upgrade).

## 10. Sources and unresolved evidence

Inspected on 2026-12-15 and updated for the v0.3.1 dependency on 2026-12-17;
the v0.4.0 bump on 2026-12-23 and v0.5.0 bump on 2026-12-31 were checked
against each release's changelog and `go.mod` (Go 1.27.0 baseline, no external
dependencies):

- go-opengauss repository README and source at `v0.3.1` (module path,
  `sql.Register` name, `NewConnector`/`ParseDSN`/`NewConnectorFromConfig`,
  `NewConnectorWithDialer`, `Config.CompatibilityMode`, `QuoteIdentifier`,
  `*opengauss.Error` shape, URL schemes and pure-Go dependency-free `go.mod`);
- Go module proxy `/@v/list` and checksum database lookup; v0.3.1 was fetched
  directly from the tagged GitHub repository because the configured proxy did
  not yet index the tag;
- openGauss server source: `src/gausskernel/storage/access/transam/xact.cpp`
  (`RequireTransactionChain` reports SQLSTATE `25P01` outside a transaction)
  and `src/common/backend/parser/scan.l` (`quotecontinue` retains escape mode).
- live openGauss 7.0.0 probes for `dolphin.b_compatibility_mode`,
  `dolphin.sql_mode`, B-mode double-quoted string escaping and `#` comments,
  A-mode `q'...'`/`nq'...'` parsing, B-mode `U&"..."` identifiers containing
  backtick/quote/backslash characters, and `PREPARE`/`EXECUTE` with `$1` in all
  five modes.

Real-server evidence now covers SHA256 authentication, SAVEPOINT probe and
idle-session ROLLBACK behavior in A, B, C, D and PG modes, standalone `pgxc_node`
behavior, materialized views, openGauss 7 sequence relkinds `z`/`Z`, and domain
Drop via `DROP TYPE` on openGauss 7.0.0 build 2397a86f. SM3 authentication,
distributed locking, failover, other server builds and TLS during the
five-mode run remain unverified.
