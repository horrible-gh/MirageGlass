package store

import (
	"database/sql"
	"errors"
	"slices"

	"mirageglass/internal/db"
)

// Library is every group and every ready deck in display order.
type Library struct {
	Groups    []LibraryGroup `json:"groups"`
	Ungrouped Ungrouped      `json:"ungrouped"`
}

// LibraryGroup is a group with the ready decks directly inside it.
type LibraryGroup struct {
	Group
	Decks []PublicLibraryDeck `json:"decks"`
}

// Ungrouped holds the ready decks without a group.
type Ungrouped struct {
	Name  string              `json:"name"`
	Decks []PublicLibraryDeck `json:"decks"`
}

// DeckState is a deck after a write. Library is nil when the deck is not ready.
type DeckState struct {
	Library *PublicLibraryDeck
	Deck    *Deck
}

// --- helpers -----------------------------------------------------------------

// sameScope compares two group IDs, where nil means no group.
func sameScope(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func withoutIDs(ids []string, removed ...string) []string {
	excluded := make(map[string]bool, len(removed))
	for _, id := range removed {
		excluded[id] = true
	}
	return slices.DeleteFunc(ids, func(id string) bool { return excluded[id] })
}

// insertIDs clamps the index to the list and returns the position it used.
func insertIDs(ids []string, index int, added ...string) ([]string, int) {
	index = max(0, min(index, len(ids)))
	return slices.Insert(ids, index, added...), index
}

// deckScope returns the group of a deck, or a NotFoundError without the deck.
func deckScope(tx *db.Tx, deckID string) (*string, error) {
	var id string
	var groupID *string
	var order int64
	err := tx.QueryRow("decks.get_organization", deckID).Scan(&id, &groupID, &order)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &NotFoundError{Entity: "deck"}
	}
	return groupID, err
}

func requireTargetGroup(tx *db.Tx, groupID *string) error {
	if groupID == nil {
		return nil
	}
	_, err := findGroup(tx, *groupID)
	return err
}

// updateDeck runs a statement that must change exactly one deck.
func updateDeck(tx *db.Tx, statement string, args ...any) error {
	result, err := tx.Exec(statement, args...)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return &NotFoundError{Entity: "deck"}
	}
	return nil
}

// changeDeck runs a write and returns the deck as that write left it.
func (s *Store) changeDeck(deckID string, change func(tx *db.Tx) error) (*DeckState, error) {
	state := &DeckState{}
	err := s.write(change, func() (err error) {
		if state.Library, err = s.GetLibraryDeck(deckID); err != nil {
			return err
		}
		if state.Deck, err = s.GetDeck(deckID); err == nil && state.Deck == nil {
			return &NotFoundError{Entity: "deck"}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

// changeLibrary runs a write and returns the library as that write left it.
func (s *Store) changeLibrary(change func(tx *db.Tx) error) (*Library, error) {
	var library *Library
	err := s.write(change, func() (err error) {
		library, err = s.ListLibrary()
		return err
	})
	if err != nil {
		return nil, err
	}
	return library, nil
}

func requireSelection(deckIDs []string) error {
	seen := make(map[string]bool, len(deckIDs))
	for _, id := range deckIDs {
		seen[id] = true
	}
	if len(deckIDs) == 0 || len(seen) != len(deckIDs) {
		return errors.New("expected a nonempty selection of unique deck IDs")
	}
	return nil
}

// --- listing -----------------------------------------------------------------

// ListLibrary reads groups and decks from one snapshot. With separate reads, a
// deck moved into a new group in between would look ungrouped.
func (s *Store) ListLibrary() (*Library, error) {
	library := &Library{
		Groups:    []LibraryGroup{},
		Ungrouped: Ungrouped{Name: "Ungrouped", Decks: []PublicLibraryDeck{}},
	}
	var decks []PublicLibraryDeck
	err := s.db.Snapshot(func(tx *db.Tx) (err error) {
		if library.Groups, err = listGroups(tx); err != nil {
			return err
		}
		if err := s.reach("library.after_groups"); err != nil {
			return err
		}
		decks, err = listReadyDecks(tx)
		return err
	})
	if err != nil {
		return nil, err
	}

	positions := make(map[string]int, len(library.Groups))
	for index, group := range library.Groups {
		positions[group.ID] = index
	}
	for _, deck := range decks {
		if deck.GroupID != nil {
			if index, ok := positions[*deck.GroupID]; ok {
				library.Groups[index].Decks = append(library.Groups[index].Decks, deck)
				continue
			}
			deck.GroupID = nil
		}
		library.Ungrouped.Decks = append(library.Ungrouped.Decks, deck)
	}
	return library, nil
}

func listGroups(tx *db.Tx) ([]LibraryGroup, error) {
	rows, err := tx.Query("deck_groups.list_ordered")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []LibraryGroup{}
	for rows.Next() {
		group, err := scanGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, LibraryGroup{Group: *group, Decks: []PublicLibraryDeck{}})
	}
	return groups, rows.Err()
}

func listReadyDecks(tx *db.Tx) ([]PublicLibraryDeck, error) {
	rows, err := tx.Query("library.list_ready_decks")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var decks []PublicLibraryDeck
	for rows.Next() {
		deck, err := scanLibraryDeck(rows)
		if err != nil {
			return nil, err
		}
		decks = append(decks, deck.ToPublic())
	}
	return decks, rows.Err()
}

// --- deck organization ---------------------------------------------------------

// RenameDeck changes the name of a deck.
func (s *Store) RenameDeck(deckID, name string) (*DeckState, error) {
	return s.changeDeck(deckID, func(tx *db.Tx) error {
		return updateDeck(tx, "decks.update_name", name, NowISO(), deckID)
	})
}

// MoveDeck places a deck in a group, or outside all groups when groupID is nil.
// The index counts the other decks there and is clamped.
func (s *Store) MoveDeck(deckID string, groupID *string, index int) (*DeckState, error) {
	return s.changeDeck(deckID, func(tx *db.Tx) error {
		sourceID, err := deckScope(tx, deckID)
		if err != nil {
			return err
		}
		if err := requireTargetGroup(tx, groupID); err != nil {
			return err
		}
		source, err := s.deckSiblingIDs(tx, sourceID)
		if err != nil {
			return err
		}
		source = withoutIDs(source, deckID)
		if sameScope(sourceID, groupID) {
			ordered, _ := insertIDs(source, index, deckID)
			return s.writeDeckOrder(tx, ordered)
		}

		target, err := s.deckSiblingIDs(tx, groupID)
		if err != nil {
			return err
		}
		target, position := insertIDs(target, index, deckID)
		if err := s.writeDeckOrder(tx, source); err != nil {
			return err
		}
		if err := s.reach("deck_move.after_source"); err != nil {
			return err
		}
		if _, err := tx.Exec("decks.set_membership", groupID, position, NowISO(), deckID); err != nil {
			return err
		}
		if err := s.reach("deck_move.after_target_membership"); err != nil {
			return err
		}
		return s.writeDeckOrder(tx, target)
	})
}

// MoveDecks moves a selection, possibly from several groups, and keeps its
// order. The index counts the decks of the target that are not selected, so a
// repeated request changes nothing.
func (s *Store) MoveDecks(deckIDs []string, groupID *string, index int) (*Library, error) {
	if err := requireSelection(deckIDs); err != nil {
		return nil, err
	}
	if index < 0 {
		return nil, errors.New("expected a nonnegative index")
	}
	return s.changeLibrary(func(tx *db.Tx) error {
		// Check the entire selection before changing any row.
		if err := requireTargetGroup(tx, groupID); err != nil {
			return err
		}
		scopes := make([]*string, len(deckIDs))
		for offset, deckID := range deckIDs {
			var err error
			if scopes[offset], err = deckScope(tx, deckID); err != nil {
				return err
			}
		}

		target, err := s.deckSiblingIDs(tx, groupID)
		if err != nil {
			return err
		}
		target, position := insertIDs(withoutIDs(target, deckIDs...), index, deckIDs...)
		for offset, scope := range scopes {
			written := slices.ContainsFunc(scopes[:offset], func(earlier *string) bool {
				return sameScope(earlier, scope)
			})
			if written || sameScope(scope, groupID) {
				continue
			}
			remaining, err := s.deckSiblingIDs(tx, scope)
			if err != nil {
				return err
			}
			if err := s.writeDeckOrder(tx, withoutIDs(remaining, deckIDs...)); err != nil {
				return err
			}
		}
		if err := s.reach("bulk_move.after_sources"); err != nil {
			return err
		}

		timestamp := NowISO()
		for offset, deckID := range deckIDs {
			if !sameScope(scopes[offset], groupID) {
				if _, err := tx.Exec("decks.set_membership", groupID, position+offset, timestamp, deckID); err != nil {
					return err
				}
			}
			if offset == 0 {
				if err := s.reach("bulk_move.after_first_membership"); err != nil {
					return err
				}
			}
		}
		return s.writeDeckOrder(tx, target)
	})
}

// SetFavorites gives all selected decks the same value. It leaves updated_at
// alone, because the content did not change.
func (s *Store) SetFavorites(deckIDs []string, favorite bool) (*Library, error) {
	if err := requireSelection(deckIDs); err != nil {
		return nil, err
	}
	return s.changeLibrary(func(tx *db.Tx) error { return s.writeFavorites(tx, deckIDs, favorite) })
}

// SetFavorite is SetFavorites for one deck.
func (s *Store) SetFavorite(deckID string, favorite bool) (*DeckState, error) {
	return s.changeDeck(deckID, func(tx *db.Tx) error {
		return s.writeFavorites(tx, []string{deckID}, favorite)
	})
}

func (s *Store) writeFavorites(tx *db.Tx, deckIDs []string, favorite bool) error {
	for _, deckID := range deckIDs {
		if _, err := deckScope(tx, deckID); err != nil {
			return err
		}
	}
	value := 0
	if favorite {
		value = 1
	}
	for index, deckID := range deckIDs {
		if _, err := tx.Exec("decks.set_favorite", value, deckID); err != nil {
			return err
		}
		if index == 0 {
			if err := s.reach("favorites.after_first"); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecordVisit stores the current time as the last visit of a deck.
func (s *Store) RecordVisit(deckID string) (*DeckState, error) {
	return s.changeDeck(deckID, func(tx *db.Tx) error {
		return updateDeck(tx, "decks.record_visit", NowISOMicros(), deckID)
	})
}
