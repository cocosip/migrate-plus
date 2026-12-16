package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	kb "github.com/cocosip/go-kingbase"
	"github.com/golang-migrate/migrate/v4/database"
)

const testSchema = "app"

const testProduct = "KingbaseES V009R001C010"

const permanentStateError = "permanent ordinary table"

var relationColumns = []string{"relkind", "relpersistence"}

var metadataColumns = []string{"product", "database", "schema", "mode", "identifier_length", "standard_strings", "read_only", "client_encoding"}

var scriptSettingsColumns = []string{"mode", "standard", "encoding"}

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

func expectLock(mock sqlmock.Sqlmock, acquired bool) {
	mock.ExpectQuery(`SELECT pg_catalog.pg_try_advisory_lock`).WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"locked"}).AddRow(acquired))
}

func expectUnlock(mock sqlmock.Sqlmock, released bool) {
	mock.ExpectQuery(`SELECT pg_catalog.pg_advisory_unlock`).WithArgs(sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"unlocked"}).AddRow(released))
}

func metadataRows(product, mode, schema string) *sqlmock.Rows {
	return sqlmock.NewRows(metadataColumns).
		AddRow(product, "appdb", schema, mode, 63, "on", settingOff, "UTF8")
}

func expectMetadata(mock sqlmock.Sqlmock, mode string) {
	mock.ExpectQuery(regexp.QuoteMeta(sessionSettingsSQL)).
		WillReturnRows(metadataRows(testProduct, mode, testSchema))
	mock.ExpectQuery(`SELECT oid::bigint FROM pg_catalog.pg_namespace`).WithArgs(testSchema).
		WillReturnRows(sqlmock.NewRows([]string{"oid"}).AddRow(42))
}

func versionRows() *sqlmock.Rows { return sqlmock.NewRows([]string{"version", "dirty"}) }

func expectScriptSettings(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta(scriptSettingsSQL)).
		WillReturnRows(sqlmock.NewRows(scriptSettingsColumns).AddRow(modePG, "on", "UTF8"))
}

func expectRun(mock sqlmock.Sqlmock, pattern string) *sqlmock.ExpectedExec {
	expectScriptSettings(mock)
	return mock.ExpectExec(pattern)
}

func expectRollback(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`ROLLBACK`).WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectIdleProbe(mock sqlmock.Sqlmock) {
	mock.ExpectExec(regexp.QuoteMeta(transactionProbeSQL)).
		WillReturnError(&kb.Error{Severity: "ERROR", Code: "25P01", Message: "SAVEPOINT can only be used in transaction blocks"})
}

func stateColumns() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"name", "type", "not_null", "primary"}).
		AddRow("version", 20, true, true).AddRow("dirty", 21, true, false)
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

func initializedDriver(t *testing.T) (*Kingbase, sqlmock.Sqlmock) {
	t.Helper()
	db, mock := mockDB(t)
	expectMetadata(mock, modePG)
	expectVersionTable(mock, true)
	opened, err := WithInstance(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := opened.(*Kingbase)
	t.Cleanup(func() {
		if db.Stats().OpenConnections > 0 {
			mock.ExpectClose()
		}
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, mock
}

func mockDriver(t *testing.T) (*Kingbase, sqlmock.Sqlmock) {
	t.Helper()
	db, mock := mockDB(t)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lockCtx, cancel := context.WithCancel(context.Background())
	d := &Kingbase{
		db: db, conn: conn, config: Config{MigrationsTable: "schema_migrations"}, schema: testSchema,
		caps: capabilities{mode: modePG, standardStrings: true}, lockID: 42, lockCtx: lockCtx, stopLock: cancel,
	}
	t.Cleanup(func() {
		if db.Stats().OpenConnections > 0 {
			mock.ExpectClose()
		}
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, mock
}

func TestInitializationCreatesStateUnderLock(t *testing.T) {
	for _, mode := range []string{modePG, modeOracle, modeMySQL, modeSQLServer} {
		t.Run(mode, func(t *testing.T) {
			db, mock := mockDB(t)
			expectMetadata(mock, mode)
			expectVersionTable(mock, false)
			opened, err := WithInstance(db, nil)
			if err != nil {
				t.Fatal(err)
			}
			d := opened.(*Kingbase)
			if d.caps.mode != mode {
				t.Fatalf("mode = %q, want %q", d.caps.mode, mode)
			}
			mock.ExpectClose()
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInitializationRejectsUnknownProductModeAndSystemSchema(t *testing.T) {
	for _, tc := range []struct{ product, mode, schema, want string }{
		{"PostgreSQL 16", modePG, testSchema, "PostgreSQL servers need the upstream postgres driver"},
		{testProduct, "oracle2", testSchema, "unsupported database_mode"},
		{testProduct, modePG, "pg_catalog", "system schema"},
		{testProduct, modePG, "sys_catalog", "system schema"},
		{testProduct, modePG, "", "cannot identify the connected database and schema"},
	} {
		t.Run(tc.want+"/"+tc.schema, func(t *testing.T) {
			db, mock := mockDB(t)
			mock.ExpectQuery(regexp.QuoteMeta(sessionSettingsSQL)).
				WillReturnRows(metadataRows(tc.product, tc.mode, tc.schema))
			mock.ExpectClose()
			if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("initialization error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestInitializationRejectsReadOnlyAndIdentifierOverflow(t *testing.T) {
	db, mock := mockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(sessionSettingsSQL)).
		WillReturnRows(sqlmock.NewRows(metadataColumns).
			AddRow(testProduct, "appdb", testSchema, modePG, 63, "on", "on", "UTF8"))
	mock.ExpectClose()
	if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), "writable session") {
		t.Fatalf("read-only initialization = %v", err)
	}

	db, mock = mockDB(t)
	mock.ExpectQuery(regexp.QuoteMeta(sessionSettingsSQL)).
		WillReturnRows(sqlmock.NewRows(metadataColumns).
			AddRow(testProduct, "appdb", testSchema, modePG, 8, "on", settingOff, "UTF8"))
	mock.ExpectClose()
	if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), "identifier limit") {
		t.Fatalf("identifier limit initialization = %v", err)
	}
}

func TestInitializationRejectsAdditionalStateColumn(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, modePG)
	expectLock(mock, true)
	mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").
		WillReturnRows(sqlmock.NewRows(relationColumns).AddRow("r", "p"))
	mock.ExpectQuery(`SELECT a.attname, a.atttypid::bigint`).WithArgs(int64(42), "schema_migrations").
		WillReturnRows(stateColumns().AddRow("note", 25, true, false))
	expectUnlock(mock, true)
	mock.ExpectClose()
	if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), "additional migration state column") {
		t.Fatalf("accepted additional migration state column: %v", err)
	}
}

func TestInitializationRejectsNonPermanentState(t *testing.T) {
	for _, tc := range []struct{ kind, persistence, want string }{
		{"r", "u", permanentStateError},
		{"r", "t", permanentStateError},
		{"v", "p", permanentStateError},
		{"", "", ""},
	} {
		t.Run(tc.kind+tc.persistence, func(t *testing.T) {
			db, mock := mockDB(t)
			expectMetadata(mock, modePG)
			expectLock(mock, true)
			rows := sqlmock.NewRows(relationColumns)
			if tc.kind != "" {
				rows.AddRow(tc.kind, tc.persistence)
			}
			mock.ExpectQuery(`SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class`).WithArgs(int64(42), "schema_migrations").WillReturnRows(rows)
			if tc.want == "" {
				mock.ExpectExec(`CREATE TABLE`).WillReturnResult(sqlmock.NewResult(0, 0))
				mock.ExpectQuery(`SELECT a.attname, a.atttypid::bigint`).WithArgs(int64(42), "schema_migrations").WillReturnRows(stateColumns())
				mock.ExpectQuery(`SELECT "version", "dirty" FROM`).WillReturnRows(versionRows())
				expectUnlock(mock, true)
				opened, err := WithInstance(db, nil)
				if err != nil {
					t.Fatal(err)
				}
				mock.ExpectClose()
				if err := opened.Close(); err != nil {
					t.Fatal(err)
				}
				return
			}
			expectUnlock(mock, true)
			mock.ExpectClose()
			if _, err := WithInstance(db, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("state shape error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLocksAndVersionState(t *testing.T) {
	d, mock := initializedDriver(t)
	expectLock(mock, true)
	if err := d.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := d.Lock(); !errors.Is(err, database.ErrLocked) {
		t.Fatalf("second Lock = %v", err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "app"\."schema_migrations"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO "app"\."schema_migrations" \("version", "dirty"\) VALUES \(\?, \?\)`).
		WithArgs(7, 1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := d.SetVersion(7, true); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(`SELECT "version", "dirty" FROM "app"\."schema_migrations"`).
		WillReturnRows(versionRows().AddRow(7, 1))
	if v, dirty, err := d.Version(); err != nil || v != 7 || !dirty {
		t.Fatalf("state = %d %v %v", v, dirty, err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := d.SetVersion(database.NilVersion, false); err != nil {
		t.Fatal(err)
	}
	expectUnlock(mock, true)
	if err := d.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := d.Unlock(); !errors.Is(err, database.ErrNotLocked) {
		t.Fatalf("unowned Unlock = %v", err)
	}
}

func TestVersionRejectsCorruptAndMultipleRows(t *testing.T) {
	for _, rows := range []*sqlmock.Rows{
		versionRows().AddRow(7, 2),
		versionRows().AddRow(-2, 0),
		versionRows().AddRow(7, 0).AddRow(8, 0),
	} {
		d, mock := mockDriver(t)
		mock.ExpectQuery(`SELECT "version", "dirty" FROM`).WillReturnRows(rows)
		if _, _, err := d.Version(); err == nil || !strings.Contains(err.Error(), "corrupt or multiple migration state rows") {
			t.Fatalf("corrupt state = %v", err)
		}
	}
}

func TestSetVersionRejectsBelowNilVersion(t *testing.T) {
	d, _ := mockDriver(t)
	if err := d.SetVersion(-2, false); err == nil || !strings.Contains(err.Error(), "version must be at least -1") {
		t.Fatalf("SetVersion(-2) = %v", err)
	}
}

func TestRunRejectsOpenTransactionAndRollsBack(t *testing.T) {
	d, mock := initializedDriver(t)
	script := "BEGIN; INSERT INTO t VALUES(1);"
	expectRun(mock, regexp.QuoteMeta(script)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(transactionProbeSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	expectRollback(mock)
	if err := d.Run(strings.NewReader(script)); err == nil || !strings.Contains(err.Error(), "open transaction") {
		t.Fatalf("open transaction = %v", err)
	}
}

func TestRunAcceptsCommittedTransactionsAndComments(t *testing.T) {
	d, mock := initializedDriver(t)
	script := "BEGIN; SELECT 1; COMMIT;"
	expectRun(mock, regexp.QuoteMeta(script)).WillReturnResult(sqlmock.NewResult(0, 0))
	expectIdleProbe(mock)
	if err := d.Run(strings.NewReader(script)); err != nil {
		t.Fatal(err)
	}
}

func TestRunRejectsUnsupportedFormsBeforeExecution(t *testing.T) {
	for _, script := range []string{"COPY t FROM STDIN;", "SELECT 1; DELIMITER //", "SELECT 'unterminated", "/* unterminated"} {
		t.Run(script, func(t *testing.T) {
			d, mock := initializedDriver(t)
			expectScriptSettings(mock)
			if err := d.Run(strings.NewReader(script)); err == nil || !strings.HasPrefix(err.Error(), "kingbase:") {
				t.Fatalf("preflight = %v", err)
			}
		})
	}
}

func TestRunCleansFailedScriptAndKeepsSessionUsable(t *testing.T) {
	d, mock := initializedDriver(t)
	expectRun(mock, `SELECT 1`).WillReturnError(errors.New("syntax error"))
	expectRollback(mock)
	if err := d.Run(strings.NewReader("SELECT 1")); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("failed script = %v", err)
	}
	if d.broken.Load() {
		t.Fatal("ordinary server error discarded the session")
	}
	expectRun(mock, `SELECT 2`).WillReturnResult(sqlmock.NewResult(0, 0))
	expectIdleProbe(mock)
	if err := d.Run(strings.NewReader("SELECT 2")); err != nil {
		t.Fatal(err)
	}
}

func TestRunRejectsUncertainTransactionProbe(t *testing.T) {
	for _, failure := range []error{errors.New("probe denied"), context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			d, mock := initializedDriver(t)
			expectRun(mock, `SELECT 1`).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(regexp.QuoteMeta(transactionProbeSQL)).WillReturnError(failure)
			fatal := errors.Is(failure, context.DeadlineExceeded)
			if fatal {
				mock.ExpectClose()
			} else {
				expectRollback(mock)
			}
			if err := d.Run(strings.NewReader("SELECT 1")); err == nil || !strings.Contains(err.Error(), failure.Error()) || d.broken.Load() != fatal {
				t.Fatalf("transaction probe = %v, broken=%v", err, d.broken.Load())
			}
		})
	}
}

func TestOperationErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		fatal bool
	}{
		{"ordinary", &kb.Error{Severity: "ERROR", Code: "42P01", Message: "missing"}, false},
		{"connection SQLSTATE", &kb.Error{Severity: "FATAL", Code: "08006", Message: "lost"}, true},
		{"fatal severity", &kb.Error{Severity: "FATAL", Code: "57P01", Message: "shutdown"}, true},
		{"uncertain", &kb.UncertainError{Err: errors.New("send failed")}, true},
		{"network", &net.OpError{Op: "read", Err: errors.New("reset")}, true},
		{"EOF", io.EOF, true},
		{"deadline", context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, mock := mockDriver(t)
			if tc.fatal {
				mock.ExpectClose()
			}
			err := d.operationError(context.Background(), "SELECT 1", tc.err)
			var dbErr *database.Error
			if !errors.As(err, &dbErr) || !errors.Is(dbErr.OrigErr, tc.err) {
				t.Fatalf("wrapped error = %#v", err)
			}
			if d.broken.Load() != tc.fatal {
				t.Fatalf("broken = %v, want %v", d.broken.Load(), tc.fatal)
			}
		})
	}
}

func TestCloseReleasesHeldLockAndClosesPool(t *testing.T) {
	d, mock := initializedDriver(t)
	expectLock(mock, true)
	if err := d.Lock(); err != nil {
		t.Fatal(err)
	}
	expectUnlock(mock, true)
	mock.ExpectClose()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Run(strings.NewReader("SELECT 1")); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("Run after Close = %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestWithInstanceRejectsInvalidArguments(t *testing.T) {
	if _, err := WithInstance(nil, nil); err == nil || !strings.Contains(err.Error(), "nil database instance") {
		t.Fatalf("nil pool = %v", err)
	}
	db, _ := mockDB(t)
	_, err := WithInstance(db, &Config{StatementTimeout: -time.Second})
	if err == nil || !strings.Contains(err.Error(), "statement timeout cannot be negative") {
		t.Fatalf("negative timeout = %v", err)
	}
}

func TestOpenRejectsInvalidURL(t *testing.T) {
	for _, raw := range []string{"postgres://u:p@localhost/app", "kingbase://u:p@localhost/app#frag"} {
		if _, err := (&Kingbase{}).Open(raw); err == nil || !strings.Contains(err.Error(), "kingbase:") {
			t.Fatalf("Open(%q) = %v", raw, err)
		}
	}
}
