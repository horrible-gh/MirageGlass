package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"mirageglass/internal/db"
)

const resultTimeout = 5 * time.Second

func openGroups(t *testing.T) *Store {
	t.Helper()
	return open(t, filepath.Join(t.TempDir(), "mirageglass.db"))
}

// addGroup creates a group whose ID and name are equal.
func addGroup(t *testing.T, s *Store, id string, parent ...string) {
	t.Helper()
	var parentID *string
	if len(parent) > 0 {
		parentID = &parent[0]
	}
	if _, err := s.CreateGroup(id, id, parentID); err != nil {
		t.Fatal(err)
	}
}

func listLibrary(t *testing.T, s *Store) *Library {
	t.Helper()
	library, err := s.ListLibrary()
	if err != nil {
		t.Fatal(err)
	}
	return library
}

func expectSameLibrary(t *testing.T, s *Store, want *Library) {
	t.Helper()
	if got := listLibrary(t, s); !reflect.DeepEqual(got, want) {
		t.Errorf("library:\n got %+v\nwant %+v", got, want)
	}
}

func parentOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	group, err := findGroup(s.db, id)
	if err != nil {
		t.Fatal(err)
	}
	if group.ParentID == nil {
		return ""
	}
	return *group.ParentID
}

func expectConflict(t *testing.T, err error, code string) {
	t.Helper()
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Code != code {
		t.Errorf("error %v, want %s", err, code)
	}
}

var errInjectedWrite = errors.New("injected failure")

// failWriteAt makes writes fail at one checkpoint and reports whether they got there.
func failWriteAt(s *Store, checkpoint string) (reached func() bool) {
	hit := false
	s.SetCheckpoint(func(name string) error {
		if name == checkpoint {
			hit = true
			return errInjectedWrite
		}
		return nil
	})
	return func() bool { return hit }
}

// holdStoreAt stops a store at one checkpoint until release is called.
func holdStoreAt(t *testing.T, s *Store, checkpoint string) (entered <-chan struct{}, release func()) {
	t.Helper()
	reached, released := make(chan struct{}), make(chan struct{})
	s.SetCheckpoint(func(name string) error {
		if name != checkpoint {
			return nil
		}
		close(reached)
		<-released
		return nil
	})
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	return reached, release
}

func awaitResult[T any](t *testing.T, what string, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(resultTimeout):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// expectWaiting fails when a write finishes although another one is held.
func expectWaiting(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the second write did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLegacyDuplicateGroupNamesStayUsable(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "legacy.db")
	s := open(t, filename)
	for id, order := range map[string]int{"legacy-a": 7, "legacy-b": 3} {
		if _, err := s.db.Exec("deck_groups.create", id, "Legacy", nil, order, timestamp, timestamp); err != nil {
			t.Fatal(err)
		}
	}
	addDecks(t, s, "legacy-deck")
	exec(t, s, "UPDATE decks SET group_id='legacy-a', sort_order=4")

	if group, err := s.RenameGroup("legacy-a", "Legacy"); err != nil || group.ID != "legacy-a" {
		t.Errorf("unchanged name: %+v, %v", group, err)
	}
	if group, err := s.MoveGroup("legacy-b", 0, nil); err != nil || group.ParentID != nil {
		t.Errorf("move within the top level: %+v, %v", group, err)
	}
	_, err := s.CreateGroup("legacy-new", "Legacy", nil)
	expectConflict(t, err, "duplicate_group_name")
	addGroup(t, s, "new-parent")
	parent := "new-parent"
	if _, err := s.MoveGroup("legacy-a", 0, &parent); err != nil {
		t.Fatal(err)
	}

	before := listLibrary(t, s)
	s.db.Close()
	s = open(t, filename)
	expectSameLibrary(t, s, before)
	if deck, err := s.GetDeck("legacy-deck"); err != nil || deck.GroupID == nil || *deck.GroupID != "legacy-a" {
		t.Errorf("deck %+v, %v", deck, err)
	}
}

func TestReparentRollsBackParentAndBothSiblingOrders(t *testing.T) {
	for _, checkpoint := range []string{"group_move.after_source", "group_move.after_parent", "group_order.after_first"} {
		t.Run(checkpoint, func(t *testing.T) {
			s := openGroups(t)
			addGroup(t, s, "source")
			addGroup(t, s, "target")
			addGroup(t, s, "moving", "source")
			addGroup(t, s, "remaining", "source")
			addGroup(t, s, "destination sibling", "target")
			addGroup(t, s, "descendant", "moving")
			// Leave a gap, so that writing the source order changes a row.
			exec(t, s, "UPDATE deck_groups SET sort_order=5 WHERE id='remaining'")
			before := listLibrary(t, s)

			reached := failWriteAt(s, checkpoint)
			target := "target"
			if _, err := s.MoveGroup("moving", 0, &target); !errors.Is(err, errInjectedWrite) || !reached() {
				t.Fatalf("error = %v", err)
			}
			s.SetCheckpoint(nil)
			expectSameLibrary(t, s, before)
		})
	}
}

func TestGroupDeletionRollsBack(t *testing.T) {
	s := openGroups(t)
	addGroup(t, s, "kept")
	addGroup(t, s, "deleted")
	before := listLibrary(t, s)

	reached := failWriteAt(s, "group_delete.after_delete")
	if err := s.DeleteGroup("deleted"); !errors.Is(err, errInjectedWrite) || !reached() {
		t.Fatalf("error = %v", err)
	}
	s.SetCheckpoint(nil)
	expectSameLibrary(t, s, before)

	if err := s.DeleteGroup("deleted"); err != nil {
		t.Fatal(err)
	}
	groups := listLibrary(t, s).Groups
	if len(groups) != 1 || groups[0].ID != "kept" || groups[0].SortOrder != 0 {
		t.Errorf("groups after the deletion: %+v", groups)
	}
}

func TestReciprocalMovesAreCheckedAgainAfterTheFirstCommit(t *testing.T) {
	first := openGroups(t)
	second := New(first.db)
	addGroup(t, first, "left")
	addGroup(t, first, "right")
	left, right := "left", "right"

	entered, release := holdStoreAt(t, first, "group_move.after_parent")
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := first.MoveGroup("left", 0, &right)
		firstDone <- err
	}()
	awaitResult(t, "the first move", entered)
	go func() {
		_, err := second.MoveGroup("right", 0, &left)
		secondDone <- err
	}()
	expectWaiting(t, secondDone)
	release()
	if err := awaitResult(t, "the first move", firstDone); err != nil {
		t.Fatal(err)
	}
	expectConflict(t, awaitResult(t, "the second move", secondDone), "group_cycle")
	if got := []string{parentOf(t, first, "left"), parentOf(t, first, "right")}; !slices.Equal(got, []string{"right", ""}) {
		t.Errorf("parents of left and right: %q", got)
	}
}

func TestConcurrentCreationKeepsNamesUnique(t *testing.T) {
	s := openGroups(t)
	addGroup(t, s, "parent")
	parent := "parent"

	start, done := make(chan struct{}), make(chan error, 2)
	for _, id := range []string{"name-a", "name-b"} {
		go func() {
			<-start
			_, err := New(s.db).CreateGroup(id, "Only one", &parent)
			done <- err
		}()
	}
	close(start)
	results := []error{awaitResult(t, "a creation", done), awaitResult(t, "a creation", done)}
	if results[0] != nil {
		slices.Reverse(results)
	}
	if results[0] != nil {
		t.Fatalf("no group was created: %v", results)
	}
	expectConflict(t, results[1], "duplicate_group_name")

	var siblings []string
	err := s.db.Snapshot(func(tx *db.Tx) (err error) {
		siblings, err = s.groupSiblingIDs(tx, &parent)
		return err
	})
	if err != nil || len(siblings) != 1 {
		t.Errorf("siblings %v, %v", siblings, err)
	}
}
