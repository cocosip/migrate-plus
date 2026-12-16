//go:build integration

package kingbase

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	databasetesting "github.com/golang-migrate/migrate/v4/database/testing"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// These tests destroy supported objects in the explicitly selected disposable schemas.
// Each compatibility mode has its own variable so one target never implies another.
func TestIntegrationOracle(t *testing.T) {
	runIntegration(t, "MIGRATE_PLUS_KINGBASE_ORACLE_TEST_URL", modeOracle)
}

func TestIntegrationMySQL(t *testing.T) {
	runIntegration(t, "MIGRATE_PLUS_KINGBASE_MYSQL_TEST_URL", modeMySQL)
}

func TestIntegrationPG(t *testing.T) {
	runIntegration(t, "MIGRATE_PLUS_KINGBASE_PG_TEST_URL", modePG)
}

func TestIntegrationSQLServer(t *testing.T) {
	runIntegration(t, "MIGRATE_PLUS_KINGBASE_SQLSERVER_TEST_URL", modeSQLServer)
}

func runIntegration(t *testing.T, env, mode string) {
	raw := os.Getenv(env)
	if raw == "" {
		t.Skipf("set %s to a disposable KingbaseES schema; tests destroy its objects", env)
	}
	if got := openTestDriver(t, raw).caps.mode; got != mode {
		t.Fatalf("%s targets mode %q, want %q", env, got, mode)
	}
	t.Run("upstream conformance", func(t *testing.T) {
		databasetesting.Test(t, openTestDriver(t, raw), []byte("CREATE TABLE migrate_plus_probe(id BIGINT)"))
	})
	t.Run("session lock survives transactions and DDL", func(t *testing.T) { integrationLock(t, raw, mode) })
	t.Run("durable state and defensive rollback recovery", func(t *testing.T) { integrationDurability(t, raw, mode) })
	t.Run("dirty force and down", func(t *testing.T) { integrationDirtyRecovery(t, raw) })
	t.Run("timeout discards session", func(t *testing.T) { integrationTimeout(t, raw) })
	t.Run("reopen existing history", func(t *testing.T) { integrationReopen(t, raw) })
	t.Run("Drop removes dependent objects", func(t *testing.T) { integrationDrop(t, raw) })
}

func transactionScript(mode, body string) string {
	if mode == modeSQLServer {
		return "BEGIN TRANSACTION; " + body
	}
	return "BEGIN; " + body
}

func commitStatement(mode string) string {
	if mode == modeSQLServer {
		return "COMMIT TRANSACTION"
	}
	return "COMMIT"
}

func integrationLock(t *testing.T, raw, mode string) {
	first, second := openTestDriver(t, raw), openTestDriver(t, raw)
	if err := first.Lock(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, first, "CREATE TABLE migrate_plus_lock_probe(id BIGINT)")
	assertLocked(t, second)
	mustExec(t, first, transactionScript(mode, "INSERT INTO migrate_plus_lock_probe VALUES(1); "+commitStatement(mode)+";"))
	assertLocked(t, second)
	mustExec(t, first, transactionScript(mode, "INSERT INTO migrate_plus_lock_probe VALUES(2); ROLLBACK;"))
	assertLocked(t, second)
	if err := first.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := second.Lock(); err != nil {
		t.Fatalf("Unlock retained the lock: %v", err)
	}
	if err := second.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := first.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Lock(); err != nil {
		t.Fatalf("Close retained session lock: %v", err)
	}
	if err := second.Drop(); err != nil {
		t.Fatal(err)
	}
}

func integrationDurability(t *testing.T, raw, mode string) {
	first, observer := openTestDriver(t, raw), openTestDriver(t, raw)
	mustExec(t, first, "CREATE TABLE migrate_plus_durable(id BIGINT)")
	if err := first.SetVersion(1, true); err != nil {
		t.Fatal(err)
	}
	mustExec(t, first, "INSERT INTO migrate_plus_durable VALUES(1)")
	if err := first.SetVersion(1, false); err != nil {
		t.Fatal(err)
	}
	// A script leaving a transaction open is cleaned by the defensive rollback; the uncommitted
	// row disappears and the reserved session stays usable for further migrations.
	if err := first.Run(strings.NewReader(transactionScript(mode, "INSERT INTO migrate_plus_durable VALUES(2);"))); err == nil || !strings.Contains(err.Error(), "open transaction") {
		t.Fatalf("unfinished transaction = %v", err)
	}
	if err := first.Run(strings.NewReader(transactionScript(mode, "SELECT * FROM migrate_plus_missing;"))); err == nil {
		t.Fatal("accepted a failed statement")
	}
	mustExec(t, first, "INSERT INTO migrate_plus_durable VALUES(3)")
	assertCount(t, observer, quoteQualified(first.schema, "migrate_plus_durable"), 2)
	if v, dirty, err := observer.Version(); err != nil || v != 1 || dirty {
		t.Fatalf("durable version = %d %v %v", v, dirty, err)
	}
	if err := first.Drop(); err != nil {
		t.Fatal(err)
	}
}

func integrationDirtyRecovery(t *testing.T, raw string) {
	d := openTestDriver(t, raw)
	source, err := iofs.New(fstest.MapFS{
		"1_init.up.sql": &fstest.MapFile{Data: []byte(`CREATE TABLE migrate_plus_items(id BIGINT PRIMARY KEY);
INSERT INTO migrate_plus_items VALUES(1);`)},
		"1_init.down.sql": &fstest.MapFile{Data: []byte("DROP TABLE migrate_plus_items RESTRICT;")},
		"2_fail.up.sql":   &fstest.MapFile{Data: []byte("SELECT * FROM migrate_plus_missing")},
		"2_fail.down.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}, ".")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithInstance("iofs", source, "kingbase", d)
	if err != nil {
		_ = source.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			t.Errorf("migrator close: %v, %v", srcErr, dbErr)
		}
	})
	if err := m.Steps(1); err != nil {
		t.Fatal(err)
	}
	if err := m.Steps(1); err == nil {
		t.Fatal("failing migration succeeded")
	}
	persisted := openTestDriver(t, raw)
	assertCount(t, persisted, quoteQualified(d.schema, "migrate_plus_items"), 1)
	if v, dirty, err := persisted.Version(); err != nil || v != 2 || !dirty {
		t.Fatalf("persisted dirty state = %d %v %v", v, dirty, err)
	}
	var dirtyErr migrate.ErrDirty
	if err := m.Up(); !errors.As(err, &dirtyErr) {
		t.Fatalf("upstream accepted dirty state: %v", err)
	}
	if err := m.Force(1); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(); err != nil {
		t.Fatal(err)
	}
	if v, dirty, err := d.Version(); err != nil || v != database.NilVersion || dirty {
		t.Fatalf("down state = %d %v %v", v, dirty, err)
	}
	if err := d.Drop(); err != nil {
		t.Fatal(err)
	}
}

func integrationTimeout(t *testing.T, raw string) {
	d, contender := openTestDriver(t, raw), openTestDriver(t, raw)
	if err := d.Lock(); err != nil {
		t.Fatal(err)
	}
	d.config.StatementTimeout = 20 * time.Millisecond
	if err := d.Run(strings.NewReader("SELECT pg_catalog.pg_sleep(1)")); err == nil || !d.broken.Load() {
		t.Fatalf("timeout did not discard session: %v", err)
	}
	contender.config.StatementTimeout = 5 * time.Second
	if err := contender.Lock(); err != nil {
		t.Fatalf("cancelled session retained lock: %v", err)
	}
	if err := contender.Drop(); err != nil {
		t.Fatal(err)
	}
}

func integrationReopen(t *testing.T, raw string) {
	first := openTestDriver(t, raw)
	if err := first.SetVersion(7, true); err != nil {
		t.Fatal(err)
	}
	second := openTestDriver(t, raw)
	if v, dirty, err := second.Version(); err != nil || v != 7 || !dirty {
		t.Fatalf("reopened history = %d %v %v; existing dirty state must be preserved", v, dirty, err)
	}
	if err := second.Drop(); err != nil {
		t.Fatal(err)
	}
}

func integrationDrop(t *testing.T, raw string) {
	d := openTestDriver(t, raw)
	// SQL Server compatibility requires CREATE VIEW to be the first statement of a batch.
	for _, script := range []string{
		`CREATE TABLE migrate_plus_parent(id BIGINT PRIMARY KEY)`,
		`CREATE TABLE migrate_plus_child(id BIGINT PRIMARY KEY, parent_id BIGINT,
CONSTRAINT migrate_plus_fk FOREIGN KEY(parent_id) REFERENCES migrate_plus_parent(id))`,
		`CREATE VIEW migrate_plus_view AS SELECT id FROM migrate_plus_parent`,
		`CREATE SEQUENCE migrate_plus_seq`,
		`ALTER TABLE migrate_plus_parent ALTER COLUMN id SET DEFAULT nextval('migrate_plus_seq')`,
		`CREATE TYPE migrate_plus_pair AS (a integer, b integer)`,
		`CREATE FUNCTION migrate_plus_fn(integer) RETURNS integer AS $$ SELECT $1 $$ LANGUAGE SQL`,
		`CREATE FUNCTION migrate_plus_fn(bigint) RETURNS bigint AS $$ SELECT $1 $$ LANGUAGE SQL`,
	} {
		mustExec(t, d, script)
	}
	if err := d.Drop(); err != nil {
		t.Fatal(err)
	}
	objects, err := d.dropObjects()
	if err != nil || len(objects) != 0 {
		t.Fatalf("remaining objects = %v: %v", objects, err)
	}
}

func openTestDriver(t *testing.T, raw string) *Kingbase {
	t.Helper()
	d, err := database.Open(raw)
	if err != nil {
		t.Fatal(err)
	}
	k := d.(*Kingbase)
	t.Logf("database=%s schema=%s mode=%s version=%s", k.databaseName, k.schema, k.caps.mode, k.serverVersion)
	t.Cleanup(func() {
		if err := k.Close(); err != nil {
			t.Error(err)
		}
	})
	return k
}

func mustExec(t *testing.T, d *Kingbase, script string) {
	t.Helper()
	if err := d.Run(strings.NewReader(script)); err != nil {
		t.Fatal(err)
	}
}

func assertLocked(t *testing.T, d *Kingbase) {
	t.Helper()
	var acquired bool
	if err := d.query(`SELECT pg_catalog.pg_try_advisory_lock(?::bigint)`, func(rows *sql.Rows) error {
		if !rows.Next() {
			return sql.ErrNoRows
		}
		return rows.Scan(&acquired)
	}, d.lockID); err != nil {
		t.Fatal(err)
	}
	if acquired {
		_ = d.exec(`SELECT pg_catalog.pg_advisory_unlock(?::bigint)`, d.lockID)
		t.Fatal("another session acquired the migration lock")
	}
}

func assertCount(t *testing.T, d *Kingbase, table string, want int) {
	t.Helper()
	ctx, cancel := d.operationContext()
	defer cancel()
	var count int
	if err := d.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != want {
		t.Fatalf("row count = %d, want %d: %v", count, want, err)
	}
}
