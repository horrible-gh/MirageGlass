package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"mirageglass/internal/store"
)

const (
	nameMaxLength    = 120
	selectionMaxSize = 1000
)

func (s *Server) registerLibrary() {
	s.Handle(http.MethodGet, "/api/v1/library", s.getLibrary)
	s.Handle(http.MethodPost, "/api/v1/decks/move", s.ManagedJSON(s.moveDecks))
	s.Handle(http.MethodPut, "/api/v1/decks/favorites", s.ManagedJSON(s.setFavorites))
	s.Handle(http.MethodPut, "/api/v1/decks/{deck_id}/favorite", s.ManagedJSON(s.setFavorite))
	s.Handle(http.MethodPost, "/api/v1/decks/{deck_id}/visit", s.Managed(s.recordVisit))
	s.Handle(http.MethodPost, "/api/v1/groups", s.ManagedJSON(s.createGroup))
	s.Handle(http.MethodPatch, "/api/v1/groups/{group_id}", s.ManagedJSON(s.renameGroup))
	s.Handle(http.MethodDelete, "/api/v1/groups/{group_id}", s.Managed(s.deleteGroup))
	s.Handle(http.MethodPost, "/api/v1/groups/{group_id}/move", s.ManagedJSON(s.moveGroup))
	s.Handle(http.MethodPatch, "/api/v1/decks/{deck_id}", s.ManagedJSON(s.renameDeck))
	s.Handle(http.MethodPost, "/api/v1/decks/{deck_id}/move", s.ManagedJSON(s.moveDeck))
}

// --- input -------------------------------------------------------------------

// normalizeName trims a deck or group name and checks it. Lone surrogates never
// get this far: reading the JSON string already rejects them.
func normalizeName(value string) (string, error) {
	name := strings.TrimFunc(value, isNameSpace)
	problem := ""
	switch {
	case name == "":
		problem = "Name cannot be empty."
	case utf8.RuneCountInString(name) > nameMaxLength:
		problem = fmt.Sprintf("Name cannot exceed %d characters.", nameMaxLength)
	case strings.ContainsFunc(name, func(char rune) bool { return unicode.In(char, unicode.Cc, unicode.Cf) }):
		problem = "Name cannot contain control or formatting characters."
	}
	if problem != "" {
		return "", failCode(http.StatusUnprocessableEntity, "invalid_name", problem)
	}
	return name, nil
}

// isNameSpace is the whitespace of Python's str.strip, which also covers the
// four information separators.
func isNameSpace(char rune) bool {
	return unicode.IsSpace(char) || (char >= 0x1c && char <= 0x1f)
}

// deckSelection reads "deck_ids": unique, nonempty IDs.
func deckSelection(body *JSONBody) []string {
	deckIDs := body.StringList("deck_ids", 1, selectionMaxSize)
	seen := make(map[string]bool, len(deckIDs))
	for _, id := range deckIDs {
		if seen[id] || strings.TrimFunc(id, isNameSpace) == "" {
			body.Reject("deck_ids", "value_error", "Value error, deck_ids must contain unique, nonempty IDs.",
				map[string]any{"error": map[string]any{}})
			return nil
		}
		seen[id] = true
	}
	return deckIDs
}

// --- output ------------------------------------------------------------------

// writeDeckState sends the library form of a ready deck and the plain form of
// any other.
func writeDeckState(w http.ResponseWriter, state *store.DeckState) error {
	if state.Library != nil {
		return writeJSON(w, http.StatusOK, state.Library)
	}
	return writeJSON(w, http.StatusOK, state.Deck.ToPublic())
}

// movedDeck is what moving a deck that is not ready returns. Unlike the other
// routes, this one has always answered with the database fields.
type movedDeck struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	ActiveVersion  *int64  `json:"active_version"`
	GroupID        *string `json:"group_id"`
	SortOrder      int64   `json:"sort_order"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	Favorite       int     `json:"favorite"`
	LastViewedAt   *string `json:"last_viewed_at"`
	ActiveStatus   *string `json:"active_status"`
	ActiveHasThumb *int    `json:"active_has_thumb"`
	LatestVersion  *int64  `json:"latest_version"`
}

func newMovedDeck(deck *store.Deck) movedDeck {
	number := func(value bool) int {
		if value {
			return 1
		}
		return 0
	}
	moved := movedDeck{
		ID:            deck.ID,
		Name:          deck.Name,
		ActiveVersion: deck.ActiveVersion,
		GroupID:       deck.GroupID,
		SortOrder:     deck.SortOrder,
		CreatedAt:     deck.CreatedAt,
		UpdatedAt:     deck.UpdatedAt,
		Favorite:      number(deck.Favorite),
		LastViewedAt:  deck.LastViewedAt,
		ActiveStatus:  deck.ActiveStatus,
		LatestVersion: deck.LatestVersion,
	}
	// Both active fields come from the active version and are null without one.
	if deck.ActiveStatus != nil {
		hasThumb := number(deck.ActiveHasThumb)
		moved.ActiveHasThumb = &hasThumb
	}
	return moved
}

// --- library and decks ---------------------------------------------------------

func (s *Server) getLibrary(w http.ResponseWriter, _ *http.Request) error {
	library, err := s.store.ListLibrary()
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, library)
}

func (s *Server) moveDecks(w http.ResponseWriter, _ *http.Request, body *JSONBody) error {
	deckIDs := deckSelection(body)
	groupID := body.OptionalString("group_id", 0)
	index := body.Int("index", 0)
	if err := body.Err(); err != nil {
		return err
	}
	library, err := s.store.MoveDecks(deckIDs, groupID, index)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, library)
}

func (s *Server) setFavorites(w http.ResponseWriter, _ *http.Request, body *JSONBody) error {
	favorite := body.Bool("favorite")
	deckIDs := deckSelection(body)
	if err := body.Err(); err != nil {
		return err
	}
	library, err := s.store.SetFavorites(deckIDs, favorite)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, library)
}

func (s *Server) setFavorite(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	favorite := body.Bool("favorite")
	if err := body.Err(); err != nil {
		return err
	}
	state, err := s.store.SetFavorite(r.PathValue("deck_id"), favorite)
	if err != nil {
		return err
	}
	return writeDeckState(w, state)
}

func (s *Server) recordVisit(w http.ResponseWriter, r *http.Request) error {
	state, err := s.store.RecordVisit(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	return writeDeckState(w, state)
}

func (s *Server) renameDeck(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	name := body.String("name", 0)
	if err := body.Err(); err != nil {
		return err
	}
	name, err := normalizeName(name)
	if err != nil {
		return err
	}
	state, err := s.store.RenameDeck(r.PathValue("deck_id"), name)
	if err != nil {
		return err
	}
	return writeDeckState(w, state)
}

func (s *Server) moveDeck(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	groupID := body.OptionalString("group_id", 0)
	index := body.Int("index", AnyInt)
	if err := body.Err(); err != nil {
		return err
	}
	state, err := s.store.MoveDeck(r.PathValue("deck_id"), groupID, index)
	if err != nil {
		return err
	}
	if state.Library == nil {
		return writeJSON(w, http.StatusOK, newMovedDeck(state.Deck))
	}
	return writeJSON(w, http.StatusOK, state.Library)
}

// --- groups --------------------------------------------------------------------

func (s *Server) createGroup(w http.ResponseWriter, _ *http.Request, body *JSONBody) error {
	name := body.String("name", 0)
	parentID := body.OptionalString("parent_id", 1)
	if err := body.Err(); err != nil {
		return err
	}
	name, err := normalizeName(name)
	if err != nil {
		return err
	}
	group, err := s.store.CreateGroup(store.NewGroupID(), name, parentID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, group)
}

func (s *Server) renameGroup(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	name := body.String("name", 0)
	if err := body.Err(); err != nil {
		return err
	}
	name, err := normalizeName(name)
	if err != nil {
		return err
	}
	group, err := s.store.RenameGroup(r.PathValue("group_id"), name)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, group)
}

func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) error {
	if err := s.store.DeleteGroup(r.PathValue("group_id")); err != nil {
		return err
	}
	return writeNoContent(w)
}

// moveGroup keeps the current parent when "parent_id" is left out. An explicit
// null moves the group to the top level.
func (s *Server) moveGroup(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	groupID := r.PathValue("group_id")
	index := body.Int("index", AnyInt)
	parentID := body.OptionalString("parent_id", 1)
	if err := body.Err(); err != nil {
		return err
	}
	var group *store.Group
	var err error
	if body.Has("parent_id") {
		group, err = s.store.MoveGroup(groupID, index, parentID)
	} else {
		group, err = s.store.ReorderGroup(groupID, index)
	}
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, group)
}
