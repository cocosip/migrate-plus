package kingbase

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

func TestInitializationLockUsesUpstreamTimeout(t *testing.T) {
	previous := migrate.DefaultLockTimeout
	migrate.DefaultLockTimeout = 5 * time.Millisecond
	t.Cleanup(func() { migrate.DefaultLockTimeout = previous })
	db, mock := mockDB(t)
	expectMetadata(mock, modePG)
	expectLock(mock, false)
	mock.ExpectClose()
	if _, err := WithInstance(db, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("initialization did not honor lock timeout: %v", err)
	}
}

func TestUpstreamDoesNotMarkUncommittedMigrationClean(t *testing.T) {
	d, mock := initializedDriver(t)
	script := "BEGIN; INSERT INTO t VALUES(1);"
	source, err := iofs.New(fstest.MapFS{"1_probe.up.sql": &fstest.MapFile{Data: []byte(script)}}, ".")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	m, err := migrate.NewWithInstance("iofs", source, "kingbase", d)
	if err != nil {
		t.Fatal(err)
	}
	expectLock(mock, true)
	mock.ExpectQuery(`SELECT "version", "dirty"`).WillReturnRows(versionRows())
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO`).WithArgs(1, 1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	expectRun(mock, regexp.QuoteMeta(script)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(transactionProbeSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
	expectRollback(mock)
	expectUnlock(mock, true)
	if err := m.Up(); err == nil || !strings.Contains(err.Error(), "open transaction") {
		t.Fatalf("uncommitted migration = %v", err)
	}
}

func TestRunWithStatementTimeoutDiscardsSession(t *testing.T) {
	d, mock := mockDriver(t)
	d.config.StatementTimeout = 5 * time.Millisecond
	mock.ExpectQuery(regexp.QuoteMeta(scriptSettingsSQL)).
		WillReturnRows(sqlmock.NewRows(scriptSettingsColumns).AddRow(modePG, "on", "UTF8"))
	mock.ExpectExec(`SELECT 1`).WillDelayFor(time.Second).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectClose()
	if err := d.Run(strings.NewReader("SELECT 1")); err == nil || !d.broken.Load() {
		t.Fatalf("timeout did not discard session: %v broken=%v", err, d.broken.Load())
	}
}

func TestVersionTransactionTimeoutDiscardsSession(t *testing.T) {
	d, mock := initializedDriver(t)
	d.config.StatementTimeout = 10 * time.Millisecond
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
