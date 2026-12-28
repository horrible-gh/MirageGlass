package store

import (
	"database/sql"
	"errors"

	"mirageglass/internal/db"
)

// The states of a version.
const (
	StatusProcessing = "processing"
	StatusReady      = "ready"
	StatusFailed     = "failed"
)

// Version is a row of deck_versions.
type Version struct {
	DeckID         string
	VersionNo      int64
	Status         string
	HasThumb       bool
	IdempotencyKey string
	ErrorMessage   *string
	CreatedAt      string
	UpdatedAt      string
	ScreensJSON    *string
	Note           string
}

// FileRemover deletes stored files. It runs inside the transaction that deletes
// the matching rows: until the commit nobody else can claim the same version
// number, so it never meets the files of a newer upload.
type FileRemover interface {
	RemoveVersion(deckID string, versionNo int64)
	RemoveDeck(deckID string)
}

// scanVersion reads "SELECT *": the columns of migration 002 followed by those
// that 003 and 005 append. It returns nil when there is no row.
func scanVersion(row scanner) (*Version, error) {
	var version Version
	err := row.Scan(
		&version.DeckID, &version.VersionNo, &version.Status, &version.HasThumb,
		&version.IdempotencyKey, &version.ErrorMessage, &version.CreatedAt,
		&version.UpdatedAt, &version.ScreensJSON, &version.Note,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}

// --- reads -------------------------------------------------------------------

// ListReady returns the ready decks, newest first and independent of the
// library order.
func (s *Store) ListReady() ([]*Deck, error) {
	rows, err := s.db.Query("decks.list_ready_latest")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var decks []*Deck
	for rows.Next() {
		deck, err := scanDeck(rows)
		if err != nil {
			return nil, err
		}
		decks = append(decks, deck)
	}
	return decks, rows.Err()
}

// GetVersion returns nil when the version does not exist.
func (s *Store) GetVersion(deckID string, versionNo int64) (*Version, error) {
	return scanVersion(s.db.QueryRow("deck_versions.get", deckID, versionNo))
}

// GetVersionByIdempotencyKey returns nil when no version holds the key.
func (s *Store) GetVersionByIdempotencyKey(key string) (*Version, error) {
	return scanVersion(s.db.QueryRow("deck_versions.get_by_idempotency_key", key))
}

// ListVersions returns the versions of a deck in number order.
func (s *Store) ListVersions(deckID string) ([]*Version, error) {
	rows, err := s.db.Query("deck_versions.list_by_deck", deckID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var versions []*Version
	for rows.Next() {
		version, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

// --- claims --------------------------------------------------------------------

// ClaimDeck creates a deck together with its processing version 1. When another
// version already holds the key it creates nothing and returns that version. A
// failed version gives its key up, and its deck goes too once it is empty.
func (s *Store) ClaimDeck(deckID, name, key, note string, files FileRemover) (*Version, error) {
	var holder *Version
	err := s.write(func(tx *db.Tx) (err error) {
		var failedDeck string
		if holder, failedDeck, err = s.releaseKey(tx, key, files); err != nil || holder != nil {
			return err
		}
		if failedDeck != "" {
			last, err := maxVersion(tx, failedDeck)
			if err != nil {
				return err
			}
			if last == 0 {
				files.RemoveDeck(failedDeck)
				if err := s.deleteDeck(tx, failedDeck); err != nil {
					return err
				}
			}
		}
		if err := s.createDeck(tx, deckID, name); err != nil {
			return err
		}
		return createVersion(tx, deckID, 1, key, note)
	})
	return holder, err
}

// ClaimVersion adds a processing version with the next number of the deck. When
// another version already holds the key it returns that version instead.
func (s *Store) ClaimVersion(deckID, key, note string, files FileRemover) (int64, *Version, error) {
	var versionNo int64
	var holder *Version
	err := s.write(func(tx *db.Tx) (err error) {
		if _, found, err := groupOfDeck(tx, deckID); err != nil {
			return err
		} else if !found {
			return &NotFoundError{"deck"}
		}
		if holder, _, err = s.releaseKey(tx, key, files); err != nil || holder != nil {
			return err
		}
		last, err := maxVersion(tx, deckID)
		if err != nil {
			return err
		}
		versionNo = last + 1
		return createVersion(tx, deckID, versionNo, key, note)
	})
	return versionNo, holder, err
}

// releaseKey returns the version that keeps the key. A failed version does not
// keep it: that version is deleted and the ID of its deck is returned.
func (s *Store) releaseKey(tx *db.Tx, key string, files FileRemover) (holder *Version, failedDeck string, err error) {
	version, err := scanVersion(tx.QueryRow("deck_versions.get_by_idempotency_key", key))
	if err != nil || version == nil {
		return nil, "", err
	}
	if version.Status != StatusFailed {
		return version, "", nil
	}
	files.RemoveVersion(version.DeckID, version.VersionNo)
	_, err = tx.Exec("deck_versions.delete_one", version.DeckID, version.VersionNo)
	return nil, version.DeckID, err
}

// maxVersion returns 0 for a deck without versions.
func maxVersion(tx *db.Tx, deckID string) (int64, error) {
	var number sql.NullInt64
	err := tx.QueryRow("deck_versions.max_version", deckID).Scan(&number)
	return number.Int64, err
}

func createVersion(tx *db.Tx, deckID string, versionNo int64, key, note string) error {
	now := NowISO()
	_, err := tx.Exec("deck_versions.create", deckID, versionNo, key, now, now, note)
	return err
}

// createDeck adds a deck at the front of the decks without a group.
func (s *Store) createDeck(tx *db.Tx, deckID, name string) error {
	siblings, err := s.deckSiblingIDs(tx, nil)
	if err != nil {
		return err
	}
	now := NowISO()
	if _, err := tx.Exec("decks.create", deckID, name, nil, 0, now, now); err != nil {
		return err
	}
	return s.writeDeckOrder(tx, append([]string{deckID}, siblings...))
}

// --- version writes ----------------------------------------------------------------

// FinishVersion marks a processed version as ready and then makes it the active
// one, in a single transaction. A nil screensJSON means no manifest.
func (s *Store) FinishVersion(deckID string, versionNo int64, hasThumb bool, screensJSON *string) error {
	return s.write(func(tx *db.Tx) error {
		now := NowISO()
		if _, err := tx.Exec("deck_versions.update_thumb", hasThumb, now, deckID, versionNo); err != nil {
			return err
		}
		if screensJSON != nil {
			if _, err := tx.Exec("deck_versions.update_screens", *screensJSON, now, deckID, versionNo); err != nil {
				return err
			}
		}
		if err := setStatus(tx, deckID, versionNo, StatusReady, nil); err != nil {
			return err
		}
		if err := s.reach("version_finish.after_ready"); err != nil {
			return err
		}
		_, err := tx.Exec("decks.set_active", versionNo, now, deckID)
		return err
	})
}

// SetVersionStatus stores a state and, for a failed version, its reason.
func (s *Store) SetVersionStatus(deckID string, versionNo int64, status string, reason *string) error {
	return s.write(func(tx *db.Tx) error { return setStatus(tx, deckID, versionNo, status, reason) })
}

func setStatus(tx *db.Tx, deckID string, versionNo int64, status string, reason *string) error {
	result, err := tx.Exec("deck_versions.update_status", status, reason, NowISO(), deckID, versionNo)
	return versionUpdated(result, err)
}

// versionUpdated turns an update that matched no version into a NotFoundError.
func versionUpdated(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return &NotFoundError{"version"}
	}
	return err
}

// SetVersionNote returns the changed version.
func (s *Store) SetVersionNote(deckID string, versionNo int64, note string) (version *Version, err error) {
	err = s.write(func(tx *db.Tx) error {
		result, err := tx.Exec("deck_versions.update_note", note, NowISO(), deckID, versionNo)
		if err := versionUpdated(result, err); err != nil {
			return err
		}
		version, err = scanVersion(tx.QueryRow("deck_versions.get", deckID, versionNo))
		return err
	})
	return version, err
}

// SetActive makes a version the one that the shared link serves.
func (s *Store) SetActive(deckID string, versionNo int64) error {
	return s.write(func(tx *db.Tx) error {
		_, err := tx.Exec("decks.set_active", versionNo, NowISO(), deckID)
		return err
	})
}

// --- delete ----------------------------------------------------------------------

// DeleteDeck removes a deck with its versions and files. A deck that does not
// exist is not an error.
func (s *Store) DeleteDeck(deckID string, files FileRemover) error {
	return s.write(func(tx *db.Tx) error {
		// Files first: a row that is already gone would orphan them.
		files.RemoveDeck(deckID)
		return s.deleteDeck(tx, deckID)
	})
}

func (s *Store) deleteDeck(tx *db.Tx, deckID string) error {
	groupID, found, err := groupOfDeck(tx, deckID)
	if err != nil || !found {
		return err
	}
	// Foreign keys are off, so the versions are deleted explicitly.
	for _, statement := range []string{"decks.delete", "deck_versions.delete_by_deck"} {
		if _, err := tx.Exec(statement, deckID); err != nil {
			return err
		}
	}
	remaining, err := s.deckSiblingIDs(tx, groupID)
	if err != nil {
		return err
	}
	return s.writeDeckOrder(tx, remaining)
}

// groupOfDeck returns the group of a deck and whether the deck exists.
func groupOfDeck(tx *db.Tx, deckID string) (groupID *string, found bool, err error) {
	var id string
	var order int64
	err = tx.QueryRow("decks.get_organization", deckID).Scan(&id, &groupID, &order)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return groupID, err == nil, err
}
