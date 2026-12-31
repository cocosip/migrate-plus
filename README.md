# migrate-plus

Additional pure-Go database drivers for
[golang-migrate/migrate](https://github.com/golang-migrate/migrate), plus a CLI
that composes those drivers with the upstream migration library.

Applications keep using `github.com/golang-migrate/migrate/v4`. A migrate-plus
driver implements the upstream `database.Driver` and registers with the upstream
registry. The migration engine, sources, file parsing, errors, and public library
API come from golang-migrate; they are not implemented again here.

The project provides both library drivers and a CLI. Applications import driver
packages and keep using the upstream migrate API without depending on the CLI.
Command-line users install `migrate-plus`, which retains upstream commands and
flags and compiles in the selected database drivers. Existing upstream drivers
are reused by import when selected; additional drivers belong to this project.

## Database support

migrate-plus adds six pure-Go database drivers to
`golang-migrate/migrate`: **Oracle, DM, GaussDB, openGauss, OceanBase and
KingbaseES**. The distributed `migrate-plus` CLI imports all six; library builds
include only the driver packages they blank-import, and upstream drivers remain
available from upstream.

| URL scheme | Database and supported modes | Native Go client | Support scope and verification |
|---|---|---|---|
| `oracle` | Oracle Database; user SQL must follow the target server's Oracle dialect | `github.com/sijms/go-ora/v2 v2.9.0` | Supported baseline is Oracle **10.2+** (go-ora's documented baseline). Initialization checks the server version and `COMPATIBLE`, selecting only capabilities that differ between releases (such as 30-byte versus 128-byte migration-table names). Verified on Oracle Database 19c Enterprise Edition 19.0.0.0.0 (2026-12-17); other releases are not individually certified. |
| `dm` | DM8 native, Oracle, MySQL and PostgreSQL compatibility modes (`COMPATIBLE_MODE` 0, 2, 4 and 7); metadata, SQL and locking are DM-native | `gitee.com/chunanyong/dm v1.8.23` | Targets DM8 across builds, not one fixed build. Verified on DM8 DB Version `0x7000d` (build `03134284368-20260318-318144-20149`) in native and Oracle modes; MySQL and PostgreSQL server modes are implemented but not server-verified here. DM7 is outside the DM8 target scope; cluster/failover-wide locking is unverified. |
| `gaussdb` | Huawei GaussDB native A and PG compatibility modes; writable UTF8 sessions without distributed coordinators | `github.com/HuaweiCloudDeveloper/gaussdb-go v1.0.0-rc1` | GaussDB **2.x+** is the client library's documented baseline, not a fixed-release pin. Initialization gates on the negotiated A/PG mode and coordinator topology. No Huawei GaussDB server has been verified in this repository yet. GaussDB(for MySQL), PostgreSQL and openGauss are separate products/drivers. |
| `opengauss` | openGauss A, B, C, D and PG compatibility modes; writable UTF8 sessions without distributed coordinators | `github.com/cocosip/go-opengauss v0.5.0` | Not tied to one openGauss release or build; behavior is selected from the negotiated mode and session settings. Verified on single-node openGauss 7.0.0 (build 2397a86f) with disposable schemas in PG, A, B, C and D modes (2026-12-17; earlier PG/A runs used TLS); other builds and topologies remain unverified; plain PostgreSQL uses the upstream driver. |
| `oceanbase` | OceanBase MySQL and Oracle compatibility tenants, auto-detected | `github.com/cocosip/go-oceanbase v0.5.1` | Not tied to one OceanBase release; tenant mode and capabilities are read from native server metadata. Verified on OceanBase 4.4.2.2 in both MySQL and Oracle tenants (2026-12-17); other builds, OBProxy paths and skipped capabilities remain unverified. |
| `kingbase` | KingbaseES Oracle, MySQL, PG and SQL Server compatibility modes; mode detected from the server's `database_mode` setting | `github.com/cocosip/go-kingbase v0.4.0` | Targets KingbaseES builds exposing these modes over its PostgreSQL-derived protocol; there is no fixed build-number gate. Verified on KingbaseES V009R001C010 (V9R1C10) in all four modes over TLS with disposable schemas (2026-12-17); other builds, multi-host/failover deployments and skipped capabilities remain unverified. |

Release and build numbers in this table are verification evidence, not an
allow-list of supported versions. Unless a driver has an explicit protocol
baseline (Oracle 10.2+ and the GaussDB client's 2.x+ baseline) or a documented
product-generation scope (DM8), initialization accepts compatible servers based
on negotiated modes, session settings and catalog capabilities, and rejects
combinations it cannot handle safely. User migration SQL is executed as written
and is not translated between dialects or versions. See each driver guide for
account prerequisites, SQL restrictions, Drop boundaries and opt-in destructive
tests.

The optional `cmd/migrate-test` acceptance runner covers these drivers and
modes against explicitly disposable schemas. Its reports keep skipped and
`not_applicable` cases visible; skipped capabilities are coverage gaps, not
support claims. See [migration testing](docs/MIGRATION_TESTING.md).

Go 1.27 or newer is required; CI uses Go 1.27.x with `CGO_ENABLED=0`.

```sh
go run ./cmd/migrate-plus -help
go run ./cmd/migrate-plus -version
go run ./cmd/migrate-plus create -ext sql -dir ./migrations -seq init
go run ./cmd/migrate-plus -path ./migrations -database 'oracle://user:password@localhost:1521/service' up
```

`-version` prints the binary build version. The `version` command queries a
configured database's migration version.

`goto V` accepts versions from 0 through the platform's signed integer maximum.
`-lock-timeout N` also bounds the native drivers' initialization lock wait
(default 15 seconds). Library callers can set `migrate.DefaultLockTimeout`
before constructing drivers; a shorter driver statement timeout still applies.

## Library integration

For repeatable real-server regression after driver changes, use the repository's
[configurable migration test program](docs/MIGRATION_TESTING.md). It selects a
database/mode and an explicitly disposable schema from JSON configuration.

Consumers use the upstream library directly:

```go
import (
    "errors"

    "github.com/golang-migrate/migrate/v4"
    _ "github.com/golang-migrate/migrate/v4/source/file"
    _ "github.com/cocosip/migrate-plus/database/oracle"
)

m, err := migrate.New("file://migrations", databaseURL)
if err != nil {
    return err
}
defer m.Close() // Handle both close errors in the calling application.
if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
    return err
}
```

Use upstream `source/iofs.New(fsys, path)` with
`migrate.NewWithSourceInstance` for embedded migration files. Use the database
package's `WithInstance` function and `migrate.NewWithDatabaseInstance`
or `migrate.NewWithInstance` when reusing a database connection.

Existing database and source drivers remain upstream imports. They do not need
to be copied into migrate-plus. A compiled upstream CLI cannot discover an
additional Go driver at runtime; that driver must be included in a CLI build.

Oracle uses a session lock that survives DDL commits. The migration account
requires `EXECUTE ON SYS.DBMS_LOCK` (or `EXECUTE_CATALOG_ROLE` where direct
grants on SYS packages are restricted), `DBMS_UTILITY`, and the privileges/quota
required by its scripts. User SQL is executed as written, without automatic
conversion between Oracle versions. See [Oracle setup, script rules, and tests](database/oracle/README.md).

## Layout

```text
go.mod                 Direct dependencies (upstream migrate, six native clients, sqlmock)
cli/                   Upstream-derived command layer calling upstream migrate
database/oracle/       Native Oracle driver, unit tests, and opt-in integration tests
database/dm/           Native DM8 driver, unit tests, and opt-in integration tests
database/gaussdb/      Native GaussDB driver, unit and opt-in integration tests
database/opengauss/    Native openGauss driver, unit and opt-in integration tests
database/oceanbase/    Native OceanBase driver (MySQL and Oracle tenants), unit and opt-in integration tests
database/kingbase/     Native KingbaseES driver (four compatibility modes), unit and opt-in integration tests
cmd/migrate-plus/      Thin executable entrypoint importing all six drivers
docs/                  Architecture, driver designs, migration testing and changelog
.github/workflows/     CI, CodeQL, and tag-based releases
LICENSE                Project MIT license
THIRD_PARTY_NOTICES.md  Derived CLI attribution and license notice
```

The command layer is available as `github.com/cocosip/migrate-plus/cli` for custom
binaries that blank-import their own drivers and call `cli.Main("build-version")`.
It is derived from upstream `internal/cli`, which Go does not allow external
modules to import. Only the command layer is ported; see
[third-party notices](THIRD_PARTY_NOTICES.md).

## Development

CI runs Go commands directly. There is no Makefile.

```powershell
$env:CGO_ENABLED = '0'
go test ./...
go build ./...
go vet ./...
golangci-lint run ./...
go build -trimpath -ldflags '-X main.Version=dev' -o bin/migrate-plus.exe ./cmd/migrate-plus
.\bin\migrate-plus.exe -version
```

GitHub Actions uses Go 1.27.x to build and test natively on Linux, Windows, and
macOS, verify modules, and compile integration tests without a database.
Lint runs the same
golangci-lint v2.14.0 configuration on Linux, Windows, and macOS, matching the
local installation and including integration test sources.
All CI tests and builds disable cgo. CI runs on master/main pushes and pull
requests targeting those branches. CodeQL analyzes Go on the same branch pushes
and pull requests, plus a weekly schedule. Dependabot checks Go modules
and Actions weekly.
Default tests require no database. Oracle, DM, GaussDB, openGauss, OceanBase and KingbaseES integration tests require an explicitly
configured disposable schema and destroy its supported objects; see the
[driver guide](database/oracle/README.md#integration-tests).

Pushing a `v*` tag runs tests and a native build once on Ubuntu before publishing
a GitHub Release.
Release notes list commits since the previous tag and link to the full comparison.
Releases contain source code and release notes; no standalone CLI binaries are
built or uploaded. Tags containing `-` create prereleases. Applications select a
library version with `go get github.com/cocosip/migrate-plus@<version>`.
Install the CLI from source with:

```sh
go install github.com/cocosip/migrate-plus/cmd/migrate-plus@latest
```

The cumulative release history is in [docs/changelog.md](docs/changelog.md).

Design documentation: [project architecture](docs/DESIGN.md),
[Oracle driver](docs/ORACLE_DESIGN.md), [DM driver](docs/DM_DESIGN.md),
[GaussDB driver](docs/GAUSSDB_DESIGN.md),
[openGauss driver](docs/OPENGAUSS_DESIGN.md),
[OceanBase driver](docs/OCEANBASE_DESIGN.md), and
[KingbaseES driver](docs/KINGBASE_DESIGN.md).
Connection examples and operational instructions are in each driver package's README.

## License

[MIT](LICENSE), copyright 2026 cocosip. Provenance and terms for derived CLI
files and native client dependencies are in [third-party notices](THIRD_PARTY_NOTICES.md).
