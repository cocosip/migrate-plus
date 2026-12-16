package oceanbase

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	ob "github.com/cocosip/go-oceanbase"
	"github.com/golang-migrate/migrate/v4/database"
)

const mysqlBigIntColumn = "BIGINT"

func versionColumnRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{objectNameColumn, "type", "precision", "scale", "nullable", "column_type"})
}

func TestSetVersionRollbackPreservesOriginalError(t *testing.T) {
	d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
	expectSession(mock, d.mode, "APP")
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	cause := errors.New("state insert failed")
	mock.ExpectExec(`INSERT INTO`).WithArgs(7, 0).WillReturnError(cause)
	mock.ExpectRollback()
	var stateErr *database.Error
	if err := d.SetVersion(7, false); !errors.As(err, &stateErr) || !errors.Is(stateErr.OrigErr, cause) {
		t.Fatalf("SetVersion=%v", err)
	}
	if d.broken.Load() {
		t.Fatal("ordinary SQL failure discarded healthy session")
	}
}

func TestUnknownCommitDiscardsPhysicalSession(t *testing.T) {
	d, mock := mockDriver(t, ob.CompatibilityModeOracle)
	expectSession(mock, d.mode, "APP")
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO`).WithArgs(7, 1).WillReturnResult(sqlmock.NewResult(0, 1))
	cause := errors.New("unknown commit outcome")
	mock.ExpectCommit().WillReturnError(cause)
	var stateErr *database.Error
	if err := d.SetVersion(7, true); !errors.As(err, &stateErr) || !errors.Is(stateErr.OrigErr, cause) || !d.broken.Load() {
		t.Fatalf("commit=%v broken=%v", err, d.broken.Load())
	}
	if _, _, err := d.Version(); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("reused lost session: %v", err)
	}
}

func TestNilVersionState(t *testing.T) {
	d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
	mock.ExpectQuery(`SELECT version, dirty FROM`).WillReturnRows(sqlmock.NewRows([]string{versionColumn, dirtyColumn}))
	if version, dirty, err := d.Version(); err != nil || version != database.NilVersion || dirty {
		t.Fatalf("empty=%d %v %v", version, dirty, err)
	}
	expectSession(mock, d.mode, "APP")
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := d.SetVersion(database.NilVersion, false); err != nil {
		t.Fatal(err)
	}
	expectSession(mock, d.mode, "APP")
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO`).WithArgs(-1, 1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := d.SetVersion(database.NilVersion, true); err != nil {
		t.Fatal(err)
	}
	if err := d.SetVersion(-2, false); err == nil {
		t.Fatal("accepted invalid version")
	}
}

func TestValidateExistingVersionColumns(t *testing.T) {
	for _, mode := range []ob.CompatibilityMode{ob.CompatibilityModeMySQL, ob.CompatibilityModeOracle} {
		d, mock := mockDriver(t, mode)
		mock.ExpectQuery(`SELECT column_name`).WillReturnRows(versionColumnRows().AddRow("VERSION", "NUMBER", 19, 0, "N", nil).AddRow("DIRTY", "NUMBER", 1, 0, "N", nil))
		if err := d.validateVersionColumns(context.Background()); err != nil {
			t.Fatal(err)
		}
		mock.ExpectQuery(`SELECT version, dirty FROM`).WillReturnRows(sqlmock.NewRows([]string{versionColumn, dirtyColumn}).AddRow(7, 1))
		if version, dirty, err := d.Version(); err != nil || version != 7 || !dirty {
			t.Fatalf("existing state=%d %v %v", version, dirty, err)
		}
		mock.ExpectQuery(`SELECT column_name`).WillReturnRows(versionColumnRows().AddRow("VERSION", "NUMBER", 19, 1, "N", nil).AddRow("DIRTY", "NUMBER", 1, 0, "N", nil))
		if err := d.validateVersionColumns(context.Background()); err == nil {
			t.Fatal("accepted fractional version column")
		}
	}
}

func TestValidateExistingVersionColumnsRejectsNarrowVersion(t *testing.T) {
	for _, mode := range []ob.CompatibilityMode{ob.CompatibilityModeMySQL, ob.CompatibilityModeOracle} {
		d, mock := mockDriver(t, mode)
		rows := versionColumnRows()
		if mode == ob.CompatibilityModeMySQL {
			rows.AddRow("VERSION", "TINYINT", 3, 0, "NO", "tinyint(4)").AddRow("DIRTY", "TINYINT", 3, 0, "NO", "tinyint(4)")
		} else {
			rows.AddRow("VERSION", "NUMBER", 10, 0, "N", nil).AddRow("DIRTY", "NUMBER", 1, 0, "N", nil)
		}
		mock.ExpectQuery(`SELECT column_name`).WillReturnRows(rows)
		if err := d.validateVersionColumns(context.Background()); err == nil {
			t.Fatalf("%v: accepted a migration version column without 64-bit capacity", mode)
		}
	}
}

func TestValidateExistingVersionColumnsRejectsUnsignedMySQLVersion(t *testing.T) {
	for _, tc := range []struct {
		name, kind, columnType string
	}{
		{"BIGINT", mysqlBigIntColumn, "bigint(20) unsigned"},
		{"DECIMAL", "DECIMAL", "decimal(20,0) unsigned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
			mock.ExpectQuery(`SELECT column_name`).WillReturnRows(versionColumnRows().
				AddRow("VERSION", tc.kind, 20, 0, "NO", tc.columnType).AddRow("DIRTY", "TINYINT", 3, 0, "NO", "tinyint(4)"))
			if err := d.validateVersionColumns(context.Background()); err == nil {
				t.Fatal("accepted an unsigned version column that cannot store NilVersion")
			}
		})
	}
	d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
	mock.ExpectQuery(`SELECT column_name`).WillReturnRows(versionColumnRows().
		AddRow("VERSION", mysqlBigIntColumn, 20, 0, "NO", "bigint(20)").AddRow("DIRTY", "TINYINT", 3, 0, "NO", "tinyint(4)"))
	if err := d.validateVersionColumns(context.Background()); err != nil {
		t.Fatalf("rejected a signed OceanBase BIGINT version column: %v", err)
	}
	d, mock = mockDriver(t, ob.CompatibilityModeMySQL)
	mock.ExpectQuery(`SELECT column_name`).WillReturnRows(versionColumnRows().
		AddRow("VERSION", "DECIMAL", 20, 0, "NO", "decimal(20,0)").AddRow("DIRTY", "TINYINT", 3, 0, "NO", "tinyint(4)"))
	if err := d.validateVersionColumns(context.Background()); err != nil {
		t.Fatalf("rejected a signed OceanBase DECIMAL version column: %v", err)
	}
}

func TestOperationErrorPreservesServerDetails(t *testing.T) {
	d, _ := mockDriver(t, ob.CompatibilityModeMySQL)
	cause := &ob.Error{Code: 1064, SQLState: "42000", Message: "invalid SQL"}
	var native *ob.Error
	var operationErr *database.Error
	if err := d.operationError(context.Background(), "invalid", cause); !errors.As(err, &operationErr) || !errors.As(operationErr.OrigErr, &native) || native.Code != 1064 || d.broken.Load() {
		t.Fatalf("server error=%v", err)
	}
	if err := d.operationError(context.Background(), "lost", io.EOF); !errors.As(err, &operationErr) || !errors.Is(operationErr.OrigErr, io.EOF) || !d.broken.Load() {
		t.Fatalf("network error=%v", err)
	}
}

func TestRejectTemporaryVersionTable(t *testing.T) {
	d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
	mock.ExpectQuery(`SHOW CREATE TABLE`).WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).
		AddRow("history", "CREATE TEMPORARY TABLE `history` (`version` bigint(20) NOT NULL)"))
	if err := d.rejectTemporaryVersionTable(context.Background()); err == nil || !strings.Contains(err.Error(), "permanent ordinary table") {
		t.Fatalf("accepted session-temporary history: %v", err)
	}

	d, mock = mockDriver(t, ob.CompatibilityModeMySQL)
	mock.ExpectQuery(`SHOW CREATE TABLE`).WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).
		AddRow("history", "CREATE TABLE `history` (`version` bigint(20) NOT NULL)"))
	if err := d.rejectTemporaryVersionTable(context.Background()); err != nil {
		t.Fatalf("rejected permanent history: %v", err)
	}
}

func TestOracleDropOrdersTypeDependencies(t *testing.T) {
	base := dropObject{name: "base_type", kind: "TYPE"}
	child := dropObject{name: "child_type", kind: "TYPE"}
	objects, err := orderDrop([]dropObject{base, child}, []dropDependency{{object: child, reference: base}})
	if err != nil || len(objects) != 2 || objects[0] != child {
		t.Fatalf("order=%v %v", objects, err)
	}
	if _, err := orderDrop([]dropObject{base, child}, []dropDependency{{object: child, reference: base}, {object: base, reference: child}}); err == nil {
		t.Fatal("accepted dependency cycle")
	}
}

func TestWithInstanceValidatesBeforeReservingConnection(t *testing.T) {
	if _, err := WithInstance(nil, nil); err == nil {
		t.Fatal("accepted nil instance")
	}
}

func TestVersionTransactionTimeoutDiscardsSession(t *testing.T) {
	d, mock := mockDriver(t, ob.CompatibilityModeMySQL)
	d.config.StatementTimeout = 10 * time.Millisecond
	expectSession(mock, d.mode, "APP")
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	mock.ExpectClose()
	if err := d.SetVersion(-1, false); err == nil {
		t.Fatal("transaction timeout was ignored")
	}
	if _, _, err := d.Version(); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("reused a timed out transaction session: %v", err)
	}
}
