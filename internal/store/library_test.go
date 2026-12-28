package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"testing"
)

// addReadyDecks adds decks with one ready version to the end of Ungrouped.
func addReadyDecks(t *testing.T, s *Store, ids ...string) {
	t.Helper()
	addDecks(t, s, ids...)
	for _, id := range ids {
		exec(t, s, `INSERT INTO deck_versions (deck_id,version_no,status,idempotency_key,created_at,updated_at)
			VALUES (?,1,'ready',?,?,?)`, id, "key-"+id, timestamp, timestamp)
		exec(t, s, "UPDATE decks SET active_version=1 WHERE id=?", id)
	}
}

func moveTo(t *testing.T, s *Store, groupID string, deckIDs ...string) {
	t.Helper()
	if _, err := s.MoveDecks(deckIDs, &groupID, 0); err != nil {
		t.Fatal(err)
	}
}

// sectionIDs lists the decks of a group, or of Ungrouped for "".
func sectionIDs(t *testing.T, s *Store, groupID string) []string {
	t.Helper()
	library := listLibrary(t, s)
	decks := library.Ungrouped.Decks
	if groupID != "" {
		index := slices.IndexFunc(library.Groups, func(group LibraryGroup) bool { return group.ID == groupID })
		if index < 0 {
			t.Fatalf("group %s is missing", groupID)
		}
		decks = library.Groups[index].Decks
	}
	ids := []string{}
	for _, deck := range decks {
		ids = append(ids, deck.ID)
	}
	return ids
}

func expectSection(t *testing.T, s *Store, groupID string, want ...string) {
	t.Helper()
	if got := sectionIDs(t, s, groupID); !slices.Equal(got, want) {
		t.Errorf("decks in %q: %v, want %v", groupID, got, want)
	}
}

func TestDeckWritesRollBackAtEveryCheckpoint(t *testing.T) {
	source, target := "source", "target"
	for _, item := range []struct {
		name, checkpoint string
		change           func(s *Store) error
	}{
		{"move to another group", "deck_move.after_source", func(s *Store) error {
			_, err := s.MoveDeck("one", &target, 0)
			return err
		}},
		{"move to another group", "deck_move.after_target_membership", func(s *Store) error {
			_, err := s.MoveDeck("one", &target, 0)
			return err
		}},
		{"move within a group", "deck_order.after_first", func(s *Store) error {
			_, err := s.MoveDeck("two", &source, 0)
			return err
		}},
		{"bulk move", "bulk_move.after_sources", func(s *Store) error {
			_, err := s.MoveDecks([]string{"one", "two"}, &target, 0)
			return err
		}},
		{"bulk move", "bulk_move.after_first_membership", func(s *Store) error {
			_, err := s.MoveDecks([]string{"one", "two"}, &target, 0)
			return err
		}},
		{"favorites", "favorites.after_first", func(s *Store) error {
			_, err := s.SetFavorites([]string{"one", "two"}, true)
			return err
		}},
	} {
		t.Run(item.name+" "+item.checkpoint, func(t *testing.T) {
			s := openGroups(t)
			addGroup(t, s, source)
			addGroup(t, s, target)
			addReadyDecks(t, s, "one", "two", "three")
			moveTo(t, s, source, "one", "two", "three")
			before := listLibrary(t, s)

			reached := failWriteAt(s, item.checkpoint)
			if err := item.change(s); !errors.Is(err, errInjectedWrite) || !reached() {
				t.Fatalf("error = %v", err)
			}
			s.SetCheckpoint(nil)
			expectSameLibrary(t, s, before)

			if err := item.change(s); err != nil {
				t.Errorf("without the failure: %v", err)
			}
		})
	}
}

func TestSerializedMovesApplyToTheCurrentState(t *testing.T) {
	first := openGroups(t)
	second := New(first.db)
	left, right := "left", "right"
	addGroup(t, first, left)
	addGroup(t, first, right)
	addReadyDecks(t, first, "a", "b", "c")
	moveTo(t, first, left, "a", "b", "c")

	// The second move sees and keeps the result of the first.
	if _, err := first.MoveDeck("c", &left, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := first.MoveDeck("a", &left, 2); err != nil {
		t.Fatal(err)
	}
	expectSection(t, first, left, "c", "b", "a")

	// The second move arrives while the first is inside its transaction.
	entered, release := holdStoreAt(t, first, "deck_move.after_target_membership")
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := first.MoveDeck("b", &right, 0)
		firstDone <- err
	}()
	awaitResult(t, "the first move", entered)
	go func() {
		_, err := second.MoveDeck("b", nil, 0)
		secondDone <- err
	}()
	expectWaiting(t, secondDone)
	release()
	if err := errors.Join(awaitResult(t, "the first move", firstDone), awaitResult(t, "the second move", secondDone)); err != nil {
		t.Fatal(err)
	}
	first.SetCheckpoint(nil)
	expectSection(t, first, "", "b")
	expectSection(t, first, right)

	if err := first.DeleteGroup(right); err != nil {
		t.Fatal(err)
	}
	var missing *NotFoundError
	if _, err := first.MoveDeck("a", &right, 0); !errors.As(err, &missing) || missing.Entity != "group" {
		t.Errorf("move to a deleted group: %v", err)
	}
}

func TestListingReadsGroupsAndDecksFromOneSnapshot(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "snapshot.db")
	writer := open(t, filename)
	// With a write-ahead log the writer can commit while the reader is open.
	var mode string
	if err := writer.db.Pool().QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q, %v", mode, err)
	}
	reader := New(writer.db)
	addGroup(t, writer, "original")
	addReadyDecks(t, writer, "deck")
	moveTo(t, writer, "original", "deck")
	before := listLibrary(t, reader)

	type result struct {
		library *Library
		err     error
	}
	entered, release := holdStoreAt(t, reader, "library.after_groups")
	done := make(chan result, 1)
	go func() {
		library, err := reader.ListLibrary()
		done <- result{library, err}
	}()
	awaitResult(t, "the listing", entered)
	// Two separate reads would report this deck as ungrouped.
	addGroup(t, writer, "new")
	moveTo(t, writer, "new", "deck")
	release()
	held := awaitResult(t, "the listing", done)
	if held.err != nil {
		t.Fatal(held.err)
	}
	reader.SetCheckpoint(nil)
	if !reflect.DeepEqual(held.library, before) {
		t.Errorf("mixed states: %+v, want %+v", held.library, before)
	}
	expectSection(t, writer, "new", "deck")
	expectSection(t, writer, "original")
	expectSection(t, writer, "")
}

func TestVisitsKeepMicrosecondsAndOtherWritesDoNot(t *testing.T) {
	s := openGroups(t)
	addReadyDecks(t, s, "deck")
	visited, err := s.RecordVisit("deck")
	if err != nil {
		t.Fatal(err)
	}
	if got := visited.Library.LastViewedAt; got == nil ||
		!regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}\+00:00$`).MatchString(*got) {
		t.Errorf("last_viewed_at %v", got)
	}
	if got := visited.Library.UpdatedAt; got != timestamp {
		t.Errorf("a visit changed updated_at to %s", got)
	}
	renamed, err := s.RenameDeck("deck", "New name")
	if err != nil {
		t.Fatal(err)
	}
	if got := renamed.Library.UpdatedAt; got == timestamp ||
		!regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$`).MatchString(got) {
		t.Errorf("updated_at %s", got)
	}
}

func TestInvalidSelectionsAreRefused(t *testing.T) {
	s := openGroups(t)
	addReadyDecks(t, s, "deck")
	for name, change := range map[string]func() error{
		"empty move":     func() error { _, err := s.MoveDecks(nil, nil, 0); return err },
		"repeated deck":  func() error { _, err := s.MoveDecks([]string{"deck", "deck"}, nil, 0); return err },
		"negative index": func() error { _, err := s.MoveDecks([]string{"deck"}, nil, -1); return err },
		"empty favorite": func() error { _, err := s.SetFavorites(nil, true); return err },
	} {
		if change() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
