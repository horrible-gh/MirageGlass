package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
)

// removals records which files the store asked to remove.
type removals []string

func (r *removals) RemoveVersion(deckID string, versionNo int64) {
	*r = append(*r, fmt.Sprintf("%s v%d", deckID, versionNo))
}

func (r *removals) RemoveDeck(deckID string) { *r = append(*r, deckID) }

func claimDeck(t *testing.T, s *Store, deckID, key string) {
	t.Helper()
	if holder, err := s.ClaimDeck(deckID, "Deck "+deckID, key, "", &removals{}); holder != nil || err != nil {
		t.Fatalf("claiming %s: %v, %v", deckID, holder, err)
	}
}

func finish(t *testing.T, s *Store, deckID string, versionNo int64) {
	t.Helper()
	if err := s.FinishVersion(deckID, versionNo, true, nil); err != nil {
		t.Fatal(err)
	}
}

// states lists the versions of a deck as "number status".
func states(t *testing.T, s *Store, deckID string) (list []string) {
	t.Helper()
	versions, err := s.ListVersions(deckID)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range versions {
		list = append(list, fmt.Sprintf("%d %s", version.VersionNo, version.Status))
	}
	return list
}

func TestConcurrentClaimsOfOneKeyCreateOneDeck(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "claims.db")
	stores := []*Store{open(t, filename), open(t, filename)}
	const requests = 12
	holders := make([]*Version, requests)
	errs := make([]error, requests)
	var group sync.WaitGroup
	for index := range requests {
		group.Go(func() {
			holders[index], errs[index] = stores[index%2].ClaimDeck(
				fmt.Sprintf("deck%d", index), "Deck", "same-key", "", &removals{})
		})
	}
	group.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	created := slices.Index(holders, nil)
	for index, holder := range holders {
		if index != created && (holder == nil || holder.DeckID != fmt.Sprintf("deck%d", created)) {
			t.Errorf("request %d got %v", index, holder)
		}
	}
	if order := deckOrder(t, stores[0]); len(order) != 1 {
		t.Errorf("decks %v", order)
	}
}

func TestConcurrentClaimsOfOneDeckGetSeparateNumbers(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "numbers.db")
	stores := []*Store{open(t, filename), open(t, filename)}
	claimDeck(t, stores[0], "deck", "key-1")
	const requests = 12
	numbers := make([]int64, requests)
	errs := make([]error, requests)
	var group sync.WaitGroup
	for index := range requests {
		group.Go(func() {
			numbers[index], _, errs[index] = stores[index%2].ClaimVersion("deck", fmt.Sprintf("other-%d", index), "", &removals{})
		})
	}
	group.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	slices.Sort(numbers)
	for index, number := range numbers {
		if number != int64(index+2) {
			t.Fatalf("numbers %v", numbers)
		}
	}
}

func TestFailedVersionsGiveTheirKeyUpOnce(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "failed.db"))
	claimDeck(t, s, "deck", "key-1")
	finish(t, s, "deck", 1)
	if number, _, err := s.ClaimVersion("deck", "key-2", "", &removals{}); number != 2 || err != nil {
		t.Fatal(number, err)
	}
	reason := "bad"
	if err := s.SetVersionStatus("deck", 2, StatusFailed, &reason); err != nil {
		t.Fatal(err)
	}

	var removed removals
	number, holder, err := s.ClaimVersion("deck", "key-2", "again", &removed)
	if number != 2 || holder != nil || err != nil || !reflect.DeepEqual(removed, removals{"deck v2"}) {
		t.Errorf("first retry: %d, %v, %v, removed %v", number, holder, err, removed)
	}
	// A second retry that also saw the failure must not take the version away.
	removed = nil
	_, holder, err = s.ClaimVersion("deck", "key-2", "", &removed)
	if holder == nil || holder.VersionNo != 2 || holder.Note != "again" || err != nil || removed != nil {
		t.Errorf("second retry: %v, %v, removed %v", holder, err, removed)
	}
	if got := states(t, s, "deck"); !reflect.DeepEqual(got, []string{"1 ready", "2 processing"}) {
		t.Errorf("versions %v", got)
	}
	var missing *NotFoundError
	if _, _, err := s.ClaimVersion("missing", "key-3", "", &removals{}); !errors.As(err, &missing) {
		t.Errorf("missing deck: %v", err)
	}
}

func TestReclaimingAFailedDeckRemovesItOnlyWhenEmpty(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "reclaim.db"))
	claimDeck(t, s, "old", "key-1")
	reason := "bad"
	if err := s.SetVersionStatus("old", 1, StatusFailed, &reason); err != nil {
		t.Fatal(err)
	}
	var removed removals
	if holder, err := s.ClaimDeck("new", "New", "key-1", "", &removed); holder != nil || err != nil {
		t.Fatal(holder, err)
	}
	if !reflect.DeepEqual(removed, removals{"old v1", "old"}) || !reflect.DeepEqual(deckOrder(t, s), []string{"new"}) {
		t.Errorf("removed %v, decks %v", removed, deckOrder(t, s))
	}

	finish(t, s, "new", 1)
	if _, _, err := s.ClaimVersion("new", "key-2", "", &removals{}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetVersionStatus("new", 2, StatusFailed, &reason); err != nil {
		t.Fatal(err)
	}
	removed = nil
	if holder, err := s.ClaimDeck("third", "Third", "key-2", "", &removed); holder != nil || err != nil {
		t.Fatal(holder, err)
	}
	if !reflect.DeepEqual(removed, removals{"new v2"}) || !reflect.DeepEqual(deckOrder(t, s), []string{"third", "new"}) {
		t.Errorf("removed %v, decks %v", removed, deckOrder(t, s))
	}
}

func TestReadyAndActiveChangeTogether(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "finish.db"))
	claimDeck(t, s, "deck", "key-1")
	finish(t, s, "deck", 1)
	if _, _, err := s.ClaimVersion("deck", "key-2", "", &removals{}); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected")
	s.SetCheckpoint(func(name string) error {
		if name == "version_finish.after_ready" {
			return injected
		}
		return nil
	})
	if err := s.FinishVersion("deck", 2, true, nil); !errors.Is(err, injected) {
		t.Fatalf("error %v", err)
	}
	s.SetCheckpoint(nil)
	deck, err := s.GetDeck("deck")
	if err != nil || deck.ActiveVersion == nil || *deck.ActiveVersion != 1 {
		t.Errorf("deck %+v, %v", deck, err)
	}
	if got := states(t, s, "deck"); !reflect.DeepEqual(got, []string{"1 ready", "2 processing"}) {
		t.Errorf("versions %v", got)
	}
	var missing *NotFoundError
	if err := s.FinishVersion("deck", 9, true, nil); !errors.As(err, &missing) {
		t.Errorf("missing version: %v", err)
	}
}

func TestDeletingADeckClosesTheGapInItsGroup(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "delete.db"))
	for _, id := range []string{"a", "b", "c"} {
		claimDeck(t, s, id, "key-"+id)
		finish(t, s, id, 1)
	}
	var removed removals
	for range 2 {
		if err := s.DeleteDeck("b", &removed); err != nil {
			t.Fatal(err)
		}
	}
	if len(states(t, s, "b")) != 0 || removed[0] != "b" {
		t.Errorf("versions %v, removed %v", states(t, s, "b"), removed)
	}
	decks, err := s.ListReady()
	if err != nil {
		t.Fatal(err)
	}
	positions := map[string]int64{}
	for _, deck := range decks {
		positions[deck.ID] = deck.SortOrder
	}
	if !reflect.DeepEqual(positions, map[string]int64{"c": 0, "a": 1}) {
		t.Errorf("positions %v", positions)
	}
}

func TestVersionNoteSurvivesReopening(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "note.db")
	s := open(t, filename)
	claimDeck(t, s, "deck", "key-1")
	finish(t, s, "deck", 1)
	if version, err := s.SetVersionNote("deck", 1, "Saved note"); err != nil || version.Note != "Saved note" {
		t.Fatal(version, err)
	}
	s.db.Close()
	version, err := open(t, filename).GetVersion("deck", 1)
	if err != nil || version == nil || version.Note != "Saved note" || !version.HasThumb || version.ScreensJSON != nil {
		t.Errorf("version %+v, %v", version, err)
	}
	var missing *NotFoundError
	if _, err := open(t, filename).SetVersionNote("deck", 9, ""); !errors.As(err, &missing) {
		t.Errorf("missing version: %v", err)
	}
}
