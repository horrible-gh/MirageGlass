package store

import (
	"database/sql"
	"errors"

	"mirageglass/internal/db"
)

// Group is a deck group. A nil parent means the top level.
type Group struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	ParentID  *string `json:"parent_id"`
	SortOrder int64   `json:"sort_order"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

func scanGroup(row scanner) (*Group, error) {
	var group Group
	err := row.Scan(&group.ID, &group.Name, &group.ParentID, &group.SortOrder, &group.CreatedAt, &group.UpdatedAt)
	return &group, err
}

// findGroup returns a NotFoundError when the group does not exist.
func findGroup(source db.Querier, groupID string) (*Group, error) {
	group, err := scanGroup(source.QueryRow("deck_groups.get", groupID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &NotFoundError{Entity: "group"}
	}
	if err != nil {
		return nil, err
	}
	return group, nil
}

// changeGroup runs a write and returns the group as that write left it.
func (s *Store) changeGroup(groupID string, change func(tx *db.Tx) error) (*Group, error) {
	var group *Group
	err := s.write(change, func() (err error) {
		group, err = findGroup(s.db, groupID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return group, nil
}

// ensureGroupNameAvailable compares names exactly, among the groups under one
// parent. A non-nil groupID is left out of the comparison.
func ensureGroupNameAvailable(tx *db.Tx, name string, parentID, groupID *string) error {
	var existing string
	err := tx.QueryRow("deck_groups.find_name_conflict", parentID, name, groupID, groupID).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &ConflictError{
		Code:    "duplicate_group_name",
		Message: "A group with this name already exists under this parent.",
	}
}

// validateGroupParent walks up from the parent, however deep the tree is, and
// rejects a missing parent or one inside the group itself.
func validateGroupParent(tx *db.Tx, groupID string, parentID *string) error {
	visited := map[string]bool{groupID: true}
	for parentID != nil {
		if visited[*parentID] {
			return &ConflictError{
				Code:    "group_cycle",
				Message: "A group cannot be moved under itself or one of its descendants.",
			}
		}
		visited[*parentID] = true
		parent, err := findGroup(tx, *parentID)
		if err != nil {
			return err
		}
		parentID = parent.ParentID
	}
	return nil
}

// CreateGroup adds a group in front of its siblings.
func (s *Store) CreateGroup(groupID, name string, parentID *string) (*Group, error) {
	timestamp := NowISO()
	return s.changeGroup(groupID, func(tx *db.Tx) error {
		if err := validateGroupParent(tx, groupID, parentID); err != nil {
			return err
		}
		if err := ensureGroupNameAvailable(tx, name, parentID, nil); err != nil {
			return err
		}
		siblings, err := s.groupSiblingIDs(tx, parentID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("deck_groups.create", groupID, name, parentID, 0, timestamp, timestamp); err != nil {
			return err
		}
		return s.writeGroupOrder(tx, append([]string{groupID}, siblings...))
	})
}

// RenameGroup changes the name of a group.
func (s *Store) RenameGroup(groupID, name string) (*Group, error) {
	return s.changeGroup(groupID, func(tx *db.Tx) error {
		group, err := findGroup(tx, groupID)
		if err != nil {
			return err
		}
		// Older databases may hold siblings with equal names. Those stay valid
		// and may be saved unchanged, but a rename never adds another one.
		if name != group.Name {
			if err := ensureGroupNameAvailable(tx, name, group.ParentID, &groupID); err != nil {
				return err
			}
		}
		_, err = tx.Exec("deck_groups.update_name", name, NowISO(), groupID)
		return err
	})
}

// ReorderGroup moves a group among its siblings. The index is clamped.
func (s *Store) ReorderGroup(groupID string, index int) (*Group, error) {
	return s.moveGroup(groupID, index, func(current *string) *string { return current })
}

// MoveGroup places a group with everything below it under a parent, which may
// be the current one. A nil parent means the top level. The index is clamped.
func (s *Store) MoveGroup(groupID string, index int, parentID *string) (*Group, error) {
	return s.moveGroup(groupID, index, func(*string) *string { return parentID })
}

func (s *Store) moveGroup(groupID string, index int, chooseParent func(current *string) *string) (*Group, error) {
	return s.changeGroup(groupID, func(tx *db.Tx) error {
		group, err := findGroup(tx, groupID)
		if err != nil {
			return err
		}
		parentID := chooseParent(group.ParentID)
		if err := validateGroupParent(tx, groupID, parentID); err != nil {
			return err
		}
		source, err := s.groupSiblingIDs(tx, group.ParentID)
		if err != nil {
			return err
		}
		source = withoutIDs(source, groupID)
		if sameScope(group.ParentID, parentID) {
			ordered, _ := insertIDs(source, index, groupID)
			return s.writeGroupOrder(tx, ordered)
		}

		if err := ensureGroupNameAvailable(tx, group.Name, parentID, &groupID); err != nil {
			return err
		}
		target, err := s.groupSiblingIDs(tx, parentID)
		if err != nil {
			return err
		}
		target, position := insertIDs(target, index, groupID)
		if err := s.writeGroupOrder(tx, source); err != nil {
			return err
		}
		if err := s.reach("group_move.after_source"); err != nil {
			return err
		}
		if _, err := tx.Exec("deck_groups.set_parent", parentID, position, NowISO(), groupID); err != nil {
			return err
		}
		if err := s.reach("group_move.after_parent"); err != nil {
			return err
		}
		return s.writeGroupOrder(tx, target)
	})
}

// DeleteGroup deletes an empty group. It never moves or deletes the decks or
// groups inside; decks that are not ready count as well.
func (s *Store) DeleteGroup(groupID string) error {
	return s.write(func(tx *db.Tx) error {
		group, err := findGroup(tx, groupID)
		if err != nil {
			return err
		}
		children, err := s.groupSiblingIDs(tx, &groupID)
		if err != nil {
			return err
		}
		decks, err := s.deckSiblingIDs(tx, &groupID)
		if err != nil {
			return err
		}
		if len(children) > 0 || len(decks) > 0 {
			return &ConflictError{
				Code:    "group_not_empty",
				Message: "Move this group's decks and child groups before deleting it.",
			}
		}
		if _, err := tx.Exec("deck_groups.delete", groupID); err != nil {
			return err
		}
		if err := s.reach("group_delete.after_delete"); err != nil {
			return err
		}
		siblings, err := s.groupSiblingIDs(tx, group.ParentID)
		if err != nil {
			return err
		}
		return s.writeGroupOrder(tx, siblings)
	})
}
