package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"

	"mirageglass/internal/db"
)

const timestamp = "2026-01-02T03:04:05+00:00"

func open(t *testing.T, filename string) *Store {
	t.Helper()
	database, err := db.Open(filename, os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return New(database)
}

func exec(t *testing.T, s *Store, statement string, args ...any) {
	t.Helper()
	if _, err := s.db.Pool().Exec(statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func addDecks(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	for index, id := range ids {
		if _, err := s.db.Exec("decks.create", id, "Deck "+id, nil, index, timestamp, timestamp); err != nil {
			t.Fatal(err)
		}
	}
}

func deckOrder(t *testing.T, s *Store) (ids []string) {
	t.Helper()
	err := s.db.Snapshot(func(tx *db.Tx) (err error) {
		ids, err = s.deckSiblingIDs(tx, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestTimestampsUseANumericOffset(t *testing.T) {
	if got := NowISO(); !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`).MatchString(got) {
		t.Errorf("NowISO() = %s", got)
	}
	if got := NowISOMicros(); !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}\+00:00$`).MatchString(got) {
		t.Errorf("NowISOMicros() = %s", got)
	}
}

func TestIdentifiers(t *testing.T) {
	if got := NewDeckID(); !regexp.MustCompile(`^[a-z0-9]{8}$`).MatchString(got) || got == NewDeckID() {
		t.Errorf("deck ID %s", got)
	}
	if got := NewGroupID(); !regexp.MustCompile(`^g[a-z0-9]{11}$`).MatchString(got) {
		t.Errorf("group ID %s", got)
	}
}

func TestOrderIsWrittenAndRolledBackAtCheckpoints(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "order.db"))
	addDecks(t, s, "a", "b", "c")
	reorder := func(ids ...string) error {
		return s.write(func(tx *db.Tx) error { return s.writeDeckOrder(tx, ids) })
	}

	injected := errors.New("injected")
	s.SetCheckpoint(func(name string) error {
		if name == "deck_order.after_first" {
			return injected
		}
		return nil
	})
	// "a" already has position 0, so start with another deck.
	if err := reorder("c", "b", "a"); !errors.Is(err, injected) {
		t.Fatalf("error = %v", err)
	}
	if got := deckOrder(t, s); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("order after the rollback: %v", got)
	}
	s.SetCheckpoint(nil)
	if err := reorder("c", "b", "a"); err != nil {
		t.Fatal(err)
	}
	if got := deckOrder(t, s); !reflect.DeepEqual(got, []string{"c", "b", "a"}) {
		t.Errorf("order: %v", got)
	}
}

func TestGroupSiblingsAreScopedToTheParent(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "groups.db"))
	parent := "g1"
	for _, group := range []struct {
		id     string
		parent *string
	}{{"g1", nil}, {"g2", nil}, {"g3", &parent}} {
		if _, err := s.db.Exec("deck_groups.create", group.id, group.id, group.parent, 0, timestamp, timestamp); err != nil {
			t.Fatal(err)
		}
	}
	var top, nested []string
	err := s.write(func(tx *db.Tx) (err error) {
		if err = s.writeGroupOrder(tx, []string{"g2", "g1"}); err != nil {
			return err
		}
		if top, err = s.groupSiblingIDs(tx, nil); err != nil {
			return err
		}
		nested, err = s.groupSiblingIDs(tx, &parent)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(top, []string{"g2", "g1"}) || !reflect.DeepEqual(nested, []string{"g3"}) {
		t.Errorf("top %v, nested %v", top, nested)
	}
}

func TestWritesFromSeparateStoresAreSerialized(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "serialized.db")
	first, second := open(t, filename), open(t, filename)
	addDecks(t, first, "a", "b")

	entered, release := make(chan struct{}), make(chan struct{})
	first.SetCheckpoint(func(string) error {
		close(entered)
		<-release
		return nil
	})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		firstDone <- first.write(func(tx *db.Tx) error { return first.writeDeckOrder(tx, []string{"b", "a"}) })
	}()
	<-entered
	var seen []string
	go func() {
		secondDone <- second.write(func(tx *db.Tx) (err error) {
			seen, err = second.deckSiblingIDs(tx, nil)
			return err
		})
	}()
	select {
	case err := <-secondDone:
		t.Fatalf("the second write did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := errors.Join(<-firstDone, <-secondDone); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, []string{"b", "a"}) {
		t.Errorf("the second write saw %v", seen)
	}
}

func TestDeckMetadataSurvivesReopeningAndKeepsItsPublicShape(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "durable.db")
	s := open(t, filename)
	addDecks(t, s, "ready", "empty")
	exec(t, s, `INSERT INTO deck_versions
		(deck_id,version_no,status,has_thumb,idempotency_key,created_at,updated_at,screens_json,note)
		VALUES ('ready',1,'ready',1,'key',?,?,'[{"key":"a"},{"key":"b"}]','Saved note')`, timestamp, timestamp)
	exec(t, s, "UPDATE decks SET active_version=1, favorite=1, last_viewed_at=? WHERE id='ready'", timestamp)
	s.db.Close()

	s = open(t, filename)
	version, err := s.db.Query("deck_versions.get", "ready", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !version.Next() {
		t.Error("the version is gone")
	}
	version.Close()

	expect := func(what string, value any, want string) {
		t.Helper()
		got, err := json.Marshal(value)
		if err != nil || string(got) != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	deck, err := s.GetDeck("ready")
	if err != nil || deck == nil {
		t.Fatalf("deck %v, %v", deck, err)
	}
	expect("deck", deck.ToPublic(), `{"id":"ready","name":"Deck ready","status":"ready","viewer_url":"/v/ready/",`+
		`"thumb_url":"/thumbs/ready.png","created_at":"`+timestamp+`","updated_at":"`+timestamp+`","version":1,`+
		`"latest_version":1,"group_id":null,"sort_order":0,"favorite":true,"last_viewed_at":"`+timestamp+`"}`)
	library, err := s.GetLibraryDeck("ready")
	if err != nil {
		t.Fatal(err)
	}
	expect("library deck", library, `{"id":"ready","name":"Deck ready","status":"ready","viewer_url":"/v/ready/",`+
		`"thumb_url":"/thumbs/ready.png","active_version":1,"latest_version":1,"total_versions":1,`+
		`"latest_version_at":"`+timestamp+`","created_at":"`+timestamp+`","updated_at":"`+timestamp+`",`+
		`"screen_count":2,"group_id":null,"sort_order":0,"favorite":true,"last_viewed_at":"`+timestamp+`"}`)

	empty, err := s.GetDeck("empty")
	if err != nil || empty == nil {
		t.Fatalf("deck %v, %v", empty, err)
	}
	expect("deck without a version", empty.ToPublic(), `{"id":"empty","name":"Deck empty","status":"processing",`+
		`"viewer_url":"/v/empty/","thumb_url":null,"created_at":"`+timestamp+`","updated_at":"`+timestamp+`",`+
		`"version":null,"latest_version":null,"group_id":null,"sort_order":1,"favorite":false,"last_viewed_at":null}`)
	if notReady, err := s.GetLibraryDeck("empty"); notReady != nil || err != nil {
		t.Errorf("a deck that is not ready is in the library: %v, %v", notReady, err)
	}
	if missing, err := s.GetDeck("missing"); missing != nil || err != nil {
		t.Errorf("missing deck: %v, %v", missing, err)
	}
}
