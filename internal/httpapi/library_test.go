package httpapi_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"mirageglass/internal/store"
	"mirageglass/internal/testkit"
)

const librarySeededAt = "2026-01-02T03:04:05+00:00"

// libraryApp is a server with helpers for the library routes. Writes use the
// operation token.
type libraryApp struct {
	*testkit.Instance
}

func startLibrary(t *testing.T) libraryApp {
	t.Helper()
	return libraryApp{testkit.Start(t, testkit.Options{})}
}

// seedDecks stores decks with one version of the given status at the end of
// Ungrouped, without going through an upload.
func (a libraryApp) seedDecks(t *testing.T, status string, ids ...string) {
	t.Helper()
	database := a.Store.DB()
	run := func(name string, args ...any) {
		t.Helper()
		if _, err := database.Exec(name, args...); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var count int
	if err := database.Pool().QueryRow("SELECT COUNT(*) FROM decks WHERE group_id IS NULL").Scan(&count); err != nil {
		t.Fatal(err)
	}
	for index, id := range ids {
		run("decks.create", id, "Deck "+id, nil, count+index, librarySeededAt, librarySeededAt)
		run("deck_versions.create", id, 1, "key-"+id, librarySeededAt, librarySeededAt, "")
		if status == "ready" {
			run("deck_versions.update_status", "ready", nil, librarySeededAt, id, 1)
			run("decks.set_active", 1, librarySeededAt, id)
		}
	}
}

func (a libraryApp) send(t *testing.T, method, path string, body any) *testkit.Response {
	t.Helper()
	return a.Do(t, method, path, testkit.Auth(), body)
}

func (a libraryApp) createGroup(t *testing.T, name string, parent ...string) store.Group {
	t.Helper()
	body := map[string]any{"name": name}
	if len(parent) > 0 {
		body["parent_id"] = parent[0]
	}
	response := a.send(t, "POST", "/api/v1/groups", body)
	expectStatus(t, response, 201)
	var group store.Group
	response.JSON(t, &group)
	return group
}

func (a libraryApp) moveGroup(t *testing.T, id string, body map[string]any) *testkit.Response {
	t.Helper()
	return a.send(t, "POST", "/api/v1/groups/"+id+"/move", body)
}

func (a libraryApp) bulkMove(t *testing.T, ids []string, groupID any, index int) *testkit.Response {
	t.Helper()
	return a.send(t, "POST", "/api/v1/decks/move", map[string]any{"deck_ids": ids, "group_id": groupID, "index": index})
}

// snapshot returns the raw library response, for before-and-after comparisons.
func (a libraryApp) snapshot(t *testing.T) string {
	t.Helper()
	response := a.Get(t, "/api/v1/library")
	expectStatus(t, response, 200)
	return string(response.Body)
}

func (a libraryApp) library(t *testing.T) store.Library {
	t.Helper()
	var library store.Library
	if err := json.Unmarshal([]byte(a.snapshot(t)), &library); err != nil {
		t.Fatal(err)
	}
	return library
}

func (a libraryApp) group(t *testing.T, id string) store.LibraryGroup {
	t.Helper()
	for _, group := range a.library(t).Groups {
		if group.ID == id {
			return group
		}
	}
	t.Fatalf("group %s is not in the library", id)
	return store.LibraryGroup{}
}

func (a libraryApp) deck(t *testing.T, id string) store.PublicLibraryDeck {
	t.Helper()
	library := a.library(t)
	found := []store.PublicLibraryDeck{}
	sections := [][]store.PublicLibraryDeck{library.Ungrouped.Decks}
	for _, group := range library.Groups {
		sections = append(sections, group.Decks)
	}
	for _, deck := range slices.Concat(sections...) {
		if deck.ID == id {
			found = append(found, deck)
		}
	}
	if len(found) != 1 {
		t.Fatalf("deck %s appears %d times in the library", id, len(found))
	}
	return found[0]
}

// expectDecks checks the decks of a group, or of Ungrouped for "", and that
// their positions count up from zero.
func (a libraryApp) expectDecks(t *testing.T, groupID string, want ...string) {
	t.Helper()
	decks := a.library(t).Ungrouped.Decks
	if groupID != "" {
		decks = a.group(t, groupID).Decks
	}
	got := []string{}
	for index, deck := range decks {
		got = append(got, deck.ID)
		if deck.SortOrder != int64(index) {
			t.Errorf("deck %s has position %d, want %d", deck.ID, deck.SortOrder, index)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("decks in %q: %v, want %v", groupID, got, want)
	}
}

// siblings lists the groups under a parent, or the top level for "".
func (a libraryApp) siblings(t *testing.T, parentID string) []string {
	t.Helper()
	ids := []string{}
	for _, group := range a.library(t).Groups {
		if (group.ParentID == nil && parentID == "") || (group.ParentID != nil && *group.ParentID == parentID) {
			if group.SortOrder != int64(len(ids)) {
				t.Errorf("group %s has position %d, want %d", group.Name, group.SortOrder, len(ids))
			}
			ids = append(ids, group.ID)
		}
	}
	return ids
}

func (a libraryApp) versionRows(t *testing.T) string {
	t.Helper()
	rows, err := a.Store.DB().Pool().Query(`SELECT deck_id || '|' || version_no || '|' || status || '|' ||
		has_thumb || '|' || idempotency_key || '|' || created_at || '|' || updated_at || '|' || note
		FROM deck_versions ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func expectLibraryError(t *testing.T, response *testkit.Response, status int, code string) {
	t.Helper()
	expectStatus(t, response, status)
	var body struct {
		Detail struct{ Code, Message string }
	}
	response.JSON(t, &body)
	if body.Detail.Code != code || body.Detail.Message == "" {
		t.Errorf("detail %+v, want code %s", body.Detail, code)
	}
}

func TestLibraryResponseShape(t *testing.T) {
	app := startLibrary(t)
	empty := app.Get(t, "/api/v1/library")
	expectBody(t, empty, 200, `{"groups":[],"ungrouped":{"name":"Ungrouped","decks":[]}}`)
	if got := empty.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q", got)
	}

	app.seedDecks(t, "ready", "inside", "orphan")
	app.seedDecks(t, "processing", "hidden")
	pool := app.Store.DB().Pool()
	for _, statement := range []string{
		"INSERT INTO deck_groups (id,name,sort_order,created_at,updated_at) VALUES ('g1','Group <1>',0,'" + librarySeededAt + "','" + librarySeededAt + "')",
		"UPDATE decks SET group_id='g1', sort_order=0, favorite=1 WHERE id='inside'",
		"UPDATE decks SET group_id='gone', sort_order=2 WHERE id='orphan'",
	} {
		if _, err := pool.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	deck := func(id, groupID string, order int, favorite bool) string {
		return fmt.Sprintf(`{"id":"%[1]s","name":"Deck %[1]s","status":"ready","viewer_url":"/v/%[1]s/","thumb_url":null,`+
			`"active_version":1,"latest_version":1,"total_versions":1,"latest_version_at":"%[2]s","created_at":"%[2]s",`+
			`"updated_at":"%[2]s","screen_count":1,"group_id":%[3]s,"sort_order":%[4]d,"favorite":%[5]t,"last_viewed_at":null}`,
			id, librarySeededAt, groupID, order, favorite)
	}
	// A deck whose group no longer exists is listed as ungrouped.
	expectBody(t, app.Get(t, "/api/v1/library"), 200,
		`{"groups":[{"id":"g1","name":"Group <1>","parent_id":null,"sort_order":0,"created_at":"`+librarySeededAt+
			`","updated_at":"`+librarySeededAt+`","decks":[`+deck("inside", `"g1"`, 0, true)+`]}],`+
			`"ungrouped":{"name":"Ungrouped","decks":[`+deck("orphan", "null", 2, false)+`]}}`)
}

func TestGroupAndDeckOrganization(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "first", "second", "third", "other")
	versions := app.versionRows(t)

	alpha := app.createGroup(t, "  Duplicate  ")
	if alpha.Name != "Duplicate" || alpha.ParentID != nil || alpha.SortOrder != 0 ||
		len(alpha.ID) != 12 || alpha.CreatedAt != alpha.UpdatedAt || !strings.HasSuffix(alpha.CreatedAt, "+00:00") {
		t.Errorf("created group %+v", alpha)
	}
	expectLibraryError(t, app.send(t, "POST", "/api/v1/groups", map[string]any{"name": "Duplicate"}), 409, "duplicate_group_name")
	beta := app.createGroup(t, "Beta")
	if got := app.siblings(t, ""); !slices.Equal(got, []string{beta.ID, alpha.ID}) {
		t.Errorf("a new group is not in front: %v", got)
	}

	renamed := app.send(t, "PATCH", "/api/v1/groups/"+alpha.ID, map[string]any{"name": "  Alpha  "})
	expectStatus(t, renamed, 200)
	if got := app.group(t, alpha.ID).Name; got != "Alpha" {
		t.Errorf("group name %q", got)
	}

	// Target indexes are clamped and every position range is normalized.
	move := func(id string, groupID any, index int) {
		t.Helper()
		expectStatus(t, app.send(t, "POST", "/api/v1/decks/"+id+"/move",
			map[string]any{"group_id": groupID, "index": index}), 200)
	}
	move("first", alpha.ID, 999)
	move("second", alpha.ID, 999)
	app.expectDecks(t, alpha.ID, "first", "second")
	app.expectDecks(t, "", "third", "other")
	move("second", alpha.ID, -999)
	app.expectDecks(t, alpha.ID, "second", "first")
	before := app.snapshot(t)
	move("second", alpha.ID, 0)
	if app.snapshot(t) != before {
		t.Error("a move to the same position changed the library")
	}
	move("third", beta.ID, 0)
	move("first", beta.ID, 999)
	app.expectDecks(t, beta.ID, "third", "first")

	// A rename changes the name and nothing else; deck names may repeat.
	beforeRename := app.deck(t, "first")
	response := app.send(t, "PATCH", "/api/v1/decks/first", map[string]any{"name": "  Shared deck name  "})
	expectStatus(t, response, 200)
	afterRename := app.deck(t, "first")
	var answered store.PublicLibraryDeck
	response.JSON(t, &answered)
	if !reflect.DeepEqual(answered, afterRename) {
		t.Errorf("answer %+v, library %+v", answered, afterRename)
	}
	beforeRename.Name, beforeRename.UpdatedAt = "Shared deck name", afterRename.UpdatedAt
	if !reflect.DeepEqual(afterRename, beforeRename) {
		t.Errorf("renamed deck %+v, want %+v", afterRename, beforeRename)
	}
	expectStatus(t, app.send(t, "PATCH", "/api/v1/decks/third", map[string]any{"name": "Shared deck name"}), 200)

	// Only an empty group can be deleted.
	before = app.snapshot(t)
	expectLibraryError(t, app.send(t, "DELETE", "/api/v1/groups/"+beta.ID, nil), 409, "group_not_empty")
	if app.snapshot(t) != before {
		t.Error("a refused deletion changed the library")
	}
	expectStatus(t, app.bulkMove(t, []string{"third", "first"}, nil, 99999), 200)
	deleted := app.send(t, "DELETE", "/api/v1/groups/"+beta.ID, nil)
	expectBody(t, deleted, 204, "")
	app.expectDecks(t, "", "other", "third", "first")
	if got := app.siblings(t, ""); !slices.Equal(got, []string{alpha.ID}) {
		t.Errorf("groups %v", got)
	}

	gamma := app.createGroup(t, "Gamma")
	expectStatus(t, app.moveGroup(t, gamma.ID, map[string]any{"index": 999}), 200)
	if got := app.siblings(t, ""); !slices.Equal(got, []string{alpha.ID, gamma.ID}) {
		t.Errorf("groups %v", got)
	}
	if app.versionRows(t) != versions {
		t.Error("organizing decks changed their versions")
	}
}

func TestMissingDecksAndGroupsAreNotFound(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "deck")
	group := app.createGroup(t, "Group")
	before := app.snapshot(t)
	const noDeck = `{"detail":{"code":"not_found","message":"deck not found"}}`
	const noGroup = `{"detail":{"code":"not_found","message":"group not found"}}`
	for _, item := range []struct {
		method, path, body, want string
	}{
		{"POST", "/api/v1/decks/missing/move", `{"group_id":null,"index":0}`, noDeck},
		{"POST", "/api/v1/decks/deck/move", `{"group_id":"missing","index":0}`, noGroup},
		{"POST", "/api/v1/decks/deck/move", `{"group_id":"","index":0}`, noGroup},
		{"PATCH", "/api/v1/decks/missing", `{"name":"x"}`, noDeck},
		{"PUT", "/api/v1/decks/missing/favorite", `{"favorite":true}`, noDeck},
		{"POST", "/api/v1/decks/missing/visit", "", noDeck},
		{"POST", "/api/v1/decks/move", `{"deck_ids":["deck","missing"],"index":0}`, noDeck},
		{"POST", "/api/v1/decks/move", `{"deck_ids":["deck"],"group_id":"missing","index":0}`, noGroup},
		{"PUT", "/api/v1/decks/favorites", `{"deck_ids":["deck","missing"],"favorite":true}`, noDeck},
		{"PATCH", "/api/v1/groups/missing", `{"name":"x"}`, noGroup},
		{"DELETE", "/api/v1/groups/missing", "", noGroup},
		{"POST", "/api/v1/groups/missing/move", `{"index":0}`, noGroup},
		{"POST", "/api/v1/groups/" + group.ID + "/move", `{"index":0,"parent_id":"missing"}`, noGroup},
		{"POST", "/api/v1/groups", `{"name":"x","parent_id":"missing"}`, noGroup},
	} {
		headers := testkit.Auth()
		headers["Content-Type"] = "application/json"
		response := app.Do(t, item.method, item.path, headers, item.body)
		if response.Status != 404 || string(response.Body) != item.want {
			t.Errorf("%s %s %s: %d %s", item.method, item.path, item.body, response.Status, response.Body)
		}
	}
	if app.snapshot(t) != before {
		t.Error("a refused request changed the library")
	}
}

func TestNamesAreCheckedByCharacters(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "deck")
	group := app.createGroup(t, "Group")
	paths := []string{"/api/v1/groups/" + group.ID, "/api/v1/decks/deck"}
	hangul := strings.Repeat("\ud55c", 120)

	for _, path := range paths {
		for sent, want := range map[string]string{
			hangul:                                 hangul,
			" \u3000" + hangul + "\t\n":            hangul,
			strings.Repeat("\U0001f600", 120):      strings.Repeat("\U0001f600", 120),
			"\x1f\u0085Separators\u2028\x1c\u00a0": "Separators",
			"inner  spaces":                        "inner  spaces",
		} {
			response := app.send(t, "PATCH", path, map[string]any{"name": sent})
			expectStatus(t, response, 200)
			var renamed struct{ Name string }
			response.JSON(t, &renamed)
			if renamed.Name != want {
				t.Errorf("%s: %q became %q", path, sent, renamed.Name)
			}
		}
	}

	before := app.snapshot(t)
	const message = `{"detail":{"code":"invalid_name","message":"%s"}}`
	for sent, want := range map[string]string{
		"":                       "Name cannot be empty.",
		" \t\u3000\x1c":          "Name cannot be empty.",
		strings.Repeat("x", 121): "Name cannot exceed 120 characters.",
		hangul + "\ud55c":        "Name cannot exceed 120 characters.",
		"bad\nname":              "Name cannot contain control or formatting characters.",
		"bad\x00name":            "Name cannot contain control or formatting characters.",
		"zero\u200bwidth":        "Name cannot contain control or formatting characters.",
		"\ufeffmark":             "Name cannot contain control or formatting characters.",
	} {
		body := map[string]any{"name": sent}
		expectBody(t, app.send(t, "POST", "/api/v1/groups", body), 422, fmt.Sprintf(message, want))
		for _, path := range paths {
			expectBody(t, app.send(t, "PATCH", path, body), 422, fmt.Sprintf(message, want))
		}
	}
	if app.snapshot(t) != before {
		t.Error("a refused name changed the library")
	}
}

func TestInvalidFieldsAreRejected(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "a", "b")
	group := app.createGroup(t, "Group")
	tooMany := make([]string, 1001)
	for index := range tooMany {
		tooMany[index] = fmt.Sprintf(`"deck-%d"`, index)
	}
	before := app.snapshot(t)

	const bulkMove, favorites = "POST /api/v1/decks/move", "PUT /api/v1/decks/favorites"
	groupMove := "POST /api/v1/groups/" + group.ID + "/move"
	for _, item := range []struct{ target, body, kind, location string }{
		{bulkMove, `{"deck_ids":[],"index":0}`, "too_short", `["body","deck_ids"]`},
		{bulkMove, `{"deck_ids":["a","a"],"index":0}`, "value_error", `["body","deck_ids"]`},
		{bulkMove, `{"deck_ids":[""],"index":0}`, "value_error", `["body","deck_ids"]`},
		{bulkMove, `{"deck_ids":[" \u001c"],"index":0}`, "value_error", `["body","deck_ids"]`},
		{bulkMove, `{"deck_ids":[12],"index":0}`, "string_type", `["body","deck_ids",0]`},
		{bulkMove, `{"deck_ids":[` + strings.Join(tooMany, ",") + `],"index":0}`, "too_long", `["body","deck_ids"]`},
		{bulkMove, `{"index":0}`, "missing", `["body","deck_ids"]`},
		{bulkMove, `{"deck_ids":["a"],"index":-1}`, "greater_than_equal", `["body","index"]`},
		{bulkMove, `{"deck_ids":["a"],"index":true}`, "int_type", `["body","index"]`},
		{bulkMove, `{"deck_ids":["a"],"index":"1"}`, "int_type", `["body","index"]`},
		{bulkMove, `{"deck_ids":["a"],"group_id":7,"index":0}`, "string_type", `["body","group_id"]`},
		{favorites, `{"deck_ids":["a","b","a"],"favorite":true}`, "value_error", `["body","deck_ids"]`},
		{favorites, `{"deck_ids":["a"],"favorite":1}`, "bool_type", `["body","favorite"]`},
		{favorites, `{"deck_ids":["a"]}`, "missing", `["body","favorite"]`},
		{"PUT /api/v1/decks/a/favorite", `{"favorite":"false"}`, "bool_type", `["body","favorite"]`},
		{"PUT /api/v1/decks/a/favorite", `{"favorite":null}`, "bool_type", `["body","favorite"]`},
		{"POST /api/v1/decks/a/move", `{"group_id":null}`, "missing", `["body","index"]`},
		{"POST /api/v1/decks/a/move", `{"index":1.0}`, "int_type", `["body","index"]`},
		{"POST /api/v1/decks/a/move", `{"index":null}`, "int_type", `["body","index"]`},
		{"PATCH /api/v1/decks/a", `{"name":7}`, "string_type", `["body","name"]`},
		{"PATCH /api/v1/decks/a", `{"name":"\ud83d"}`, "string_unicode", `["body","name"]`},
		{"PATCH /api/v1/groups/" + group.ID, `{}`, "missing", `["body","name"]`},
		{groupMove, `{"index":true}`, "int_type", `["body","index"]`},
		{groupMove, `{"index":"1"}`, "int_type", `["body","index"]`},
		{groupMove, `{"parent_id":null}`, "missing", `["body","index"]`},
	} {
		method, path, _ := strings.Cut(item.target, " ")
		headers := testkit.Auth()
		headers["Content-Type"] = "application/json"
		response := app.Do(t, method, path, headers, item.body)
		var body struct {
			Detail []struct {
				Type string
				Loc  json.RawMessage
			}
		}
		if response.Status != 422 || json.Unmarshal(response.Body, &body) != nil || len(body.Detail) != 1 ||
			body.Detail[0].Type != item.kind || string(body.Detail[0].Loc) != item.location {
			t.Errorf("%s %.60s: %d %.300s", item.target, item.body, response.Status, response.Body)
		}
	}
	if app.snapshot(t) != before {
		t.Error("a refused request changed the library")
	}
}

func TestInvalidParentsAreRejected(t *testing.T) {
	app := startLibrary(t)
	group := app.createGroup(t, "Group")
	before := app.snapshot(t)
	for _, parentID := range []any{"", 7, true, []any{}, map[string]any{}} {
		create := app.send(t, "POST", "/api/v1/groups", map[string]any{"name": "Bad parent", "parent_id": parentID})
		move := app.moveGroup(t, group.ID, map[string]any{"index": 0, "parent_id": parentID})
		if create.Status != 422 || move.Status != 422 {
			t.Errorf("parent %#v: create %d, move %d", parentID, create.Status, move.Status)
		}
	}
	if app.snapshot(t) != before {
		t.Error("a refused request changed the library")
	}
}

func TestBulkMoveKeepsSelectionOrderAndReplays(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "0", "1", "2", "3", "4", "5", "rest")
	left, right := app.createGroup(t, "Left").ID, app.createGroup(t, "Right").ID
	expectStatus(t, app.bulkMove(t, []string{"0", "1", "2"}, left, 0), 200)
	expectStatus(t, app.bulkMove(t, []string{"3", "4", "5"}, right, 0), 200)
	versions := app.versionRows(t)

	// The selection has several sources and one deck already in the target.
	selected := []string{"1", "4", "0"}
	response := app.bulkMove(t, selected, right, 1)
	expectStatus(t, response, 200)
	app.expectDecks(t, left, "2")
	app.expectDecks(t, right, "3", "1", "4", "0", "5")
	if string(response.Body) != app.snapshot(t) {
		t.Error("the answer is not the resulting library")
	}
	repeated := app.bulkMove(t, selected, right, 1)
	expectBody(t, repeated, 200, string(response.Body))

	expectStatus(t, app.bulkMove(t, []string{"5", "4"}, right, 0), 200)
	app.expectDecks(t, right, "5", "4", "3", "1", "0")
	// A bulk move without group_id leaves the groups, like an explicit null.
	expectStatus(t, app.send(t, "POST", "/api/v1/decks/move", map[string]any{"deck_ids": selected, "index": 9999}), 200)
	app.expectDecks(t, "", "rest", "1", "4", "0")
	for _, id := range selected {
		if got := app.deck(t, id).GroupID; got != nil {
			t.Errorf("deck %s is still in %s", id, *got)
		}
	}
	if app.versionRows(t) != versions {
		t.Error("moving decks changed their versions")
	}
}

func TestFavoritesAreExplicitAndAtomic(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "first", "second")
	setFirst := func(value bool) {
		t.Helper()
		response := app.send(t, "PUT", "/api/v1/decks/first/favorite", map[string]any{"favorite": value})
		expectStatus(t, response, 200)
		var deck store.PublicLibraryDeck
		response.JSON(t, &deck)
		if deck.Favorite != value || !reflect.DeepEqual(deck, app.deck(t, "first")) {
			t.Errorf("answer %+v", deck)
		}
	}
	setFirst(true)
	setFirst(true)
	plain, err := app.Store.GetDeck("first")
	if err != nil || !plain.ToPublic().Favorite || plain.UpdatedAt != librarySeededAt {
		t.Errorf("deck %+v, %v", plain, err)
	}

	setBoth := func(ids ...string) *testkit.Response {
		t.Helper()
		return app.send(t, "PUT", "/api/v1/decks/favorites", map[string]any{"deck_ids": ids, "favorite": true})
	}
	expectLibraryError(t, setBoth("second", "missing"), 404, "not_found")
	if app.deck(t, "second").Favorite {
		t.Error("a refused selection was partly applied")
	}
	both := setBoth("first", "second")
	expectBody(t, both, 200, app.snapshot(t))
	setFirst(false)
	if !app.deck(t, "second").Favorite {
		t.Error("the other deck lost its favorite mark")
	}
}

func TestVisitsAreSharedAndLeaveVersionsAlone(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "deck")
	versions := app.versionRows(t)
	if got := app.deck(t, "deck").LastViewedAt; got != nil {
		t.Errorf("visited before the first visit: %s", *got)
	}
	response := app.send(t, "POST", "/api/v1/decks/deck/visit", nil)
	expectStatus(t, response, 200)
	var visited store.PublicLibraryDeck
	response.JSON(t, &visited)
	if visited.LastViewedAt == nil || len(*visited.LastViewedAt) != len("2026-01-02T03:04:05.000000+00:00") ||
		!strings.HasSuffix(*visited.LastViewedAt, "+00:00") || visited.UpdatedAt != librarySeededAt {
		t.Errorf("answer %+v", visited)
	}
	if !reflect.DeepEqual(visited, app.deck(t, "deck")) {
		t.Error("the library shows another state")
	}
	if app.versionRows(t) != versions {
		t.Error("a visit changed the versions")
	}
}

func TestDecksThatAreNotReady(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "processing", "deck")
	parent := app.createGroup(t, "Parent")
	child := app.createGroup(t, "Child", parent.ID)

	// Moving answers with the database fields, the other routes with the form
	// of /api/v1/decks.
	response := app.send(t, "POST", "/api/v1/decks/deck/move", map[string]any{"group_id": child.ID, "index": 0})
	expectStatus(t, response, 200)
	var moved map[string]any
	response.JSON(t, &moved)
	delete(moved, "updated_at")
	if want := map[string]any{
		"id": "deck", "name": "Deck deck", "active_version": nil, "group_id": child.ID, "sort_order": 0.0,
		"created_at": librarySeededAt, "favorite": 0.0, "last_viewed_at": nil, "active_status": nil,
		"active_has_thumb": nil, "latest_version": 1.0,
	}; !reflect.DeepEqual(moved, want) {
		t.Errorf("moved deck %v, want %v", moved, want)
	}
	for _, item := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", "/api/v1/decks/deck", map[string]any{"name": "Renamed"}},
		{"PUT", "/api/v1/decks/deck/favorite", map[string]any{"favorite": true}},
		{"POST", "/api/v1/decks/deck/visit", nil},
	} {
		response := app.send(t, item.method, item.path, item.body)
		expectStatus(t, response, 200)
		deck, err := app.Store.GetDeck("deck")
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(deck.ToPublic())
		if err != nil {
			t.Fatal(err)
		}
		expectBody(t, response, 200, string(want))
	}

	// The library hides the deck, but its group is still not empty.
	app.expectDecks(t, child.ID)
	before := app.snapshot(t)
	for _, id := range []string{parent.ID, child.ID} {
		expectLibraryError(t, app.send(t, "DELETE", "/api/v1/groups/"+id, nil), 409, "group_not_empty")
	}
	if app.snapshot(t) != before {
		t.Error("a refused deletion changed the library")
	}
	expectStatus(t, app.send(t, "POST", "/api/v1/decks/deck/move", map[string]any{"group_id": nil, "index": 0}), 200)
	for _, id := range []string{child.ID, parent.ID} {
		expectStatus(t, app.send(t, "DELETE", "/api/v1/groups/"+id, nil), 204)
	}
	if deck, err := app.Store.GetDeck("deck"); err != nil || deck == nil || deck.GroupID != nil {
		t.Errorf("deck %+v, %v", deck, err)
	}
}

func TestGroupNamesAreScopedToEachParent(t *testing.T) {
	app := startLibrary(t)
	left, right := app.createGroup(t, "Names left"), app.createGroup(t, "Names right")
	first, second := app.createGroup(t, "  Shared  ", left.ID), app.createGroup(t, "Shared", right.ID)
	if first.Name != "Shared" || second.Name != "Shared" {
		t.Errorf("names %q and %q", first.Name, second.Name)
	}
	app.createGroup(t, "shared", left.ID)

	before := app.snapshot(t)
	for _, body := range []map[string]any{
		{"name": " Shared ", "parent_id": left.ID},
		{"name": "Names left", "parent_id": nil},
	} {
		expectLibraryError(t, app.send(t, "POST", "/api/v1/groups", body), 409, "duplicate_group_name")
	}
	expectLibraryError(t, app.moveGroup(t, second.ID, map[string]any{"index": 0, "parent_id": left.ID}), 409, "duplicate_group_name")
	expectLibraryError(t, app.send(t, "PATCH", "/api/v1/groups/"+right.ID, map[string]any{"name": " Names left "}), 409, "duplicate_group_name")
	if app.snapshot(t) != before {
		t.Error("a refused name changed the library")
	}
}

func TestOmittedParentStaysAndNullMovesToTheTop(t *testing.T) {
	app := startLibrary(t)
	parent, other := app.createGroup(t, "Parent"), app.createGroup(t, "Other")
	first := app.createGroup(t, "First", parent.ID)
	second := app.createGroup(t, "Second", parent.ID)
	third := app.createGroup(t, "Third", parent.ID)
	unrelated := app.createGroup(t, "Untouched", other.ID)
	untouched := app.group(t, unrelated.ID)
	parentIn := func(response *testkit.Response) *string {
		t.Helper()
		expectStatus(t, response, 200)
		var group store.Group
		response.JSON(t, &group)
		return group.ParentID
	}

	if got := parentIn(app.moveGroup(t, first.ID, map[string]any{"index": 999})); got == nil || *got != parent.ID {
		t.Errorf("parent after a move without parent_id: %v", got)
	}
	if got := app.siblings(t, parent.ID); !slices.Equal(got, []string{third.ID, second.ID, first.ID}) {
		t.Errorf("children %v", got)
	}
	renamed := app.send(t, "PATCH", "/api/v1/groups/"+first.ID, map[string]any{"name": "First renamed"})
	if got := parentIn(renamed); got == nil || *got != parent.ID {
		t.Errorf("parent after a rename: %v", got)
	}
	if got := parentIn(app.moveGroup(t, second.ID, map[string]any{"index": 0, "parent_id": nil})); got != nil {
		t.Errorf("parent after a move to null: %s", *got)
	}
	if got := app.siblings(t, ""); !slices.Equal(got, []string{second.ID, other.ID, parent.ID}) {
		t.Errorf("top level %v", got)
	}
	if got := app.siblings(t, parent.ID); !slices.Equal(got, []string{third.ID, first.ID}) {
		t.Errorf("children %v", got)
	}
	if got := app.group(t, unrelated.ID); !reflect.DeepEqual(got, untouched) {
		t.Errorf("an unrelated group changed: %+v", got)
	}
}

func TestDeepTreesRejectCyclesAndMoveWhole(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "leaf", "direct")
	chain := []store.Group{app.createGroup(t, "Deep project")}
	for depth := 1; depth <= 12; depth++ {
		chain = append(chain, app.createGroup(t, fmt.Sprintf("Level %d", depth), chain[depth-1].ID))
	}
	root, bottom := chain[0].ID, chain[12].ID
	expectStatus(t, app.bulkMove(t, []string{"leaf"}, bottom, 0), 200)
	expectStatus(t, app.bulkMove(t, []string{"direct"}, root, 0), 200)
	versions := app.versionRows(t)

	before := app.snapshot(t)
	for _, pair := range [][2]string{{root, root}, {root, bottom}, {chain[3].ID, bottom}} {
		expectLibraryError(t, app.moveGroup(t, pair[0], map[string]any{"index": 0, "parent_id": pair[1]}), 409, "group_cycle")
	}
	if app.snapshot(t) != before {
		t.Error("a refused move changed the library")
	}

	archive := app.createGroup(t, "Deep archive").ID
	expectStatus(t, app.moveGroup(t, root, map[string]any{"index": 0, "parent_id": archive}), 200)
	parents := map[string]string{}
	for _, group := range app.library(t).Groups {
		if group.ParentID != nil {
			parents[group.ID] = *group.ParentID
		}
	}
	want := map[string]string{root: archive}
	for index := 1; index < len(chain); index++ {
		want[chain[index].ID] = chain[index-1].ID
	}
	if !maps.Equal(parents, want) {
		t.Errorf("parents %v, want %v", parents, want)
	}
	app.expectDecks(t, bottom, "leaf")
	app.expectDecks(t, root, "direct")
	app.expectDecks(t, "")
	if app.versionRows(t) != versions {
		t.Error("moving a tree changed deck versions")
	}
}

func TestLibraryWritesNeedAuthorization(t *testing.T) {
	app := startLibrary(t)
	app.seedDecks(t, "ready", "deck")
	parent := app.createGroup(t, "Parent")
	group := app.createGroup(t, "Child", parent.ID).ID
	// Each operation can be repeated, except for the created group.
	created := 0
	operations := func() [][3]any {
		created++
		return [][3]any{
			{"POST", "/api/v1/decks/move", map[string]any{"deck_ids": []string{"deck"}, "group_id": nil, "index": 0}},
			{"PUT", "/api/v1/decks/favorites", map[string]any{"deck_ids": []string{"deck"}, "favorite": true}},
			{"PUT", "/api/v1/decks/deck/favorite", map[string]any{"favorite": false}},
			{"POST", "/api/v1/decks/deck/visit", nil},
			{"POST", "/api/v1/decks/deck/move", map[string]any{"group_id": parent.ID, "index": 0}},
			{"PATCH", "/api/v1/decks/deck", map[string]any{"name": "Authorized"}},
			{"PATCH", "/api/v1/groups/" + group, map[string]any{"name": "Authorized"}},
			{"POST", "/api/v1/groups/" + group + "/move", map[string]any{"index": 0, "parent_id": nil}},
			{"POST", "/api/v1/groups", map[string]any{"name": fmt.Sprintf("Created %d", created)}},
		}
	}
	each := func(headers map[string]string, allowed bool) {
		t.Helper()
		for _, operation := range operations() {
			method, path := operation[0].(string), operation[1].(string)
			response := app.Do(t, method, path, headers, operation[2])
			if allowed && response.Status != http.StatusOK && response.Status != http.StatusCreated {
				t.Errorf("%s %s: %d %s", method, path, response.Status, response.Body)
			}
			if !allowed && (response.Status != 401 || string(response.Body) != unauthorized) {
				t.Errorf("%s %s without authorization: %d %s", method, path, response.Status, response.Body)
			}
		}
	}
	same := map[string]string{"Origin": app.URL}

	before := app.snapshot(t)
	expectStatus(t, app.Do(t, "DELETE", "/api/v1/groups/"+group, nil, nil), 401)
	each(nil, false)
	app.Get(t, "/")
	each(nil, false)
	each(map[string]string{"Origin": "https://other.example"}, false)
	// Missing authorization is reported before invalid fields.
	expectBody(t, app.Do(t, "POST", "/api/v1/groups", nil, map[string]any{"name": 7}), 401, unauthorized)
	if app.snapshot(t) != before {
		t.Error("an unauthorized request changed the library")
	}
	each(same, true)

	app.Settings.ConsoleWriteEnabled = false
	each(same, false)
	each(testkit.Auth(), true)
	expectStatus(t, app.Get(t, "/api/v1/library"), 200)
	expectStatus(t, app.send(t, "DELETE", "/api/v1/groups/"+group, nil), 204)
}
