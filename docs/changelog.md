# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v0.4.1] - 2026-12-31

### Changed

- Upgrade `github.com/cocosip/go-kingbase` to v0.4.0,
  `github.com/cocosip/go-oceanbase` to v0.5.1 and
  `github.com/cocosip/go-opengauss` to v0.5.0; refresh `go.sum` and align
  documentation with the updated clients.
- Move the changelog to `docs/changelog.md` and remove the stale migration
  coverage contract document.

### Build

- Recheck dependencies with `go get -t -u` and `go mod tidy`; build, unit tests
  and golangci-lint pass. No new real-server acceptance run was performed for
  this dependency-only release; upstream client validation is recorded in each
  client's changelog.

## [v0.4.0] - 2026-12-23

### Changed

- **Breaking:** Require Go 1.27.0 or newer to build.
- Upgrade `github.com/cocosip/go-kingbase` to v0.3.0,
  `github.com/cocosip/go-oceanbase` to v0.5.0 and
  `github.com/cocosip/go-opengauss` to v0.4.0; refresh `go.sum` and align
  documentation with the new versions.

## [v0.3.1] - 2026-12-17

### Added

- Support all five openGauss compatibility modes (A, B, C, D and PG), including
  per-mode identifier quoting and generated SQL. Unknown modes and unsupported
  SQL remain rejected.

### Changed

- Upgrade `github.com/cocosip/go-opengauss` to v0.3.1,
  `github.com/cocosip/go-kingbase` to v0.2.1 and
  `github.com/cocosip/go-oceanbase` to v0.4.2.
- Emit `U&"..."` identifiers for B-mode openGauss names containing backticks,
  accept positional `$n` parameters in openGauss preflight, and preserve
  Kingbase raw query encoding and alias order while stripping `x-*` options.
- Align documentation with verification results and pinned driver versions.

### Fixed

- Read `dolphin.b_compatibility_mode` and `dolphin.sql_mode` during openGauss
  B-mode preflight; reject hidden `COPY` after escaped double quotes, hash
  comments and A-mode `q` syntax; reject identity and generated columns in
  preexisting migration state tables.
- Rewrite B-mode routine identity arguments as accepted backtick or `U&`
  identifiers, accept positional `$n` parameters in GaussDB SQL preflight, and
  reject identity and generated columns in GaussDB migration state tables.
- Preserve Oracle triggers whose names match nested table storage by
  restricting the `ALL_NESTED_TABLES` name filter to `TABLE` rows.

## [v0.3.0] - 2026-12-16

### Added

- Native KingbaseES driver for Oracle, MySQL, PostgreSQL and SQL Server
  compatibility modes, with connection parsing, advisory locks, version state,
  SQL preflight, catalog-driven Drop, timeout handling, session recovery, CLI
  registration and acceptance fixtures.

### Changed

- Switch openGauss to `github.com/cocosip/go-opengauss` v0.2.0 and adapt DSN
  parsing, connector setup, error classification and protocol tests; handle
  openGauss 7 sequence relkinds, A-mode NULL routine arguments and domain
  teardown.
- Upgrade `github.com/cocosip/go-oceanbase` to v0.4.1, enforce LF line endings
  across platforms, and refresh documentation and third-party notices.

### Fixed

- Detach version `SetVersion` transactions from operation cancellation across
  all six drivers by bounding `BEGIN` with the operation timeout and disarming
  cancellation after `BEGIN`, preventing `database/sql` timeout rollback from
  racing reserved-connection discard.
- Reject unsigned numeric (`BIGINT`, `DECIMAL`, `NUMERIC`) migration version
  columns and session-temporary history in OceanBase MySQL; accept signed
  `BIGINT` precision 19/20 while rejecting unsigned history versions.
- Correct real-server verification across supported modes: ignore OceanBase
  Oracle schema artifacts, simplify external foreign-key checks, grant owner
  privileges for Oracle-family cross-schema fixtures, split KingbaseES SQL
  Server cross-schema view creation into a batch, align OceanBase and Oracle
  fixtures, and clean up peer schemas.
- Tighten OceanBase acceptance syntax error matching to exact OBE syntax codes.

## [v0.2.2] - 2026-11-23

### Changed

- **Breaking:** Upgrade `github.com/cocosip/go-oceanbase` to v0.4.0. The
  OceanBase DSN option `mode` is renamed to `compatibilityMode` (for example
  `compatibilityMode=mysql`, `compatibilityMode=oracle` or
  `compatibilityMode=auto`).

## [v0.2.1] - 2026-11-19

### Changed

- Upgrade `github.com/cocosip/go-oceanbase` to v0.3.1, whose exported API used
  by the driver is unchanged; refresh transitive dependencies and pinned
  version references.

## [v0.2.0] - 2026-11-04

### Changed

- Upgrade `github.com/cocosip/go-oceanbase` to v0.3.0. The additive API
  (`URowID`, `EmulateUnsupportedPstmts`) requires no driver source changes;
  refresh documentation and third-party notices.

## [v0.1.6] - 2026-10-29

### Changed

- Upgrade `github.com/cocosip/go-oceanbase` from v0.1.6 to v0.2.0.

## [v0.1.5] - 2026-10-26

### Changed

- Upgrade `github.com/cocosip/go-oceanbase` from v0.1.5 to v0.1.6.

## [v0.1.4] - 2026-10-26

### Added

- Native openGauss driver with session locking, durable migration state, schema
  cleanup and SQL preflight, including rejection of unfinished transactions and
  `COPY` bypasses.
- OceanBase driver for MySQL and Oracle compatibility tenants, with mode
  auto-detection, session locking, version state, schema cleanup, syntax-aware
  preflight, CLI registration and opt-in integration tests.
- `cmd/migrate-test`, a configurable real-server acceptance runner with
  deterministic fixtures, per-target reports, listing, and path and DSN guards.

### Changed

- Document each database in its own design guide and remove development handoff
  and report documents.
- Require permanent migration state tables with exact columns, validate
  existing migration history, and reject unsigned or undersized version
  columns.
- Move database integration suites behind the `integration` build tag; real
  server runs require `go test -tags integration` and explicit disposable
  schemas.
- Expand CI to cover OS and Go version matrices, `vet`, module and actionlint
  checks, and generate release notes from commits since the previous tag.
- Simplify releases to source-only GitHub Releases and upgrade
  `github.com/cocosip/go-oceanbase` to v0.1.5.

### Fixed

- Reject GaussDB `COPY` statements hidden by escaped-string continuation.
- Refine openGauss transaction cleanup: skip the defensive `ROLLBACK` when the
  `SAVEPOINT` probe confirms an idle session, still roll back after failures or
  uncertain probes, and classify SQLSTATE class 08 errors as fatal.
- Harden Drop and state validation across drivers: reject temporary migration
  state tables, drop standalone and schema triggers where applicable, detect
  incoming foreign keys before destructive DM statements, and align Oracle,
  DM, GaussDB and OceanBase catalog handling.
- Reject DM `START`, `HOST` and `RUN` client commands during preflight.
- Validate DM migration state columns by name, require exact state table
  columns, and reject unsigned `BIGINT` OceanBase version columns.
- Correct Oracle and DM acceptance fixtures, avoid upstream races in stop
  tests, deduplicate manifest listings, detect config/report path aliases,
  preserve wrapped JSON diagnostics and resolve DSNs once per run for redaction.

## [v0.1.3] - 2026-10-16

### Fixed

- Support legacy DM migration state tables with `BIT` version columns.
- Make Oracle statement-timeout checks deterministic.

## [v0.1.2] - 2026-10-16

### Fixed

- Use `SELECT` results and `Scan` on the reserved DM session for native
  migration locks instead of anonymous `OUT`/`IN` blocks, and add native lock
  diagnostics and lifecycle regressions.

## [v0.1.1] - 2026-10-16

### Fixed

- Read the active backslash escape parameter during DM driver initialization.

## [v0.1.0] - 2026-10-16

### Added

- Initial native `golang-migrate` extension and composed CLI, reusing upstream
  migration engine, source drivers and public library contracts.
- Oracle driver with session locking that survives DDL commits, durable
  version state, SQL statement framing, schema cleanup and tests.
- Native DM8 driver with session locking, version state, SQL framing, scoped
  Drop, CLI registration and tests.
- GaussDB driver for native A and PG compatibility modes with initialization
  checks for negotiated mode and coordinator topology.
- CI validation, security checks and tag-based releases.

### Fixed

- Validate CLI versions and lock timeouts before converting them to native
  integer types.
- Discard uncertain Oracle sessions and retry migration locks.
- Validate existing migration history, preflight DM object dependencies,
  preserve external Oracle constraints and bound initialization lock waits.

[Unreleased]: https://github.com/cocosip/migrate-plus/compare/v0.4.1...HEAD
[v0.4.1]: https://github.com/cocosip/migrate-plus/compare/v0.4.0...v0.4.1
[v0.4.0]: https://github.com/cocosip/migrate-plus/compare/v0.3.1...v0.4.0
[v0.3.1]: https://github.com/cocosip/migrate-plus/compare/v0.3.0...v0.3.1
[v0.3.0]: https://github.com/cocosip/migrate-plus/compare/v0.2.2...v0.3.0
[v0.2.2]: https://github.com/cocosip/migrate-plus/compare/v0.2.1...v0.2.2
[v0.2.1]: https://github.com/cocosip/migrate-plus/compare/v0.2.0...v0.2.1
[v0.2.0]: https://github.com/cocosip/migrate-plus/compare/v0.1.6...v0.2.0
[v0.1.6]: https://github.com/cocosip/migrate-plus/compare/v0.1.5...v0.1.6
[v0.1.5]: https://github.com/cocosip/migrate-plus/compare/v0.1.4...v0.1.5
[v0.1.4]: https://github.com/cocosip/migrate-plus/compare/v0.1.3...v0.1.4
[v0.1.3]: https://github.com/cocosip/migrate-plus/compare/v0.1.2...v0.1.3
[v0.1.2]: https://github.com/cocosip/migrate-plus/compare/v0.1.1...v0.1.2
[v0.1.1]: https://github.com/cocosip/migrate-plus/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/cocosip/migrate-plus/releases/tag/v0.1.0
