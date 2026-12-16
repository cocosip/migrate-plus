package kingbase

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	kb "github.com/cocosip/go-kingbase"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
)

func init() { database.Register("kingbase", &Kingbase{}) }

const rollbackSQL = "ROLLBACK"

const transactionProbeSQL = "SAVEPOINT migrate_plus_transaction_probe"

const scriptSettingsSQL = `SELECT pg_catalog.current_setting('database_mode'), pg_catalog.current_setting('standard_conforming_strings'), pg_catalog.current_setting('client_encoding')`

const sessionSettingsSQL = `SELECT pg_catalog.version(), pg_catalog.current_database(), pg_catalog.current_schema(),
pg_catalog.current_setting('database_mode'), pg_catalog.current_setting('max_identifier_length')::integer,
pg_catalog.current_setting('standard_conforming_strings'), pg_catalog.current_setting('transaction_read_only'),
pg_catalog.current_setting('client_encoding')`

// Kingbase reserves one session for migration SQL, state and locking.
type Kingbase struct {
	db            *sql.DB
	conn          *sql.Conn
	config        Config
	caps          capabilities
	serverVersion string
	databaseName  string
	schema        string
	schemaID      int64
	lockID        int64
	isLocked      atomic.Bool
	broken        atomic.Bool
	closed        atomic.Bool
	closeOnce     sync.Once
	closeErr      error
	lockMu        sync.Mutex
	lockCtx       context.Context
	stopLock      context.CancelFunc
}

var _ database.Driver = (*Kingbase)(nil)

// WithInstance takes ownership of the provided pool on success. The pool must be dedicated
// to this driver. Close closes the session and pool; construction failure leaves the pool open.
func WithInstance(instance *sql.DB, config *Config) (_ database.Driver, err error) {
	if instance == nil {
		return nil, fmt.Errorf("kingbase: nil database instance")
	}
	normalized, err := prepareConfig(config)
	if err != nil {
		return nil, err
	}
	d := &Kingbase{db: instance, config: normalized}
	ctx, cancel := d.operationContext()
	defer cancel()
	d.conn, err = instance.Conn(ctx)
	if err != nil {
		return nil, err
	}
	d.lockCtx, d.stopLock = context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			d.discard()
			_ = d.conn.Close()
		}
	}()
	if err := d.initialize(); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Kingbase) initialize() error {
	var product, mode, standard, readOnly, encoding string
	var identifierLimit int
	if err := d.query(sessionSettingsSQL, func(rows *sql.Rows) error {
		if !rows.Next() {
			return sql.ErrNoRows
		}
		if err := rows.Scan(&product, &d.databaseName, &d.schema, &mode, &identifierLimit, &standard, &readOnly, &encoding); err != nil {
			return err
		}
		if rows.Next() {
			return fmt.Errorf("kingbase: ambiguous server identity")
		}
		return nil
	}); err != nil {
		return err
	}
	if d.databaseName == "" || d.schema == "" {
		return fmt.Errorf("kingbase: cannot identify the connected database and schema")
	}
	if !strings.Contains(strings.ToLower(product), "kingbase") {
		return fmt.Errorf("kingbase: server does not identify as KingbaseES; PostgreSQL servers need the upstream postgres driver")
	}
	if systemSchema(d.schema) {
		return fmt.Errorf("kingbase: migrations cannot target a system schema")
	}
	caps, err := scriptCapabilities(mode, standard, encoding)
	if err != nil {
		return err
	}
	if readOnly != settingOff {
		return fmt.Errorf("kingbase: require a writable session")
	}
	if identifierLimit <= 0 || len(d.config.MigrationsTable) > identifierLimit {
		return fmt.Errorf("kingbase: migration table exceeds the server identifier limit")
	}
	if err := d.query(`SELECT oid::bigint FROM pg_catalog.pg_namespace WHERE nspname = ?`, func(rows *sql.Rows) error {
		if !rows.Next() {
			return sql.ErrNoRows
		}
		return rows.Scan(&d.schemaID)
	}, d.schema); err != nil {
		return err
	}
	if d.schemaID <= 0 {
		return fmt.Errorf("kingbase: invalid schema identity")
	}
	lockID, err := database.GenerateAdvisoryLockId(d.databaseName, d.schema, d.config.MigrationsTable)
	if err != nil {
		return err
	}
	d.lockID, err = strconv.ParseInt(lockID, 10, 64)
	if err != nil {
		return err
	}
	d.caps = caps
	d.serverVersion = product
	return d.ensureVersionTable()
}

func systemSchema(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "pg_") || lower == "information_schema" || lower == "sys" ||
		strings.HasPrefix(lower, "sys_") || lower == "sysaudit" || lower == "sysmac" || lower == "wmsys"
}

// Open parses native options, removes migration options and opens the go-kingbase client.
func (*Kingbase) Open(raw string) (database.Driver, error) {
	native, config, err := parseURL(raw)
	if err != nil {
		return nil, err
	}
	connector, err := kb.NewConnector(native)
	if err != nil {
		// Native connector errors can retain query passwords even after userinfo redaction.
		return nil, fmt.Errorf("kingbase: invalid native connection configuration")
	}
	db := sql.OpenDB(connector)
	d, err := WithInstance(db, config)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return d, nil
}

// Close cancels lock acquisition, releases held locks, and closes the owned pool.
func (d *Kingbase) Close() error {
	d.closeOnce.Do(func() {
		d.stopLock()
		d.lockMu.Lock()
		defer d.lockMu.Unlock()
		if d.isLocked.Load() && !d.broken.Load() {
			d.closeErr = d.unlock()
			if d.closeErr != nil {
				d.discard()
			}
		}
		d.closed.Store(true)
		connErr := d.conn.Close()
		if errors.Is(connErr, sql.ErrConnDone) {
			connErr = nil
		}
		d.closeErr = errors.Join(d.closeErr, connErr, d.db.Close())
	})
	return d.closeErr
}

// Lock retries a native exclusive session lock until acquisition, timeout or Close.
func (d *Kingbase) Lock() error { return d.lock(context.Background()) }

func (d *Kingbase) lock(parent context.Context) error {
	if !d.lockMu.TryLock() {
		return database.ErrLocked
	}
	defer d.lockMu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if d.config.StatementTimeout > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, d.config.StatementTimeout)
		defer stop()
	}
	stop := context.AfterFunc(d.lockCtx, cancel)
	defer stop()
	return database.CasRestoreOnErr(&d.isLocked, false, true, database.ErrLocked, func() error {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			var acquired bool
			err := d.queryContext(ctx, `SELECT pg_catalog.pg_try_advisory_lock(?::bigint)`, func(rows *sql.Rows) error {
				if !rows.Next() {
					return sql.ErrNoRows
				}
				return rows.Scan(&acquired)
			}, d.lockID)
			if err != nil || acquired {
				return err
			}
			select {
			case <-ctx.Done():
				return errors.Join(database.ErrLocked, ctx.Err())
			case <-ticker.C:
			}
		}
	})
}

// Unlock preserves held state if the server cannot confirm release.
func (d *Kingbase) Unlock() error {
	d.lockMu.Lock()
	defer d.lockMu.Unlock()
	return d.unlock()
}

func (d *Kingbase) unlock() error {
	return database.CasRestoreOnErr(&d.isLocked, true, false, database.ErrNotLocked, func() error {
		var released bool
		err := d.query(`SELECT pg_catalog.pg_advisory_unlock(?::bigint)`, func(rows *sql.Rows) error {
			if !rows.Next() {
				return sql.ErrNoRows
			}
			return rows.Scan(&released)
		}, d.lockID)
		if err != nil {
			return err
		}
		if !released {
			return fmt.Errorf("kingbase: server did not confirm advisory lock release")
		}
		return nil
	})
}

// Run sends one unchanged native SQL file after checking unsupported protocol forms and clears
// any transaction the file left open or failed mid-way.
func (d *Kingbase) Run(migration io.Reader) error {
	if err := d.usable(); err != nil {
		return err
	}
	script, err := io.ReadAll(migration)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(script)) == "" {
		return nil
	}
	var mode, standard, encoding string
	if err := d.query(scriptSettingsSQL, func(rows *sql.Rows) error {
		if !rows.Next() {
			return sql.ErrNoRows
		}
		return rows.Scan(&mode, &standard, &encoding)
	}); err != nil {
		return err
	}
	caps, err := scriptCapabilities(mode, standard, encoding)
	if err != nil {
		return err
	}
	d.caps = caps
	if err := validateScript(string(script), caps); err != nil {
		return err
	}
	execErr := d.exec(string(script))
	if d.broken.Load() {
		return execErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	confirmedIdle := false
	if execErr == nil {
		// SAVEPOINT succeeds only inside a transaction; SQLSTATE 25P01 means the session is idle.
		_, probeErr := d.conn.ExecContext(ctx, transactionProbeSQL)
		var native *kb.Error
		switch {
		case probeErr == nil:
			execErr = fmt.Errorf("kingbase: migration left an open transaction")
		case errors.As(probeErr, &native) && native.Code == "25P01":
			confirmedIdle = true
		default:
			execErr = d.operationError(ctx, transactionProbeSQL, probeErr)
			if d.broken.Load() {
				return execErr
			}
		}
	}
	// A failed script, an open transaction or an uncertain probe leaves the transaction
	// state unknown; only a confirmed idle session needs no rollback.
	if !confirmedIdle {
		if _, rollbackErr := d.conn.ExecContext(ctx, rollbackSQL); rollbackErr != nil {
			d.discard()
			return errors.Join(execErr, d.operationError(ctx, rollbackSQL, rollbackErr))
		}
	}
	return execErr
}

// SetVersion durably replaces migration state with transactional DELETE/INSERT.
func (d *Kingbase) SetVersion(version int, dirty bool) (err error) {
	if version < database.NilVersion {
		return fmt.Errorf("kingbase: version must be at least %d", database.NilVersion)
	}
	if err := d.usable(); err != nil {
		return err
	}
	ctx, cancel := d.operationContext()
	defer cancel()
	query := `DELETE FROM ` + d.versionTable()
	defer func() { err = d.operationError(ctx, query, err) }()
	tx, releaseTx, err := d.beginSetVersion(ctx)
	if err != nil {
		d.discard()
		return err
	}
	defer releaseTx()
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, rollbackErr)
			d.discard()
		}
	}()
	if _, err := tx.ExecContext(ctx, query); err != nil {
		return err
	}
	if version >= 0 || dirty {
		value := 0
		if dirty {
			value = 1
		}
		query = `INSERT INTO ` + d.versionTable() + ` ("version", "dirty") VALUES (?, ?)`
		if _, err := tx.ExecContext(ctx, query, version, value); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		d.discard()
		return err
	}
	return nil
}

// beginSetVersion bounds BEGIN with the operation timeout, then detaches the
// transaction from that cancellation. Otherwise database/sql's asynchronous
// timeout rollback can close the reserved connection while discard uses Raw.
func (d *Kingbase) beginSetVersion(ctx context.Context) (*sql.Tx, context.CancelFunc, error) {
	txCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	tx, err := d.conn.BeginTx(txCtx, nil)
	if !stop() {
		cancel()
		if err == nil {
			d.abandon()
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return tx, cancel, nil
}

// Version returns NilVersion for empty state and rejects corrupt or ambiguous rows.
func (d *Kingbase) Version() (version int, dirty bool, err error) {
	version = database.NilVersion
	if err := d.usable(); err != nil {
		return version, false, err
	}
	err = d.query(`SELECT "version", "dirty" FROM `+d.versionTable(), func(rows *sql.Rows) error {
		if !rows.Next() {
			return nil
		}
		var value int
		if err := rows.Scan(&version, &value); err != nil {
			return err
		}
		if version < database.NilVersion || (value != 0 && value != 1) || rows.Next() {
			return fmt.Errorf("kingbase: corrupt or multiple migration state rows")
		}
		dirty = value == 1
		return nil
	})
	return version, dirty, err
}

func (d *Kingbase) ensureVersionTable() (err error) {
	lockCtx, cancelLock := context.WithTimeout(context.Background(), migrate.DefaultLockTimeout)
	defer cancelLock()
	if err := d.lock(lockCtx); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Unlock()) }()
	var kind, persistence string
	query := `SELECT c.relkind, c.relpersistence FROM pg_catalog.pg_class c WHERE c.relnamespace = ? AND c.relname = ?`
	if err := d.query(query, func(rows *sql.Rows) error {
		if rows.Next() {
			return rows.Scan(&kind, &persistence)
		}
		return nil
	}, d.schemaID, d.config.MigrationsTable); err != nil {
		return err
	}
	if kind == "" {
		if err := d.exec(`CREATE TABLE ` + d.versionTable() + ` ("version" BIGINT NOT NULL PRIMARY KEY, "dirty" SMALLINT NOT NULL CHECK ("dirty" IN (0, 1)))`); err != nil {
			return err
		}
	} else if kind != "r" || persistence != "p" {
		return fmt.Errorf("kingbase: migration state must be a permanent ordinary table")
	}
	query = `SELECT a.attname, a.atttypid::bigint, a.attnotnull,
EXISTS (SELECT 1 FROM pg_catalog.pg_constraint k WHERE k.conrelid = c.oid AND k.contype = 'p'
AND pg_catalog.array_length(k.conkey, 1) = 1 AND a.attnum = ANY(k.conkey))
FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
WHERE c.relnamespace = ? AND c.relname = ? AND a.attnum > 0 AND NOT a.attisdropped`
	if err := d.query(query, validateVersionColumns, d.schemaID, d.config.MigrationsTable); err != nil {
		return err
	}
	_, _, err = d.Version()
	return err
}

func validateVersionColumns(rows *sql.Rows) error {
	seen := make(map[string]bool)
	for rows.Next() {
		var name string
		var oid int64
		var notNull, primary bool
		if err := rows.Scan(&name, &oid, &notNull, &primary); err != nil {
			return err
		}
		if name != "version" && name != "dirty" {
			return fmt.Errorf("kingbase: unsupported additional migration state column %q", name)
		}
		valid := name == "version" && oid == 20 && primary || name == "dirty" && (oid == 20 || oid == 21 || oid == 23)
		if seen[name] || !notNull || !valid {
			return fmt.Errorf("kingbase: state requires a BIGINT primary version and non-null integer dirty column")
		}
		seen[name] = true
	}
	if len(seen) != 2 {
		return fmt.Errorf("kingbase: missing migration state columns")
	}
	return nil
}

func (d *Kingbase) versionTable() string {
	return quoteQualified(d.schema, d.config.MigrationsTable)
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func quoteQualified(schema, name string) string {
	return quoteIdentifier(schema) + "." + quoteIdentifier(name)
}

func (d *Kingbase) usable() error {
	if d.broken.Load() || d.closed.Load() {
		return fmt.Errorf("kingbase: migration session is closed; construct a new driver: %w", sql.ErrConnDone)
	}
	return nil
}

func (d *Kingbase) operationContext() (context.Context, context.CancelFunc) {
	if d.config.StatementTimeout > 0 {
		return context.WithTimeout(context.Background(), d.config.StatementTimeout)
	}
	return context.WithCancel(context.Background())
}

func (d *Kingbase) discard() {
	if d.broken.CompareAndSwap(false, true) {
		d.stopLock()
		_ = d.conn.Raw(func(any) error { return sqldriver.ErrBadConn })
	}
}

func (d *Kingbase) abandon() {
	if d.broken.CompareAndSwap(false, true) {
		d.stopLock()
	}
}

func (d *Kingbase) operationError(ctx context.Context, query string, err error) error {
	if ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	if err == nil {
		return nil
	}
	var native *kb.Error
	var uncertain *kb.UncertainError
	var network net.Error
	fatal := errors.Is(err, sqldriver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network)
	if errors.As(err, &uncertain) {
		fatal = true
	}
	if errors.As(err, &native) {
		fatal = fatal || strings.HasPrefix(native.Code, "08") || native.Severity == "FATAL" || native.Severity == "PANIC" ||
			native.SeverityNonLocal == "FATAL" || native.SeverityNonLocal == "PANIC"
	}
	if fatal {
		d.discard()
	}
	return &database.Error{OrigErr: err, Err: "kingbase operation failed", Query: []byte(query)}
}

func (d *Kingbase) exec(query string, args ...any) error {
	if err := d.usable(); err != nil {
		return err
	}
	ctx, cancel := d.operationContext()
	defer cancel()
	_, err := d.conn.ExecContext(ctx, query, args...)
	return d.operationError(ctx, query, err)
}

func (d *Kingbase) query(query string, scan func(*sql.Rows) error, args ...any) error {
	ctx, cancel := d.operationContext()
	defer cancel()
	return d.queryContext(ctx, query, scan, args...)
}

func (d *Kingbase) queryContext(ctx context.Context, query string, scan func(*sql.Rows) error, args ...any) (err error) {
	if err := d.usable(); err != nil {
		return err
	}
	defer func() { err = d.operationError(ctx, query, err) }()
	rows, err := d.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	if err := scan(rows); err != nil {
		return err
	}
	return rows.Err()
}
