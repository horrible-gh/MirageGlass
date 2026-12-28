// Package db opens the SQLite database, applies pending migrations and runs the
// named statements of queries.json.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	queriesFile   = "internal/db/sql/queries/queries.json"
	migrationsDir = "internal/db/sql/migrations/sqlite"

	// Python's sqlite3 module waits five seconds for a locked database.
	busyTimeoutMS = 5000
)

// createLedger is the statement sqloader 0.2.17 uses, so both servers share one
// ledger and neither repeats a migration the other applied.
const createLedger = `CREATE TABLE IF NOT EXISTS migrations (
	filename TEXT PRIMARY KEY,
	applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
)`

// Querier runs statements by their queries.json name, such as "decks.get_by_id".
// Both DB and Tx implement it.
type Querier interface {
	Exec(name string, args ...any) (sql.Result, error)
	Query(name string, args ...any) (*sql.Rows, error)
	QueryRow(name string, args ...any) *sql.Row
}

// DB is a pool of connections. Foreign keys stay off, as they were under
// Python, so callers delete dependent rows explicitly.
type DB struct {
	pool    *sql.DB
	queries map[string]string
}

// Open creates the database file if needed and brings its schema up to date.
// The assets provide queries.json and the migrations at their repository paths.
func Open(filename string, assets fs.FS) (*DB, error) {
	queries, err := loadQueries(assets)
	if err != nil {
		return nil, err
	}
	pool, err := sql.Open("sqlite", dataSource(filename))
	if err != nil {
		return nil, err
	}
	database := &DB{pool: pool, queries: queries}
	if err := database.migrate(assets); err != nil {
		pool.Close()
		return nil, err
	}
	return database, nil
}

// dataSource uses the URI form because a plain path may contain '?' or '%'.
func dataSource(filename string) string {
	name := filepath.ToSlash(filename)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	escaped := (&url.URL{Path: name}).EscapedPath()
	return fmt.Sprintf("file://%s?_pragma=busy_timeout(%d)", escaped, busyTimeoutMS)
}

func loadQueries(assets fs.FS) (map[string]string, error) {
	data, err := fs.ReadFile(assets, queriesFile)
	if err != nil {
		return nil, err
	}
	var sections map[string]map[string]string
	if err := json.Unmarshal(data, &sections); err != nil {
		return nil, fmt.Errorf("%s: %w", queriesFile, err)
	}
	queries := map[string]string{}
	for section, statements := range sections {
		for name, statement := range statements {
			queries[section+"."+name] = statement
		}
	}
	return queries, nil
}

func (d *DB) migrate(assets fs.FS) error {
	files, err := fs.Glob(assets, migrationsDir+"/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
	if _, err := d.pool.Exec(createLedger); err != nil {
		return err
	}
	for _, file := range files {
		script, err := fs.ReadFile(assets, file)
		if err != nil {
			return err
		}
		if err := d.applyMigration(path.Base(file), string(script)); err != nil {
			return fmt.Errorf("failed to apply migration %s: %w", path.Base(file), err)
		}
	}
	return nil
}

// applyMigration commits the script together with its ledger row, so an
// interrupted start never leaves a half-applied migration.
func (d *DB) applyMigration(name, script string) error {
	return d.transaction("BEGIN IMMEDIATE", func(tx *Tx) error {
		ctx := context.Background()
		var applied int
		row := tx.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM migrations WHERE filename = ?", name)
		if err := row.Scan(&applied); err != nil || applied > 0 {
			return err
		}
		if _, err := tx.conn.ExecContext(ctx, script); err != nil {
			return err
		}
		_, err := tx.conn.ExecContext(ctx, "INSERT INTO migrations (filename) VALUES (?)", name)
		return err
	})
}

func (d *DB) Close() error { return d.pool.Close() }

// Pool gives direct access for statements that are not in queries.json.
func (d *DB) Pool() *sql.DB { return d.pool }

// statement panics on an unknown name: names are constants in the source.
func (d *DB) statement(name string) string {
	statement, ok := d.queries[name]
	if !ok {
		panic("query not found: " + name)
	}
	return statement
}

func (d *DB) Exec(name string, args ...any) (sql.Result, error) {
	return d.pool.Exec(d.statement(name), args...)
}

func (d *DB) Query(name string, args ...any) (*sql.Rows, error) {
	return d.pool.Query(d.statement(name), args...)
}

func (d *DB) QueryRow(name string, args ...any) *sql.Row {
	return d.pool.QueryRow(d.statement(name), args...)
}

// Tx is a transaction on its own connection. Close the rows of one query before
// running the next.
type Tx struct {
	db   *DB
	conn *sql.Conn
}

func (t *Tx) Exec(name string, args ...any) (sql.Result, error) {
	return t.conn.ExecContext(context.Background(), t.db.statement(name), args...)
}

func (t *Tx) Query(name string, args ...any) (*sql.Rows, error) {
	return t.conn.QueryContext(context.Background(), t.db.statement(name), args...)
}

func (t *Tx) QueryRow(name string, args ...any) *sql.Row {
	return t.conn.QueryRowContext(context.Background(), t.db.statement(name), args...)
}

// Immediate takes the write lock before running the function. It commits when
// the function returns nil and rolls back otherwise.
func (d *DB) Immediate(run func(tx *Tx) error) error {
	return d.transaction("BEGIN IMMEDIATE", run)
}

// Snapshot runs several reads against one state of the database.
func (d *DB) Snapshot(run func(tx *Tx) error) error {
	return d.transaction("BEGIN", run)
}

func (d *DB) transaction(begin string, run func(tx *Tx) error) (err error) {
	ctx := context.Background()
	conn, err := d.pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, begin); err != nil {
		return err
	}
	committed := false
	defer func() {
		// Also runs on a panic: the connection returns to the pool either way.
		if !committed {
			if _, rollbackErr := conn.ExecContext(ctx, "ROLLBACK"); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
			}
		}
	}()
	if err := run(&Tx{db: d, conn: conn}); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}
