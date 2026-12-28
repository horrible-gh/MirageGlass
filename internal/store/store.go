// Package store reads and writes decks, versions and groups.
//
// This file holds what every part of the store shares. All SQL stays in
// queries.json. Organization writes take a process lock and a BEGIN IMMEDIATE
// transaction: the transaction makes them atomic, and the lock applies
// concurrent requests in a definite order.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"mirageglass/internal/db"
)

const (
	idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

	// The numeric offset, never "Z": stored timestamps are sorted as text.
	secondsLayout = "2006-01-02T15:04:05-07:00"
	microsLayout  = "2006-01-02T15:04:05.000000-07:00"
)

// organizationLock is shared by every Store in the process.
var organizationLock sync.Mutex

// NotFoundError names the kind of record that is missing, such as "deck".
type NotFoundError struct{ Entity string }

func (e *NotFoundError) Error() string { return e.Entity + " not found" }

// ConflictError is a write the current organization does not allow.
type ConflictError struct{ Code, Message string }

func (e *ConflictError) Error() string { return e.Message }

// NowISO returns the UTC form used by database timestamps.
func NowISO() string { return time.Now().UTC().Format(secondsLayout) }

// NowISOMicros is NowISO with microseconds, used for visit times.
func NowISOMicros() string { return time.Now().UTC().Format(microsLayout) }

func randomID(length int) string {
	id := make([]byte, length)
	limit := big.NewInt(int64(len(idAlphabet)))
	for index := range id {
		choice, err := rand.Int(rand.Reader, limit)
		if err != nil {
			panic(err)
		}
		id[index] = idAlphabet[choice.Int64()]
	}
	return string(id)
}

// NewDeckID returns a compact URL-safe random identifier.
func NewDeckID() string { return randomID(8) }

// NewGroupID returns a random group identifier.
func NewGroupID() string { return "g" + randomID(11) }

// Store gives access to one database.
type Store struct {
	db         *db.DB
	checkpoint atomic.Pointer[func(name string) error]
}

// New wraps an open database.
func New(database *db.DB) *Store { return &Store{db: database} }

// DB returns the underlying database.
func (s *Store) DB() *db.DB { return s.db }

// SetCheckpoint installs a function called at named points inside write
// transactions. Rollback tests return an error from it; nil removes it.
func (s *Store) SetCheckpoint(hook func(name string) error) {
	if hook == nil {
		s.checkpoint.Store(nil)
		return
	}
	s.checkpoint.Store(&hook)
}

// reach reports a named point to the checkpoint, if one is installed.
func (s *Store) reach(name string) error {
	if hook := s.checkpoint.Load(); hook != nil {
		return (*hook)(name)
	}
	return nil
}

// write runs a change under the process lock in a BEGIN IMMEDIATE transaction.
// The optional functions run after the commit with the lock still held, so they
// read the state this change produced. The lock is not reentrant.
func (s *Store) write(change func(tx *db.Tx) error, afterCommit ...func() error) error {
	organizationLock.Lock()
	defer organizationLock.Unlock()
	if err := s.db.Immediate(change); err != nil {
		return err
	}
	for _, read := range afterCommit {
		if err := read(); err != nil {
			return err
		}
	}
	return nil
}

// deckSiblingIDs lists the decks of a group in order. A nil group means the
// decks without one.
func (s *Store) deckSiblingIDs(tx *db.Tx, groupID *string) ([]string, error) {
	rows, err := tx.Query("organization.list_deck_siblings", groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		var order int64
		if err := rows.Scan(&id, &order); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// groupSiblingIDs lists the groups under a parent in order. A nil parent means
// the top level.
func (s *Store) groupSiblingIDs(tx *db.Tx, parentID *string) ([]string, error) {
	rows, err := tx.Query("deck_groups.list_siblings", parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) writeDeckOrder(tx *db.Tx, deckIDs []string) error {
	return s.writeOrder(tx, "decks.update_order", "deck_order.after_first", deckIDs)
}

func (s *Store) writeGroupOrder(tx *db.Tx, groupIDs []string) error {
	return s.writeOrder(tx, "deck_groups.update_order", "group_order.after_first", groupIDs)
}

func (s *Store) writeOrder(tx *db.Tx, statement, checkpoint string, ids []string) error {
	for index, id := range ids {
		if _, err := tx.Exec(statement, index, id); err != nil {
			return err
		}
		if index == 0 {
			if err := s.reach(checkpoint); err != nil {
				return err
			}
		}
	}
	return nil
}

// Deck is a row of decks.get_by_id or decks.list_ready_latest. The active
// fields are nil when the deck has no active version.
type Deck struct {
	ID             string
	Name           string
	ActiveVersion  *int64
	GroupID        *string
	SortOrder      int64
	CreatedAt      string
	UpdatedAt      string
	Favorite       bool
	LastViewedAt   *string
	ActiveStatus   *string
	ActiveHasThumb bool
	LatestVersion  *int64
}

// LibraryDeck is a row of the library.* queries, which return ready decks only.
type LibraryDeck struct {
	Deck
	ActiveScreensJSON *string
	TotalVersions     int64
	LatestVersionAt   *string
}

// scanner is implemented by *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanDeck(row scanner) (*Deck, error) {
	var deck Deck
	var hasThumb sql.NullBool
	err := row.Scan(
		&deck.ID, &deck.Name, &deck.ActiveVersion, &deck.GroupID, &deck.SortOrder,
		&deck.CreatedAt, &deck.UpdatedAt, &deck.Favorite, &deck.LastViewedAt,
		&deck.ActiveStatus, &hasThumb, &deck.LatestVersion,
	)
	deck.ActiveHasThumb = hasThumb.Bool
	return &deck, err
}

func scanLibraryDeck(row scanner) (*LibraryDeck, error) {
	var deck LibraryDeck
	err := row.Scan(
		&deck.ID, &deck.Name, &deck.ActiveVersion, &deck.GroupID, &deck.SortOrder,
		&deck.CreatedAt, &deck.UpdatedAt, &deck.Favorite, &deck.LastViewedAt,
		&deck.ActiveStatus, &deck.ActiveHasThumb, &deck.ActiveScreensJSON,
		&deck.LatestVersion, &deck.TotalVersions, &deck.LatestVersionAt,
	)
	return &deck, err
}

// GetDeck returns nil when the deck does not exist.
func (s *Store) GetDeck(deckID string) (*Deck, error) {
	deck, err := scanDeck(s.db.QueryRow("decks.get_by_id", deckID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return deck, nil
}

// GetLibraryDeck returns nil when the deck does not exist or is not ready.
func (s *Store) GetLibraryDeck(deckID string) (*PublicLibraryDeck, error) {
	deck, err := scanLibraryDeck(s.db.QueryRow("library.get_ready_deck", deckID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	public := deck.ToPublic()
	return &public, nil
}

// PublicDeck is the deck shape of /api/v1/decks.
type PublicDeck struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Status        string  `json:"status"`
	ViewerURL     string  `json:"viewer_url"`
	ThumbURL      *string `json:"thumb_url"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
	Version       *int64  `json:"version"`
	LatestVersion *int64  `json:"latest_version"`
	GroupID       *string `json:"group_id"`
	SortOrder     int64   `json:"sort_order"`
	Favorite      bool    `json:"favorite"`
	LastViewedAt  *string `json:"last_viewed_at"`
}

// PublicLibraryDeck is the deck shape of /api/v1/library.
type PublicLibraryDeck struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Status          string  `json:"status"`
	ViewerURL       string  `json:"viewer_url"`
	ThumbURL        *string `json:"thumb_url"`
	ActiveVersion   *int64  `json:"active_version"`
	LatestVersion   *int64  `json:"latest_version"`
	TotalVersions   int64   `json:"total_versions"`
	LatestVersionAt *string `json:"latest_version_at"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
	ScreenCount     int     `json:"screen_count"`
	GroupID         *string `json:"group_id"`
	SortOrder       int64   `json:"sort_order"`
	Favorite        bool    `json:"favorite"`
	LastViewedAt    *string `json:"last_viewed_at"`
}

func (d *Deck) status() string {
	if d.ActiveStatus == nil {
		return "processing"
	}
	return *d.ActiveStatus
}

func (d *Deck) viewerURL() string { return "/v/" + d.ID + "/" }

func (d *Deck) thumbURL() *string {
	if !d.ActiveHasThumb {
		return nil
	}
	path := "/thumbs/" + d.ID + ".png"
	return &path
}

// ToPublic returns the API form of the deck.
func (d *Deck) ToPublic() PublicDeck {
	return PublicDeck{
		ID:            d.ID,
		Name:          d.Name,
		Status:        d.status(),
		ViewerURL:     d.viewerURL(),
		ThumbURL:      d.thumbURL(),
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
		Version:       d.ActiveVersion,
		LatestVersion: d.LatestVersion,
		GroupID:       d.GroupID,
		SortOrder:     d.SortOrder,
		Favorite:      d.Favorite,
		LastViewedAt:  d.LastViewedAt,
	}
}

// ToPublic returns the API form of the deck. A version without a readable
// screens manifest counts as one screen.
func (d *LibraryDeck) ToPublic() PublicLibraryDeck {
	screenCount := 1
	if d.ActiveScreensJSON != nil {
		var screens []json.RawMessage
		if json.Unmarshal([]byte(*d.ActiveScreensJSON), &screens) == nil && len(screens) > 0 {
			screenCount = len(screens)
		}
	}
	return PublicLibraryDeck{
		ID:              d.ID,
		Name:            d.Name,
		Status:          d.status(),
		ViewerURL:       d.viewerURL(),
		ThumbURL:        d.thumbURL(),
		ActiveVersion:   d.ActiveVersion,
		LatestVersion:   d.LatestVersion,
		TotalVersions:   d.TotalVersions,
		LatestVersionAt: d.LatestVersionAt,
		CreatedAt:       d.CreatedAt,
		UpdatedAt:       d.UpdatedAt,
		ScreenCount:     screenCount,
		GroupID:         d.GroupID,
		SortOrder:       d.SortOrder,
		Favorite:        d.Favorite,
		LastViewedAt:    d.LastViewedAt,
	}
}
