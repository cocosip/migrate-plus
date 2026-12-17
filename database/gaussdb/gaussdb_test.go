package gaussdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang-migrate/migrate/v4/database"
)

const testSchema = "app"

const (
	testColumnName    = "name"
	testColumnVersion = "version"
)

var relationColumns = []string{"relkind", "relpersistence"}

func mockDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	return db, mock
}

func idleStatus(*sql.Conn) (byte, error) { return 'I', nil }

func expectLock(mock sqlmock.Sqlmock, acquired bool) {
	mock.ExpectQuery(`SELECT pg_catalog.pg_try_advisory_lock`).WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(acquired))
}

func expectUnlock(mock sqlmock.Sqlmock, released bool) {
	mock.ExpectQuery(`SELECT pg_catalog.pg_advisory_unlock`).WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"unlocked"}).AddRow(released))
}

func metadataRows(product, mode, schema string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"product", "database", "schema", "mode", "identifier_length", "standard_strings", "read_only", "client_encoding"}).
		AddRow(product, "appdb", schema, mode, 63, "on", settingOff, "UTF8")
}

func expectMetadata(mock sqlmock.Sqlmock, mode string, coordinators int) {
	mock.ExpectQuery(`SELECT pg_catalog.version\(\), pg_catalog.current_database\(\), pg_catalog.current_schema\(\)`).
		WillReturnRows(metadataRows("GaussDB Kernel V500R002C00", mode, testSchema))
	mock.ExpectQuery(`SELECT oid::bigint FROM pg_catalog.pg_namespace`).WithArgs(testSchema).
		WillReturnRows(sqlmock.NewRows([]string{"oid"}).AddRow(42))
	mock.ExpectQuery(`SELECT count\(\*\) FROM pg_catalog.pg_class`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(`SELECT count\(\*\) FROM pg_catalog.pgxc_node`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(coordinators))
}

func versionRows() *sqlmock.Rows { return sqlmock.NewRows([]string{testColumnVersion, "dirty"}) }

func expectScriptSettings(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta(scriptSettingsSQL)).
		WillReturnRows(scriptSettingsRows("A", "on", "UTF8"))
}

func scriptSettingsRows(mode, standard, encoding string) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"mode", "standard", "encoding"}).AddRow(mode, standard, encoding)
}

func expectRun(mock sqlmock.Sqlmock, pattern string) *sqlmock.ExpectedExec {
	expectScriptSettings(mock)
	return mock.ExpectExec(pattern)
}

func stateColumns() *sqlmock.Rows {
	return sqlmock.NewRows([]string{testColumnName, "type", "not_null", "identity", "generated", "primary"}).
		AddRow(testColumnVersion, 20, true, "0", "\x00", true).AddRow("dirty", 21, true, "0", "\x00", false)
}

func expectVersionTable(mock sqlmock.Sqlmock, exists bool) {
	expectLock(mock, true)
	relation := sqlmock.NewRows(relationColumns)
	if exists {
		relation.AddRow("r", "p")
	}
	mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").WillReturnRows(relation)
	if !exists {
		mock.ExpectExec(`CREATE TABLE "app"\."schema_migrations"`).WillReturnResult(sqlmock.NewResult(0, 0))
	}
	mock.ExpectQuery(`SELECT a.attname, a.atttypid::bigint`).WithArgs(int64(42), "schema_migrations").WillReturnRows(stateColumns())
	mock.ExpectQuery(`SELECT "version", "dirty" FROM "app"\."schema_migrations"`).WillReturnRows(versionRows())
	expectUnlock(mock, true)
}

func initializedDriver(t *testing.T) (*GaussDB, sqlmock.Sqlmock) {
	t.Helper()
	db, mock := mockDB(t)
	expectMetadata(mock, "A", 0)
	expectVersionTable(mock, true)
	d, err := withInstance(db, nil, idleStatus)
	if err != nil {
		t.Fatal(err)
	}
	g := d.(*GaussDB)
	t.Cleanup(func() {
		if db.Stats().OpenConnections > 0 {
			mock.ExpectClose()
		}
		if err := g.Close(); err != nil {
			t.Error(err)
		}
	})
	return g, mock
}

func TestInitializationCreatesStateUnderLock(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "PG", 0)
	expectVersionTable(mock, false)
	d, err := withInstance(db, nil, idleStatus)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectClose()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInitializationRejectsDistributedSessions(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "A", 2)
	mock.ExpectClose()
	if _, err := withInstance(db, nil, idleStatus); err == nil || !strings.Contains(err.Error(), "distributed") {
		t.Fatalf("distributed initialization = %v", err)
	}
}

func TestInitializationRejectsUnknownProductModeAndSystemSchema(t *testing.T) {
	for _, tc := range []struct{ product, mode, schema string }{
		{"PostgreSQL 16", "PG", testSchema},
		{"GaussDB Kernel V500R002C00", "B", testSchema},
		{"GaussDB Kernel V500R002C00", "A", "pg_catalog"},
	} {
		t.Run(tc.product+tc.mode+tc.schema, func(t *testing.T) {
			db, mock := mockDB(t)
			mock.ExpectQuery(`SELECT pg_catalog.version`).WillReturnRows(metadataRows(tc.product, tc.mode, tc.schema))
			mock.ExpectClose()
			if _, err := withInstance(db, nil, idleStatus); err == nil || !strings.HasPrefix(err.Error(), "gaussdb:") {
				t.Fatalf("unsafe initialization = %v", err)
			}
		})
	}
}

func TestInitializationRejectsUnloggedVersionTable(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "A", 0)
	expectLock(mock, true)
	mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").
		WillReturnRows(sqlmock.NewRows(relationColumns).AddRow("r", "u"))
	expectUnlock(mock, true)
	mock.ExpectClose()
	if _, err := withInstance(db, nil, idleStatus); err == nil || !strings.Contains(err.Error(), "permanent") {
		t.Fatalf("accepted unlogged migration table: %v", err)
	}
}

func TestInitializationRejectsAdditionalStateColumn(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "A", 0)
	expectLock(mock, true)
	mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").
		WillReturnRows(sqlmock.NewRows(relationColumns).AddRow("r", "p"))
	mock.ExpectQuery(`SELECT a.attname, a.atttypid::bigint`).WithArgs(int64(42), "schema_migrations").
		WillReturnRows(stateColumns().AddRow("note", 25, true, "0", "\x00", false))
	expectUnlock(mock, true)
	mock.ExpectClose()
	if _, err := withInstance(db, nil, idleStatus); err == nil || !strings.Contains(err.Error(), "additional migration state column") {
		t.Fatalf("accepted additional migration state column: %v", err)
	}
}

func TestInitializationRejectsIdentityAndGeneratedStateColumns(t *testing.T) {
	for _, tc := range []struct {
		name, column, identity, generated string
	}{
		{"identity always version", testColumnVersion, "a", ""},
		{"identity by default version", testColumnVersion, "d", ""},
		{"identity on null version", testColumnVersion, "n", ""},
		{"generated dirty", "dirty", "", "s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := mockDB(t)
			expectMetadata(mock, "PG", 0)
			expectLock(mock, true)
			mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").
				WillReturnRows(sqlmock.NewRows(relationColumns).AddRow("r", "p"))
			rows := sqlmock.NewRows([]string{testColumnName, "type", "not_null", "identity", "generated", "primary"})
			if tc.column == testColumnVersion {
				rows.AddRow(testColumnVersion, 20, true, tc.identity, tc.generated, true).AddRow("dirty", 21, true, "0", "\x00", false)
			} else {
				rows.AddRow(testColumnVersion, 20, true, "0", "\x00", true).AddRow("dirty", 21, true, tc.identity, tc.generated, false)
			}
			mock.ExpectQuery(`SELECT a.attname, a.atttypid::bigint`).WithArgs(int64(42), "schema_migrations").WillReturnRows(rows)
			expectUnlock(mock, true)
			mock.ExpectClose()
			if _, err := withInstance(db, nil, idleStatus); err == nil || !strings.Contains(err.Error(), "state requires") {
				t.Fatalf("accepted identity/generated state column: %v", err)
			}
		})
	}
}

func TestInitializationFailureKeepsCallerPool(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "A", 0)
	expectLock(mock, true)
	mock.ExpectQuery(`SELECT c.relkind`).WillReturnError(errors.New("catalog denied"))
	expectUnlock(mock, true)
	mock.ExpectClose()
	if _, err := withInstance(db, nil, idleStatus); err == nil {
		t.Fatal("ignored catalog failure")
	}
	if err := db.Ping(); err != nil && strings.Contains(err.Error(), "database is closed") {
		t.Fatalf("caller pool closed: %v", err)
	}
}

func TestWithInstanceRejectsNilInvalidConfigAndWrongAdapter(t *testing.T) {
	if _, err := WithInstance(nil, nil); err == nil {
		t.Fatal("accepted nil pool")
	}
	db, mock := mockDB(t)
	if _, err := WithInstance(db, &Config{MigrationsTable: "bad.name"}); err == nil {
		t.Fatal("accepted invalid configuration")
	}
	mock.ExpectClose()
	if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), "adapter") {
		t.Fatalf("wrong native adapter = %v", err)
	}
}

func TestLockRetriesAndFailedReleasePreservesState(t *testing.T) {
	g, mock := initializedDriver(t)
	expectLock(mock, false)
	expectLock(mock, true)
	if err := g.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := g.Lock(); !errors.Is(err, database.ErrLocked) {
		t.Fatalf("repeated lock = %v", err)
	}
	expectUnlock(mock, false)
	if err := g.Unlock(); err == nil || !g.isLocked.Load() {
		t.Fatalf("failed unlock lost state: %v", err)
	}
	expectUnlock(mock, true)
	if err := g.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := g.Unlock(); !errors.Is(err, database.ErrNotLocked) {
		t.Fatalf("repeated unlock = %v", err)
	}
}

func TestVersionStatePreservesNilDirtyAndRejectsCorruption(t *testing.T) {
	g, mock := initializedDriver(t)
	for _, tc := range []struct {
		version int
		dirty   bool
	}{{7, true}, {7, false}, {-1, true}, {-1, false}} {
		mock.ExpectBegin()
		mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
		if tc.version >= 0 || tc.dirty {
			value := 0
			if tc.dirty {
				value = 1
			}
			mock.ExpectExec(`INSERT INTO`).WithArgs(tc.version, value).WillReturnResult(sqlmock.NewResult(0, 1))
		}
		mock.ExpectCommit()
		if err := g.SetVersion(tc.version, tc.dirty); err != nil {
			t.Fatal(err)
		}
	}
	for _, rows := range []*sqlmock.Rows{
		versionRows().AddRow(1, 2),
		versionRows().AddRow(-2, 0),
		versionRows().AddRow(1, 0).AddRow(2, 0),
	} {
		mock.ExpectQuery(`SELECT "version", "dirty"`).WillReturnRows(rows)
		if _, _, err := g.Version(); err == nil {
			t.Fatal("accepted corrupt migration history")
		}
	}
	mock.ExpectQuery(`SELECT "version", "dirty"`).WillReturnRows(versionRows())
	if version, dirty, err := g.Version(); err != nil || version != -1 || dirty {
		t.Fatalf("empty version = %d %v %v", version, dirty, err)
	}
	if err := g.SetVersion(-2, false); err == nil {
		t.Fatal("accepted invalid version")
	}
}

func TestVersionTransactionRollbackAndUncertainCommit(t *testing.T) {
	g, mock := initializedDriver(t)
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO`).WillReturnError(errors.New("insert failed"))
	mock.ExpectRollback()
	if err := g.SetVersion(1, true); err == nil || g.broken.Load() {
		t.Fatalf("rollback = %v, broken=%v", err, g.broken.Load())
	}
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit().WillReturnError(errors.New("commit uncertain"))
	mock.ExpectClose()
	if err := g.SetVersion(-1, false); err == nil || !g.broken.Load() {
		t.Fatalf("uncertain commit = %v", err)
	}
	if err := g.Run(strings.NewReader("SELECT 1;")); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("reused uncertain session: %v", err)
	}
}

func TestRunUsesWholeScriptAndCleansUnfinishedTransactions(t *testing.T) {
	g, mock := initializedDriver(t)
	script := "CREATE TABLE t(id int); INSERT INTO t VALUES (1);"
	expectRun(mock, regexp.QuoteMeta(script)).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := g.Run(strings.NewReader(script)); err != nil {
		t.Fatal(err)
	}
	status := byte('I')
	g.sessionStatus = func(*sql.Conn) (byte, error) { return status, nil }
	expectRun(mock, `BEGIN; SELECT 1;`).WillReturnResult(sqlmock.NewResult(0, 0))
	// The callback observes the state after execution without replacing the SQL path.
	reads := 0
	g.sessionStatus = func(*sql.Conn) (byte, error) {
		reads++
		if reads == 2 {
			return 'T', nil
		}
		return status, nil
	}
	mock.ExpectExec(`ROLLBACK`).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := g.Run(strings.NewReader("BEGIN; SELECT 1;")); err == nil || !strings.Contains(err.Error(), "transaction") {
		t.Fatalf("unfinished transaction = %v", err)
	}
	g.sessionStatus = idleStatus
	expectScriptSettings(mock)
	if err := g.Run(strings.NewReader("SELECT 1; COPY t FROM STDIN;")); err == nil {
		t.Fatal("accepted COPY protocol")
	}
	if err := g.Run(io.MultiReader(strings.NewReader("SELECT 1;"), failingReader{})); err == nil {
		t.Fatal("ignored reader failure")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("reader failed") }

func TestLostSessionAndTimeoutCannotContinue(t *testing.T) {
	for _, failure := range []error{driver.ErrBadConn, context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			g, mock := initializedDriver(t)
			expectRun(mock, `SELECT 1`).WillReturnError(failure)
			mock.ExpectClose()
			if err := g.Run(strings.NewReader("SELECT 1")); err == nil || !g.broken.Load() {
				t.Fatalf("lost session = %v", err)
			}
			if _, _, err := g.Version(); !errors.Is(err, sql.ErrConnDone) {
				t.Fatalf("reconnected after lock loss: %v", err)
			}
		})
	}
}

func TestRunTimeoutBoundsWholeFile(t *testing.T) {
	g, mock := initializedDriver(t)
	g.config.StatementTimeout = time.Millisecond
	expectRun(mock, `SELECT 1; SELECT 2;`).WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectClose()
	if err := g.Run(strings.NewReader("SELECT 1; SELECT 2;")); err == nil || !g.broken.Load() {
		t.Fatalf("ignored whole-file timeout: %v", err)
	}
}

func TestRunDiscardsSessionIfRollbackDoesNotRestoreIdle(t *testing.T) {
	g, mock := initializedDriver(t)
	reads := 0
	g.sessionStatus = func(*sql.Conn) (byte, error) {
		reads++
		if reads == 1 {
			return 'I', nil
		}
		return 'T', nil
	}
	expectRun(mock, `BEGIN`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`ROLLBACK`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectClose()
	if err := g.Run(strings.NewReader("BEGIN")); err == nil || !g.broken.Load() {
		t.Fatalf("unrestored transaction = %v, broken=%v", err, g.broken.Load())
	}
}

func TestVersionEOFDiscardsSession(t *testing.T) {
	for _, failure := range []error{io.EOF, io.ErrUnexpectedEOF} {
		t.Run(failure.Error(), func(t *testing.T) {
			g, mock := initializedDriver(t)
			mock.ExpectQuery(`SELECT "version", "dirty"`).WillReturnError(failure)
			mock.ExpectClose()
			_, _, err := g.Version()
			var dbErr *database.Error
			if !errors.As(err, &dbErr) || !errors.Is(dbErr.OrigErr, failure) || !g.broken.Load() {
				t.Fatalf("EOF = %v, broken=%v", err, g.broken.Load())
			}
		})
	}
}

func TestRunRefreshesEffectiveStringSettingsBeforeCOPYGuard(t *testing.T) {
	g, mock := initializedDriver(t)
	g.caps.standardStrings = false
	mock.ExpectQuery(`SELECT pg_catalog.current_setting\('sql_compatibility'\)`).
		WillReturnRows(scriptSettingsRows("PG", "on", "UTF8"))
	if err := g.Run(strings.NewReader("SELECT '\\'; COPY t FROM STDIN; --';")); err == nil || !strings.HasPrefix(err.Error(), "gaussdb:") {
		t.Fatalf("COPY after settings change was not rejected: %v", err)
	}
}

func TestRunRejectsNonUTF8ClientEncoding(t *testing.T) {
	g, mock := initializedDriver(t)
	mock.ExpectQuery(`SELECT pg_catalog.current_setting\('sql_compatibility'\)`).
		WillReturnRows(scriptSettingsRows("PG", settingOff, "GBK"))
	if err := g.Run(strings.NewReader("SELECT 1")); err == nil || !strings.Contains(err.Error(), "UTF8") {
		t.Fatalf("non-UTF8 session = %v", err)
	}
}

func TestVersionTransactionTimeoutDiscardsSession(t *testing.T) {
	g, mock := initializedDriver(t)
	g.config.StatementTimeout = 10 * time.Millisecond
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	mock.ExpectClose()
	if err := g.SetVersion(-1, false); err == nil {
		t.Fatal("transaction timeout was ignored")
	}
	if err := g.Run(strings.NewReader("SELECT 1;")); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("reused a timed out transaction session: %v", err)
	}
}
