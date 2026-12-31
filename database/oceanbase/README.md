# OceanBase migration driver

**Status: implemented, included in the distributed CLI, and exercised against a
real server.** The standalone `cmd/migrate-test` runner passed all applicable
cases against OceanBase 4.4.2.2 in MySQL and Oracle tenants on 2026-12-17 with
the then-pinned `go-oceanbase v0.4.2`;
skipped capabilities remain explicit, so coverage is still incomplete.
OceanBase 4.4.2.2 is verification evidence, not a fixed-version restriction:
the driver has no release-number gate and detects the tenant mode from native
server metadata. Other builds and OBProxy paths remain unverified.
See the [design](../../docs/OCEANBASE_DESIGN.md) for decisions and evidence.

The package implements upstream `database.Driver` using
`github.com/cocosip/go-oceanbase v0.5.1`. Consumers keep using
`github.com/golang-migrate/migrate/v4` and import this package to register
`oceanbase`. The Oracle, DM, GaussDB, openGauss and KingbaseES drivers remain
separate packages.

## Connection configuration

Native URL examples (placeholders, not verified deployment examples):

```text
oceanbase://app%40tenant:password@127.0.0.1:2881/demo?compatibilityMode=mysql
oceanbase://app%40tenant:password@127.0.0.1:2881/?compatibilityMode=oracle
```

`compatibilityMode=auto` uses the native client's authenticated mode detection.
Explicit mode mismatches are rejected by the native client. The native client
uses `compatibilityMode` for this option (renamed from the earlier `mode` DSN
option).
Credentials use URL encoding.
The URL opener removes these migration options before native DSN parsing:

| Option | Meaning |
|---|---|
| `x-migrations-table` | Default `schema_migrations`; a plain ASCII identifier, at most 64 bytes |
| `x-statement-timeout` | Positive milliseconds; omitted means no operation deadline |

Duplicate, empty and unknown migration options fail. Native unknown options
also fail. The opener enables `allowMultiStatements=true`; explicitly disabling
it is rejected. Database auto-creation and explicitly read-only routing are
rejected. Configure native TLS, credentials and transport policies as appropriate
through the native connector; this package does not add TLS defaults.
The native `commitTimeout` option bounds the transaction `COMMIT` exchange
(default 10 seconds in v0.5.1). State `COMMIT` is bounded by the `BeginTx`
context, so a configured `StatementTimeout` also applies, and by native
`commitTimeout`; whichever expires first discards the session on timeout.
The v0.5.1 client bounds streamed parameter commands on explicit cluster routes
with negotiated OB20, gives metadata dictionary probes independent deadlines,
and rejects ODP administration sessions. Its upstream live validation covers
direct TLS and single-node ODP in both modes; this repository has not rerun the
migration driver against a server for v0.5.1.

`WithInstance(*sql.DB, *Config)` requires a dedicated idle go-oceanbase pool,
autocommit enabled, and `AllowMultiStatements=true`. It reserves a physical
connection, verifies native metadata and checks that a transaction can begin and
roll back without committing caller work. Success transfers pool ownership to
the migration driver. Failure discards the reserved session and leaves the pool
caller-owned. `Close` releases the lock and closes both session and owned pool.
Do not pass a shared application pool.

## Lock prerequisites

MySQL uses `GET_LOCK`, `IS_USED_LOCK` and `RELEASE_LOCK`. Oracle uses
`DBMS_LOCK.REQUEST` with exclusive mode and `release_on_commit => FALSE`, and
`DBMS_LOCK.RELEASE`. Oracle requires the corresponding package execution grant.
Locks are scoped by the native tenant namespace and a hash of mode, actual
schema and migrations table. The Oracle numeric ID occupies 30 bits; a collision
can cause unnecessary contention, not simultaneous migration.

Initialization checks ownership after both `COMMIT` and `ROLLBACK` before
creating or accepting the version table. Oracle expects `REQUEST` to report
already-owned (`4`); MySQL checks the owning connection ID without reacquiring
the lock. Unsupported locks, missing privileges, wrong return values and lost
ownership fail initialization. There is no process-lock or transaction-lock
fallback. Acquisition errors with uncertain ownership discard the session.

**Oracle compatibility is conditional.** The English V4.3.5/V4.4.2 REQUEST pages
say `release_on_commit` supports only `TRUE`; that is a machine-translation
error. The Chinese originals (all versions) and English V5.0.1 state that `TRUE`
and `FALSE` are supported, default `FALSE`, and the examples pass `FALSE`.
Oracle mode is documented as Enterprise Edition only. Servers that implement
only transaction-scoped locks are still rejected by the startup probe, and
actual behavior remains unverified live. MySQL native locks also depend on
server and OBProxy capabilities. See the linked evidence in the design document.

Initialization lock waits use `migrate.DefaultLockTimeout`; a configured statement
timeout can impose an earlier bound. The CLI `-lock-timeout` applies to
lock acquisition. Runtime lock waits are cancelable on
driver close and bounded by `StatementTimeout` when configured.

## Account prerequisites

Use a non-administrator account restricted to disposable schemas or databases.
The runner rejects global MySQL grants and Oracle `DBA`/`SYSDBA` roles. Both
modes read tenant identity from `DBA_OB_TENANTS` (MySQL:
`oceanbase.DBA_OB_TENANTS`) and cluster identity from `GV$OB_PARAMETERS`
(MySQL: `oceanbase.GV$OB_PARAMETERS`); grant `SELECT` on those two views. These
are read-only metadata grants.

MySQL tenants need ordinary object privileges on the disposable databases.
Oracle tenants need `CONNECT`, `RESOURCE`, `CREATE VIEW`, `CREATE PROCEDURE`,
`CREATE SEQUENCE`, `CREATE TRIGGER`, `CREATE SYNONYM`, `CREATE TYPE`, `EXECUTE`
on `DBMS_LOCK`, and `SELECT ANY TABLE` so peer-schema objects are visible in
`ALL_DEPENDENCIES` during Drop safety checks. OceanBase Oracle 4.4.2.2 has no
`REFERENCES ANY TABLE` system privilege; for an incoming cross-schema foreign
key the owning schema grants `SELECT, REFERENCES` on its disposable fixture
table to the peer user. The acceptance runner performs this object-owner grant
without an administrator account.

## SQL and version state

MySQL preserves the entire script as one native multi-statement execution.
Oracle frames ordinary SQL and PL/SQL blocks; use standalone `/` lines between
procedural units. String literals, alternative Oracle quotes, quoted identifiers
and comments keep embedded semicolons opaque. MySQL preflight observes
`NO_BACKSLASH_ESCAPES` and `ANSI_QUOTES`.

SQL is executed in its original dialect. Preflight rejects visible session and
transaction commands, top-level `SET` statements, client commands such as
`DELIMITER` and `SOURCE`, executable comments, inline Oracle WITH routines, and
malformed literals/comments. Inside procedure, function, trigger and anonymous
block bodies only transaction control (`COMMIT`, `ROLLBACK`, `SAVEPOINT`, MySQL
`START`/`XA`) and MySQL `SET` of session/system variables (`@@`, `SESSION`,
`GLOBAL`, `NAMES`, `AUTOCOMMIT`, `SQL_MODE`, ...) are rejected; local-variable
`SET`, loops and `EXIT` are allowed. MySQL routine bodies are delimited by
`BEGIN`/`CASE` ... `END` nesting without `DELIMITER`.
Do not embed schema/identity changes, transaction control or lock operations in
procedures called by migrations. Preflight is not an SQL sandbox and does not
interpret dynamic SQL or routine side effects. The driver checks schema and
autocommit before/after `Run` and before writing state, and discards changed
sessions. Fully qualified application DDL remains the script author's responsibility.

The actual Oracle schema and version table use Oracle identifier rules; the
MySQL table respects the server's `lower_case_table_names` behavior. New state
tables use `BIGINT`/`TINYINT` (MySQL, InnoDB) or `NUMBER(19)`/`NUMBER(1)` (Oracle).
An existing state table is accepted only as a permanent base table. Oracle
rejects temporary history through `TEMPORARY`/`DURATION`. OceanBase MySQL hides
session-temporary tables from `information_schema` and allows creating a
permanent table with the same name, so initialization checks `SHOW CREATE TABLE`
and rejects a session-temporary table that would shadow migration state.
Existing tables must have exactly two non-null integral `version` and `dirty`
columns with scale 0. `version` needs full signed 64-bit capacity — `BIGINT`,
or `NUMBER`/`DECIMAL` with at least 19 digits of precision — so normal timestamp
versions fit; `dirty` accepts narrow integer types. OceanBase reports signed
`BIGINT` precision as 20 (some MySQL servers use 19); validation accepts signed
`BIGINT` with precision at least 19 and uses `COLUMN_TYPE` to reject `UNSIGNED`,
which cannot store `NilVersion`.
Existing state is not rebuilt, replayed or automatically cleared.
Empty history returns upstream `NilVersion`; multiple rows, versions below `-1`
and dirty values outside `0/1` fail.

`SetVersion` uses transactional `DELETE`/`INSERT` and handles dirty `-1`.
Rollback errors, uncertain commits, transport failures and operation timeouts
invalidate the reserved session; it is never transparently replaced to continue
a migration. Ordinary SQL errors preserve the live session and upstream dirty
recovery behavior. Errors use upstream `database.Error`; inspect `OrigErr` for
native error code and SQLSTATE (upstream's type has no `Unwrap` method).
DDL can commit before a later statement fails. Inspect the actual schema and
history before using upstream `Force` to recover.

## Observed server compatibility

On OceanBase 4.4.2.2 (2026-12-16):

- Oracle `NCLOB` columns fail with OBE-00902 invalid datatype; CLOB, RAW and
  BLOB cases are covered and NCLOB remains an explicit skipped entry.
- Oracle `ALL_OBJECTS` exposes a `DATABASE` self row and `generated='Y'`
  identity sequences (`ISEQ$$_...`); inventory and Drop ignore these schema
  artifacts.
- Oracle `ALL_DEPENDENCIES` is filtered by dictionary visibility. With
  `SELECT ANY TABLE`, a schema owner can see peer views; incoming foreign keys
  are checked directly from `ALL_CONSTRAINTS` `R_OWNER` without a self-join to
  stay well inside OceanBase's default 10 second query timeout.
- Oracle `TO_CHAR` with an `NLS_NUMERIC_CHARACTERS` third argument returns
  OBE-12702; acceptance format models omit that argument.
- Oracle precision/scale narrowing `ALTER` is refused with OBE-00600 `-4007`
  (`Decrease precision or scale not supported`); no data is truncated.

## Drop scope

`Drop` removes supported objects in the originally selected schema/database;
it does not drop the user, database or tenant. It preflights visible external
dependencies, object kinds and Oracle dependency order before any destructive SQL.
Only local foreign keys are removed. Catalog errors are returned rather than
treated as empty results. No forced cascade or foreign-key-check disabling is used.

Supported object kinds are tables, views, procedures, functions and triggers,
plus Oracle sequences, synonyms, packages and types. Oracle materialized views,
MySQL events and other unsupported catalog objects cause a preflight error;
remove them explicitly first. Table-owned indexes and corresponding Oracle
package/type bodies are handled by their owning object's DDL. External-dependency
detection is limited by dictionary visibility; MySQL checks visible foreign keys
and view references, not arbitrary routine-body SQL. Oracle checks visible
`ALL_CONSTRAINTS` foreign keys and `ALL_DEPENDENCIES` view/routine dependencies.

## Validation boundary

Default tests use sqlmock and pure framing/configuration tests. They do not
establish native wire compatibility or real OceanBase behavior. The standalone
`cmd/migrate-test` runner was executed on 2026-12-17 against OceanBase 4.4.2.2
in one MySQL tenant and one Oracle tenant with disposable, non-administrator
schemas. Both modes had zero fail/blocked cases and clean cleanup: MySQL 293
pass, 11 skipped and 1 `not_applicable`; Oracle 229 pass and 14 skipped. The
process exits 1 and reports `complete=false` because skipped capabilities
remain. Opt-in integration tests
(`TestIntegrationMySQL`, `TestIntegrationOracle`) cover upstream conformance,
lock contention, dirty recovery, timeout discard, history reopen and Drop. They
run only when `MIGRATE_PLUS_OCEANBASE_MYSQL_TEST_URL` or
`MIGRATE_PLUS_OCEANBASE_ORACLE_TEST_URL` names a disposable schema and destroy its
objects. On the same 4.4.2.2 server with `go-oceanbase v0.4.2`,
`TestIntegrationMySQL` and `TestIntegrationOracle` also passed on 2026-12-17. Oracle
fixtures use `NUMBER(19)` because `BIGINT` is not a valid Oracle-mode datatype.
Never run destructive tests against production `GOIMAGE`.
