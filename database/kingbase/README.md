# KingbaseES migration driver

Native KingbaseES driver for `github.com/golang-migrate/migrate/v4`, using the
pure-Go client
[`github.com/cocosip/go-kingbase v0.4.0`](https://github.com/cocosip/go-kingbase/tree/v0.4.0).
The driver registers `kingbase` and has been exercised against KingbaseES
V009R001C010 (V9R1C10) in all four compatibility modes (`oracle`, `mysql`, `pg`
and `sqlserver`) over TLS with disposable schemas. See the
[design and evidence](../../docs/KINGBASE_DESIGN.md).

The client v0.4.0 adds PG-mode `:n`/`$name` placeholder binding, live TLS
acceptance through `sslmode=verify-full`, and offline regression cases; the
migration driver uses `?` placeholders and requires no source changes.

That build is verification evidence, not a fixed-version requirement: the
driver has no build-number gate and selects behavior from the server's
`database_mode` and session settings. Other builds and topologies remain
unverified.

## Compatibility modes

KingbaseES fixes `database_mode` when an instance is created with `initdb` and
cannot change it at runtime. Four modes normally means four independent
instances and ports, each storing its own databases, schemas and accounts. All
four speak KingbaseES's PostgreSQL-derived wire protocol; MySQL and SQL Server
mode are SQL/data-dictionary compatibility modes, not native MySQL/TDS
endpoints.

The driver reads `database_mode` from the authenticated server during
initialization and enables all four values. It does not infer a mode from type
names or ports and does not translate SQL between dialects. The native
`compatibility_mode` option (`auto` by default; `pg`, `oracle`, `mysql`, or
`sqlserver` to pin) only declares client semantics and is checked by
go-kingbase against the server. A mismatch fails the connection.

## URL and CLI

```sh
migrate-plus -path ./migrations -database 'kingbase://user:password@host:54321/appdb?sslmode=require&search_path=app&x-statement-timeout=30000' up
```

The database path (`/appdb`) identifies the database; `search_path` selects the
schema that `current_schema()` resolves for migration SQL and state. Create the
intended, empty disposable schema before running migrations. URL-encode
credentials and query values (for example `#` as `%23` and space as `%20`);
`+` remains a literal plus, and native query encoding and alias order are
preserved after migration options are removed.

| Migration parameter | Meaning |
|---|---|
| `x-migrations-table` | Default `schema_migrations`; ASCII `[A-Za-z][A-Za-z0-9_]*`, at most 63 bytes and within the server `max_identifier_length`. Case is preserved and the name is always quoted |
| `x-statement-timeout` | Positive integer milliseconds; bounds the entire SQL file, each internal operation including state `COMMIT`, and the entire lock attempt; absent means no driver timeout |

Migration options are removed before native parsing; unknown `x-*` options,
duplicate query parameters, empty migration values and URL fragments are
rejected. The remaining URL is parsed by `go-kingbase.ParseConfig` and opened
through `kingbase.NewConnector` + `sql.OpenDB`. Native options include
`sslmode` (`require` by default, `disable`, `require`, `verify-ca`,
`verify-full`), `sslrootcert`, `sslcert`, `sslkey`, `connect_timeout`,
`application_name`, `search_path`, `target_session_attrs` (`any` or
`read-write`) and `compatibility_mode`. Only the PG wire protocol is accepted;
`wire_protocol=mysql` is rejected. Read-only target routing is rejected.
Native parse errors are masked so credentials are not echoed.
Only `x-*` query segments are stripped; the remaining raw query is passed
through without re-encoding or sorting, so `%20` stays a space, `+` stays a
literal plus, and alias precedence (`mode=oracle&compatibilityMode=pg` selects
`pg`) is preserved.

The distributed CLI compiles in this driver. A custom CLI or application must
import it explicitly; Go drivers are selected at build time.

## Library

```go
import (
    "github.com/golang-migrate/migrate/v4"
    _ "github.com/golang-migrate/migrate/v4/source/file"
    _ "github.com/cocosip/migrate-plus/database/kingbase"
)

m, err := migrate.New("file://migrations", databaseURL)
// Check err, call m.Up()/Down(), and handle both errors returned by m.Close().
```

For an existing pool, build a dedicated go-kingbase pool and use
`WithInstance`:

```go
import (
    "database/sql"
    "time"

    kb "github.com/cocosip/go-kingbase"
    "github.com/cocosip/migrate-plus/database/kingbase"
    "github.com/golang-migrate/migrate/v4/database"
)

func openDriver(nativeURL string) (database.Driver, error) {
    config, err := kb.ParseConfig(nativeURL)
    if err != nil {
        return nil, err
    }
    connector, err := kb.NewConnector(config)
    if err != nil {
        return nil, err
    }
    pool := sql.OpenDB(connector)
    driver, err := kingbase.WithInstance(pool, &kingbase.Config{
        StatementTimeout: 30 * time.Second,
    })
    if err != nil {
        _ = pool.Close()
        return nil, err
    }
    return driver, nil
}
```

Use upstream `migrate.NewWithDatabaseInstance` with the returned driver, or
`migrate.NewWithInstance` with an embedded `source/iofs` instance. Do not expose
native client parse errors to untrusted users.

`WithInstance` accepts any `*sql.DB` whose connections speak KingbaseES's
PG-derived protocol and provide the required `pg_catalog` and advisory-lock
functions, including pools built from go-kingbase connectors or multi-host
DSNs. It reserves one physical connection and copies `Config` (nil selects
defaults). Success transfers ownership of the pool: driver `Close` closes the
session and pool. Failed construction discards its reserved connection but
leaves the caller-owned pool open. Config timeout zero means no timeout;
negative is invalid. Do not share the migration pool with application traffic.

## Server checks and SQL files

Initialization reads `version()`, `current_database()`, `current_schema()`,
`database_mode`, `max_identifier_length`, `standard_conforming_strings`,
`transaction_read_only` and `client_encoding` from the reserved session. It
requires a KingbaseES product banner, a mode among `pg`/`oracle`/`mysql`/
`sqlserver`, a non-system target schema (`pg_*`, `information_schema`, `sys`,
`sys_*`, `sysaudit`, `sysmac`, `wmsys` are rejected), a writable session,
UTF8 client encoding, an existing schema identity and a migration table within
the server identifier limit. Capabilities are refreshed before each nonempty
migration file.

`Run` sends the entire file unchanged through native simple-query execution
(the go-kingbase batch path). It does not split on semicolons, translate
dialects, or insert transaction commands into the file. Write SQL for the
connected mode; for example, Oracle mode accepts Oracle-style types, MySQL mode
accepts MySQL syntax, and SQL Server mode implements a T-SQL subset. SQL Server
mode also imposes native batch restrictions: `CREATE VIEW` and `CREATE FUNCTION`
must be the only statement in a batch, and `CREATE SCHEMA` must be the first
statement; put such DDL in its own migration file or structure each file so it
is valid for that mode.

The lexical preflight rejects invalid UTF8, NUL bytes, unterminated quoted
values/comments/dollar quotes, top-level `COPY`, client backslash commands,
`DELIMITER`, `SOURCE`, `SPOOL`, `PROMPT`, standalone `/` terminators and
unquoted procedural bodies or routine bodies (`DECLARE`/`BEGIN` blocks
outside native quoting). It recognizes nested comments, quoted identifiers,
ordinary and escape strings, dollar quoting, and mode-specific quoting
(`q'...'` in Oracle and MySQL modes, backticks in MySQL mode, brackets in SQL
Server mode), using the session's live `standard_conforming_strings`. It is not
a complete SQL validator. Configure lexical settings before migration; scripts
must not change their meaning while a file is being parsed. Avoid changing
authentication, routing, database or lock ownership, including `DISCARD ALL`
and advisory-unlock calls.

After successful execution, `Run` probes with `SAVEPOINT`: success means the
file left a transaction open, while SQLSTATE `25P01` means no transaction is
active. Other probe errors fail the migration. When the session is not
confirmed idle — a failed script, an open transaction or an uncertain probe —
`Run` issues `ROLLBACK` with a fresh five-second timeout, clearing open or
aborted transactions; a confirmed idle session needs no rollback. Unfinished
transactions return an error so upstream retains dirty state. Explicit
`BEGIN ... COMMIT` pairs remain supported in their native syntax; SQL Server
mode requires `BEGIN TRANSACTION` and `COMMIT TRANSACTION` (bare `BEGIN` is
rejected by that server, while the driver's idle-cleanup `ROLLBACK` works).
Failed cleanup, timeouts and connection failures discard the physical session;
continuing requires a new driver, with no reconnect or SQL replay.
With go-kingbase v0.2.1 and later, the transaction retains the `BeginTx`
context for `COMMIT`, so `StatementTimeout` also bounds the state `COMMIT`; a
sent COMMIT whose outcome becomes uncertain discards the session.

State uses BIGINT `version` and SMALLINT `dirty` (0/1), committed with
transactional `DELETE`/`INSERT`, including dirty version `-1`. Empty history
returns upstream `NilVersion`. An existing relation must be a permanent
ordinary table (`relkind='r'`, `relpersistence='p'`); temporary and unlogged
tables are rejected. Its columns must be exactly a non-null BIGINT primary-key
`version` and non-null integer `dirty`; extra columns are rejected. Existing
state is never rebuilt or cleared automatically.

Do not assume atomic DDL across modes. Earlier statements may already have
committed when a file fails. Repair actual database state before upstream
`force`; force does not undo SQL.

### Observed compatibility-mode behavior

The 2026-12-16 acceptance run (KingbaseES V009R001C010) established these
mode-specific behaviors; they are server traits, not driver translations:

- Oracle mode treats `''` as NULL, caps `TIMESTAMP(9)` at microsecond precision,
  does not provide `RAW`/`BLOB`/`DBMS_LOB`, and rejects Oracle object/collection
  type DDL through the migration preflight (it requires unquoted procedural
  blocks). `BYTEA`, `TEXT`, `BOOLEAN` and `CAST(... AS VARCHAR)` work and are
  used for the corresponding portable checks.
- MySQL mode treats bare `CAST(v AS CHAR)` as `CHAR(1)`; use an explicit
  `VARCHAR(n)` cast. It does not implement `TINYINT`/`SMALLINT`/`MEDIUMINT
  UNSIGNED`, stores NULL non-strictly in `NOT NULL` columns (so the acceptance
  null-constraint case is `not_applicable`), and BLOB-family columns do not
  accept `X'..'` binary literals directly. `ENUM`/`SET` are implemented with
  auto-generated `Enum_<oid>`/`Set_<oid>` types that are auto-dependent on their
  table and are not treated as independent Drop roots.
- SQL Server mode requires `CREATE VIEW`/`CREATE FUNCTION` to be the only
  statement in a batch, uses T-SQL `CAST(... AS DATE/TIME/TIMESTAMP)` instead of
  PostgreSQL temporal literals, has no `INTERVAL` column type or PostgreSQL array
  syntax, and represents binary values with `0x..` literals and `CONVERT`.
- All modes read `pg_catalog`, `current_setting()`, advisory locks and `SAVEPOINT`
  state detection through the PG-derived protocol; SQL must match the connected
  mode, and no cross-mode translation is attempted.

## Locking, privileges and Drop

`Lock` uses native session `pg_try_advisory_lock(bigint)` and `Unlock` uses
`pg_advisory_unlock(bigint)`; a release is accepted only when the server
returns true. Lock identity comes from upstream
`database.GenerateAdvisoryLockId(database, schema, table)`, so it binds to the
selected database, actual schema and migrations table. Contention is retried
every 100 ms. Upstream `LockTimeout` only limits the caller's wait; `Close`
cancels pending acquisition and releases a held lock. Use
`x-statement-timeout` to bound acquisition itself. Initialization acquires the
same lock around state-table setup, bounded by `migrate.DefaultLockTimeout`
(15 seconds, or the CLI `-lock-timeout` value); a shorter driver statement
timeout takes precedence. Library callers must set the default before
construction.

The account needs CONNECT, schema USAGE/CREATE, read access to the native
`pg_catalog` views and settings, EXECUTE on the advisory-lock functions, DML on
the state table, and privileges for its migration SQL. Drop additionally needs
ownership or equivalent privileges for objects it removes. Do not target
system schemas or share migration pools with application traffic.

`Drop` removes supported tables, views, materialized views, sequences, native
functions/procedures and user-defined types/domains in the original schema,
including the state table. It preflights visible catalog dependencies and
rejects external dependents, external owned objects, extension ownership,
unsupported objects and unresolved cycles before any DDL. Local foreign keys
are removed first; other objects are ordered by dependency. Only native
`RESTRICT` is used, never `CASCADE`, and it never drops the schema, database or
user. Types auto-dependent on a schema relation (for example MySQL-mode
`Enum_<oid>`/`Set_<oid>` types) are not roots and are removed with their owning
table. Compatibility-only dictionary objects that do not appear in `pg_catalog`
are outside this Drop scope and must be removed explicitly. Concurrent catalog
changes or a later permission/DDL error can leave partial cleanup. Close and
reopen after Drop. Never run it on a shared schema.

## Integration tests

Normal tests use SQL mocks and need no database. Real-server tests are opt-in
and destructive; each compatibility mode has its own environment variable:

```powershell
$env:MIGRATE_PLUS_KINGBASE_ORACLE_TEST_URL = 'kingbase://user:password@host:54321/appdb?search_path=disposable&sslmode=require&x-statement-timeout=15000'
$env:MIGRATE_PLUS_KINGBASE_MYSQL_TEST_URL = 'kingbase://user:password@host:54322/appdb?search_path=disposable&sslmode=require&x-statement-timeout=15000'
$env:MIGRATE_PLUS_KINGBASE_PG_TEST_URL = 'kingbase://user:password@host:54323/appdb?search_path=disposable&sslmode=require&x-statement-timeout=15000'
$env:MIGRATE_PLUS_KINGBASE_SQLSERVER_TEST_URL = 'kingbase://user:password@host:54324/appdb?search_path=disposable&sslmode=require&x-statement-timeout=15000'
go test -tags integration ./database/kingbase -run TestIntegration -count=1 -v
```

Use an empty disposable schema per mode. The suite reuses upstream conformance
tests and checks lock survival through DDL/commit/rollback, durable state and
defensive rollback recovery, dirty force/down recovery, timeout disposal,
history reopen and catalog-driven Drop. These tests destroy the selected
schema's supported objects. Do not run them concurrently on the same schema.

Record the exact server build, mode and topology when running these tests. On
2026-12-17 all four modes were exercised in this repository with
`go-kingbase v0.2.1` against
single-node KingbaseES V009R001C010 (V9R1C10, server_version 12.1), four
instances on ports 54321–54324, using a non-administrator business account and
TLS (`sslmode=require`) with disposable schemas. All integration subtests
passed for all four modes.

The `cmd/migrate-test` acceptance runner also has KingbaseES profiles. Add the
four targets from `examples/migration-targets.example.json` to a local ignored
configuration and point `MIGRATE_TEST_KINGBASE_{ORACLE,MYSQL,PG,SQLSERVER}` at
an empty disposable schema per mode, for example
`kingbase://user:password@host:54323/database?search_path=mp_test&sslmode=require`.
Then run `go run ./cmd/migrate-test -config targets.local.json -target kingbase-pg -report migration-report.json`.
On 2026-12-17, with `go-kingbase v0.2.1`, both members of a paired-schema setup for each profile had zero
fail/blocked cases and clean cleanups: PG 247 pass/20 skipped, Oracle 221/15,
MySQL 266/18 plus 2 explicit `not_applicable`, SQL Server 239/22. Exit code
remains 1 and `complete=false` because skipped capabilities and the missing
external fault-injection facility make coverage incomplete;
skipped/not_applicable cases are not support claims. Other builds,
multi-host/failover deployments, plaintext connections, other authentication
methods, administrator accounts, compatibility-only objects outside
`pg_catalog` and those skipped capabilities remain unverified.
