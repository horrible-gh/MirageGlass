package db

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

const timestamp = "2026-01-02T03:04:05+00:00"

// assetsUpTo returns the repository's SQL files with only the first migrations.
func assetsUpTo(t *testing.T, last string) fs.FS {
	t.Helper()
	source := os.DirFS(filepath.Join("..", ".."))
	names, err := fs.Glob(source, migrationsDir+"/*.sql")
	if err != nil || len(names) < 6 {
		t.Fatalf("migrations: %v, %v", names, err)
	}
	selected := fstest.MapFS{}
	for _, name := range append(names, queriesFile) {
		if name != queriesFile && filepath.Base(name)[:3] > last {
			continue
		}
		data, err := fs.ReadFile(source, name)
		if err != nil {
			t.Fatal(err)
		}
		selected[name] = &fstest.MapFile{Data: data}
	}
	return selected
}

func open(t *testing.T, filename, lastMigration string) *DB {
	t.Helper()
	database, err := Open(filename, assetsUpTo(t, lastMigration))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func execute(t *testing.T, database *DB, statement string, args ...any) {
	t.Helper()
	if _, err := database.pool.Exec(statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func rows(t *testing.T, database *DB, query string) [][]any {
	t.Helper()
	result, err := database.pool.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer result.Close()
	columns, err := result.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var all [][]any
	for result.Next() {
		row := make([]any, len(columns))
		targets := make([]any, len(columns))
		for index := range row {
			targets[index] = &row[index]
		}
		if err := result.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

func expectRows(t *testing.T, what string, got, want [][]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func withoutLast(all [][]any, count int) (kept, dropped [][]any) {
	for _, row := range all {
		kept = append(kept, row[:len(row)-count])
		dropped = append(dropped, row[len(row)-count:])
	}
	return kept, dropped
}

func TestNewDatabaseRecordsEveryMigration(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "new #1 100%.db")
	database := open(t, filename, "999")
	expectRows(t, "ledger", rows(t, database, "SELECT filename FROM migrations ORDER BY filename"), [][]any{
		{"001_create_decks.sql"}, {"002_deck_versions.sql"}, {"003_deck_screens.sql"},
		{"004_library_groups.sql"}, {"005_library_metadata.sql"}, {"006_group_hierarchy.sql"},
	})
	if _, err := os.Stat(filename); err != nil {
		t.Error("the database was created under another name")
	}
	// CURRENT_TIMESTAMP, as sqloader stores it.
	for _, row := range rows(t, database, "SELECT CAST(applied_at AS TEXT) FROM migrations") {
		if value := fmt.Sprint(row[0]); len(value) != len("2026-01-02 03:04:05") {
			t.Errorf("applied_at = %q", value)
		}
	}
}

func TestMigration004BackfillsLegacyOrderAndUngrouped(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy.db")
	legacy := open(t, filename, "001")
	for _, deck := range [][2]string{{"old-a", "2026-01-01"}, {"same-a", "2026-02-01"}, {"same-b", "2026-02-01"}} {
		created := deck[1] + "T00:00:00+00:00"
		execute(t, legacy, `INSERT INTO decks
			(id, name, status, has_thumb, idempotency_key, created_at, updated_at)
			VALUES (?, ?, 'ready', 0, ?, ?, ?)`, deck[0], deck[0], deck[0]+"-key", created, created)
	}
	legacy.Close()

	database := open(t, filename, "004")
	expectRows(t, "order", rows(t, database, "SELECT id, group_id, sort_order FROM decks ORDER BY sort_order"), [][]any{
		{"same-b", nil, int64(0)}, {"same-a", nil, int64(1)}, {"old-a", nil, int64(2)},
	})
	expectRows(t, "versions",
		rows(t, database, "SELECT deck_id, version_no, idempotency_key FROM deck_versions ORDER BY 1"), [][]any{
			{"old-a", int64(1), "old-a-key"}, {"same-a", int64(1), "same-a-key"}, {"same-b", int64(1), "same-b-key"},
		})
}

func TestReopeningKeepsTheUserOrder(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "ledger.db")
	first := open(t, filename, "999")
	for index, id := range []string{"ledger-a", "ledger-b"} {
		if _, err := first.Exec("decks.create", id, id, nil, index, timestamp, timestamp); err != nil {
			t.Fatal(err)
		}
	}
	ledger := rows(t, first, "SELECT * FROM migrations")
	first.Close()

	second := open(t, filename, "999")
	expectRows(t, "order", rows(t, second, "SELECT id, sort_order FROM decks ORDER BY sort_order"), [][]any{
		{"ledger-a", int64(0)}, {"ledger-b", int64(1)},
	})
	expectRows(t, "ledger", rows(t, second, "SELECT * FROM migrations"), ledger)
}

func TestMigration005PreservesLegacyRowsAndOrder(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy-metadata.db")
	legacy := open(t, filename, "001")
	execute(t, legacy, `INSERT INTO decks (id,name,status,has_thumb,idempotency_key,created_at,updated_at)
		VALUES ('legacy','Legacy','ready',1,'old-upload','2026-01-01','2026-01-01')`)
	legacy.Close()

	grouped := open(t, filename, "004")
	execute(t, grouped, "INSERT INTO deck_groups VALUES ('legacy-group','Existing group',0,'2026-01-01','2026-01-01')")
	execute(t, grouped, "UPDATE decks SET group_id='legacy-group',sort_order=3")
	decks := rows(t, grouped, "SELECT * FROM decks")
	versions := rows(t, grouped, "SELECT * FROM deck_versions")
	grouped.Close()

	database := open(t, filename, "005")
	kept, added := withoutLast(rows(t, database, "SELECT * FROM decks"), 2)
	expectRows(t, "decks", kept, decks)
	expectRows(t, "new deck columns", added, [][]any{{int64(0), nil}})
	kept, added = withoutLast(rows(t, database, "SELECT * FROM deck_versions"), 1)
	expectRows(t, "versions", kept, versions)
	expectRows(t, "new version column", added, [][]any{{""}})
}

func TestMigration006PreservesLegacyDuplicatesAndMetadata(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy-hierarchy.db")
	legacy := open(t, filename, "005")
	for id, order := range map[string]int{"legacy-a": 7, "legacy-b": 3} {
		execute(t, legacy, "INSERT INTO deck_groups (id,name,sort_order,created_at,updated_at) VALUES (?,'Legacy',?,?,?)",
			id, order, timestamp, timestamp)
	}
	execute(t, legacy, `INSERT INTO decks
		(id,name,active_version,created_at,updated_at,group_id,sort_order,favorite,last_viewed_at)
		VALUES ('legacy-deck','Saved deck',2,?,?,'legacy-a',4,1,?)`, timestamp, timestamp, timestamp)
	for version := 1; version <= 2; version++ {
		execute(t, legacy, `INSERT INTO deck_versions
			(deck_id,version_no,status,has_thumb,idempotency_key,created_at,updated_at,screens_json,note)
			VALUES ('legacy-deck',?,'ready',1,?,?,?,'[{"key":"main","entry":"index.html"}]',?)`,
			version, fmt.Sprintf("legacy-key-%d", version), timestamp, timestamp, fmt.Sprintf("Saved note %d", version))
	}
	decks := rows(t, legacy, "SELECT * FROM decks ORDER BY 1,2")
	versions := rows(t, legacy, "SELECT * FROM deck_versions ORDER BY 1,2")
	groups := rows(t, legacy, "SELECT * FROM deck_groups ORDER BY 1,2")
	legacy.Close()

	database := open(t, filename, "999")
	expectRows(t, "decks", rows(t, database, "SELECT * FROM decks ORDER BY 1,2"), decks)
	expectRows(t, "versions", rows(t, database, "SELECT * FROM deck_versions ORDER BY 1,2"), versions)
	kept, added := withoutLast(rows(t, database, "SELECT * FROM deck_groups ORDER BY 1,2"), 1)
	expectRows(t, "groups", kept, groups)
	expectRows(t, "parents", added, [][]any{{nil}, {nil}})
	expectRows(t, "foreign keys", rows(t, database, "PRAGMA foreign_key_check"), nil)
}

func TestFailedMigrationLeavesNothingBehind(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "failed.db")
	open(t, filename, "006").Close()
	broken := assetsUpTo(t, "999").(fstest.MapFS)
	broken[migrationsDir+"/007_broken.sql"] = &fstest.MapFile{
		Data: []byte("CREATE TABLE half (id TEXT);\nINSERT INTO nowhere VALUES (1);"),
	}
	if _, err := Open(filename, broken); err == nil || !strings.Contains(err.Error(), "007_broken.sql") {
		t.Fatalf("error = %v", err)
	}
	database := open(t, filename, "999")
	expectRows(t, "leftovers", rows(t, database, "SELECT name FROM sqlite_master WHERE name = 'half'"), nil)
	expectRows(t, "ledger", rows(t, database, "SELECT COUNT(*) FROM migrations"), [][]any{{int64(6)}})
}

func TestImmediateRollsBackOnErrorAndPanic(t *testing.T) {
	database := open(t, filepath.Join(t.TempDir(), "rollback.db"), "999")
	create := func(tx *Tx) {
		if _, err := tx.Exec("decks.create", "gone", "gone", nil, 0, timestamp, timestamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Immediate(func(tx *Tx) error { create(tx); return sql.ErrTxDone }); err != sql.ErrTxDone {
		t.Fatalf("error = %v", err)
	}
	func() {
		defer func() { recover() }()
		database.Immediate(func(tx *Tx) error { create(tx); panic("stop") })
	}()
	expectRows(t, "decks", rows(t, database, "SELECT COUNT(*) FROM decks"), [][]any{{int64(0)}})
	if err := database.Immediate(func(tx *Tx) error { create(tx); return nil }); err != nil {
		t.Fatalf("the connection stayed in a transaction: %v", err)
	}
}
