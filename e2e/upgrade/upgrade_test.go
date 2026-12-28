package upgrade

import (
	"database/sql"
	"encoding/base64"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"mirageglass/internal/testkit"
)

// Every folder in testdata is the storage of a Python server, with the
// migrations up to the number in its name:
//
//	database.sql    the database as SQL
//	decks/          the deck folders, with some files as base64
//	responses.json  what the last Python server answered from this storage
//
// The first two came from the Python server of that time. 001 also has the
// deck folders from before versions existed. Thumbnails are a one-pixel
// picture.
//
// The sources may not contain Hangul, but the stored bytes have to stay. So
// screens.json is base64 like the thumbnails, and the SQL and the responses
// escape such letters. Only the names of some folders have them as they are.

var allMigrations = []string{
	"001_create_decks.sql",
	"002_deck_versions.sql",
	"003_deck_screens.sql",
	"004_library_groups.sql",
	"005_library_metadata.sql",
	"006_group_hierarchy.sql",
}

func TestPythonStorageOpensUnchanged(t *testing.T) {
	for _, stored := range []struct {
		name       string
		migrations int
	}{{"001", 1}, {"003", 3}, {"006", 6}} {
		t.Run(stored.name, func(t *testing.T) {
			dir := restore(t, stored.name)
			checkUpgrade(t, dir, stored.name, allMigrations[:stored.migrations])
		})
	}
}

// The database and the folders are upgraded one after the other, so a start
// that was cut short can leave old folders next to a newer database.
func TestOldFoldersUnderANewerDatabase(t *testing.T) {
	dir := restore(t, "001")
	runSQL(t, dir, readAsset(t, "002_deck_versions.sql"),
		`INSERT INTO migrations (filename, applied_at) VALUES ('002_deck_versions.sql', '2026-01-02 03:04:05')`)
	checkUpgrade(t, dir, "001", allMigrations[:2])
}

// checkUpgrade opens the storage twice. Both times it has to answer like the
// Python server, and only the first start may apply migrations.
func checkUpgrade(t *testing.T, dir, recorded string, applied []string) {
	t.Helper()
	before := ledger(t, dir)
	if names := slices.Sorted(maps.Keys(before)); !slices.Equal(names, applied) {
		t.Fatalf("the stored database has the migrations %v, want %v", names, applied)
	}
	data, err := os.ReadFile(filepath.Join("testdata", recorded, "responses.json"))
	if err != nil {
		t.Fatal(err)
	}
	responses := Parse(t, data).(map[string]any)
	checkCoverage(t, responses)

	var upgraded map[string]string
	for _, start := range []string{"first start", "second start"} {
		server := testkit.Start(t, testkit.Options{Dir: dir})
		for _, path := range slices.Sorted(maps.Keys(responses)) {
			for _, difference := range Differences(responses[path], Plain(t, Get(t, server.Client, path))) {
				t.Errorf("%s: GET %s: %s", start, path, difference)
			}
		}
		server.Stop()

		after := ledger(t, dir)
		if names := slices.Sorted(maps.Keys(after)); !slices.Equal(names, allMigrations) {
			t.Errorf("%s: recorded migrations: %v", start, names)
		}
		for name, appliedAt := range before {
			if after[name] != appliedAt {
				t.Errorf("%s: %s was applied again: %q became %q", start, name, appliedAt, after[name])
			}
		}
		if upgraded != nil && !maps.Equal(upgraded, after) {
			t.Errorf("%s: the ledger changed from %v to %v", start, upgraded, after)
		}
		upgraded = after
	}
	if folders, _ := filepath.Glob(filepath.Join(dir, "storage", "decks", "*", "src")); len(folders) > 0 {
		t.Errorf("folders from before versions are left: %v", folders)
	}
}

// checkCoverage makes sure that the recorded responses include working share
// links: an empty file would compare equal.
func checkCoverage(t *testing.T, responses map[string]any) {
	t.Helper()
	active, versioned := 0, 0
	for path, answer := range responses {
		if fmt.Sprint(answer.(map[string]any)["status"]) != "200" || !strings.HasPrefix(path, "/v/") {
			continue
		}
		switch parts := strings.Split(strings.Trim(path, "/"), "/"); {
		case len(parts) == 2:
			active++
		case len(parts) == 3 && parts[2] == "v1":
			versioned++
		}
	}
	if active == 0 || versioned == 0 {
		t.Fatalf("recorded share links: %d active, %d with a version", active, versioned)
	}
}

// restore builds the stored state in a new folder that has it as storage/.
func restore(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join("testdata", name)
	if err := os.CopyFS(filepath.Join(dir, "storage", "decks"), os.DirFS(filepath.Join(source, "decks"))); err != nil {
		t.Fatal(err)
	}
	decodeFiles(t, filepath.Join(dir, "storage", "decks"))
	script, err := os.ReadFile(filepath.Join(source, "database.sql"))
	if err != nil {
		t.Fatal(err)
	}
	runSQL(t, dir, string(script))
	return dir
}

// decodeFiles replaces every *.base64 file with the file it stands for.
func decodeFiles(t *testing.T, decks string) {
	t.Helper()
	const suffix = ".base64"
	err := filepath.WalkDir(decks, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, suffix) {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
		if err != nil {
			return err
		}
		if err := os.WriteFile(strings.TrimSuffix(path, suffix), content, 0o666); err != nil {
			return err
		}
		return os.Remove(path)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func readAsset(t *testing.T, migration string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testkit.ProjectRoot(t), "internal", "db", "sql", "migrations", "sqlite", migration))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func openDatabase(t *testing.T, dir string) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", filepath.Join(dir, "storage", "mirageglass.db"))
	if err != nil {
		t.Fatal(err)
	}
	return database
}

func runSQL(t *testing.T, dir string, scripts ...string) {
	t.Helper()
	database := openDatabase(t, dir)
	defer database.Close()
	for _, script := range scripts {
		if _, err := database.Exec(script); err != nil {
			t.Fatal(err)
		}
	}
}

// ledger returns when each migration was applied.
func ledger(t *testing.T, dir string) map[string]string {
	t.Helper()
	database := openDatabase(t, dir)
	defer database.Close()
	rows, err := database.Query("SELECT filename, CAST(applied_at AS TEXT) FROM migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	applied := map[string]string{}
	for rows.Next() {
		var name, appliedAt string
		if err := rows.Scan(&name, &appliedAt); err != nil {
			t.Fatal(err)
		}
		applied[name] = appliedAt
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return applied
}
