package compare

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"mirageglass/e2e/upgrade"
	"mirageglass/internal/testkit"
)

// writer sends writes that must succeed.
type writer struct {
	t *testing.T
	*server
}

func (w writer) upload(path string, archive []byte, fields map[string]string, want int) string {
	w.t.Helper()
	return w.id(w.Upload(w.t, path, testkit.Auth(), archive, fields), want)
}

func (w writer) send(method, path string, body any, want int) string {
	w.t.Helper()
	return w.id(w.Do(w.t, method, path, testkit.Auth(), body), want)
}

func (w writer) id(response *testkit.Response, want int) string {
	w.t.Helper()
	if response.Status != want {
		w.t.Fatalf("%s answered %d, want %d: %s", w.name, response.Status, want, response.Body)
	}
	var created struct{ ID string }
	if len(response.Body) > 0 {
		response.JSON(w.t, &created)
	}
	return created.ID
}

// Going back to Python must keep everything that was stored before and while
// the Go server ran.
func TestRollbackToPythonKeepsEverything(t *testing.T) {
	t.Parallel()
	storage := t.TempDir()

	first := startPython(t, storage, nil)
	write := writer{t, first}
	deck := write.upload("/api/v1/decks", testkit.MakeZip(t, map[string]string{
		"index.html": page, "assets/style.css": "body{margin:0}", "docs/" + hangul + ".txt": hangul,
	}), map[string]string{"name": hangul, "idempotency_key": "deck-1", "note": hangul}, 201)
	write.upload("/api/v1/decks/"+deck+"/versions", pageZip(t, "<h1>two</h1>"), map[string]string{"idempotency_key": "deck-2"}, 201)
	screens := write.upload("/api/v1/decks", screensZip(t, "<p>home</p>", "<p>detail</p>"),
		map[string]string{"name": "Screens", "idempotency_key": "screens-1"}, 201)
	removed := write.upload("/api/v1/decks", pageZip(t, page), map[string]string{"name": "Removed", "idempotency_key": "removed"}, 201)
	write.upload("/api/v1/decks", []byte("no archive"), map[string]string{"name": "Failed", "idempotency_key": "failed"}, 400)
	failed := first.deckID(t, "Failed")
	first.addThumbnail(t, deck, 1)
	first.addThumbnail(t, deck, 2)
	work := write.send("POST", "/api/v1/groups", object{"name": "Work"}, 201)
	nested := write.send("POST", "/api/v1/groups", object{"name": hangul, "parent_id": work}, 201)
	empty := write.send("POST", "/api/v1/groups", object{"name": "Empty"}, 201)
	write.send("POST", "/api/v1/decks/move", object{"deck_ids": []string{screens, deck}, "group_id": nested, "index": 0}, 200)
	write.send("PUT", "/api/v1/decks/"+deck+"/favorite", object{"favorite": true}, 200)
	write.send("POST", "/api/v1/decks/"+deck+"/visit", nil, 200)
	before := first.snapshot(t, deck, screens, removed, failed)
	first.stop()

	current := startGo(t, storage, nil)
	expectSame(t, "Go after Python", before, current.snapshot(t, deck, screens, removed, failed))
	write = writer{t, current}
	added := write.upload("/api/v1/decks", screensZip(t, "<p>new</p>", "<p>new detail</p>"),
		map[string]string{"name": "Added " + hangul, "idempotency_key": "added-1", "note": "from Go"}, 201)
	write.upload("/api/v1/decks/"+deck+"/versions", testkit.MakeZip(t, map[string]string{
		"index.html": "<h1>three</h1>", hangulPath + "/note.txt": hangul,
	}), map[string]string{"idempotency_key": "deck-3", "note": "third"}, 201)
	write.upload("/api/v1/decks/"+screens+"/versions", []byte("no archive"), map[string]string{"idempotency_key": "screens-2"}, 400)
	write.send("PATCH", "/api/v1/decks/"+deck+"/versions/1", object{"note": hangul + "\nedited"}, 200)
	write.send("POST", "/api/v1/decks/"+deck+"/versions/2/activate", nil, 200)
	write.send("PATCH", "/api/v1/decks/"+screens, object{"name": "Renamed " + hangul}, 200)
	inner := write.send("POST", "/api/v1/groups", object{"name": "Inner", "parent_id": nested}, 201)
	write.send("POST", "/api/v1/groups/"+nested+"/move", object{"index": 0, "parent_id": nil}, 200)
	write.send("PATCH", "/api/v1/groups/"+work, object{"name": "Work " + hangul}, 200)
	write.send("DELETE", "/api/v1/groups/"+empty, nil, 204)
	write.send("POST", "/api/v1/decks/move", object{"deck_ids": []string{added, screens}, "group_id": inner, "index": 0}, 200)
	write.send("POST", "/api/v1/decks/"+failed+"/move", object{"group_id": work, "index": 0}, 200)
	write.send("PUT", "/api/v1/decks/favorites", object{"deck_ids": []string{added, screens}, "favorite": true}, 200)
	write.send("POST", "/api/v1/decks/"+added+"/visit", nil, 200)
	write.send("DELETE", "/api/v1/decks/"+removed, nil, 204)
	changed := current.snapshot(t, deck, screens, added, removed, failed)
	current.stop()

	last := startPython(t, storage, nil)
	expectSame(t, "Python after Go", changed, last.snapshot(t, deck, screens, added, removed, failed))
	// Python also goes on writing.
	write = writer{t, last}
	if again := write.upload("/api/v1/decks", pageZip(t, page), map[string]string{"name": "x", "idempotency_key": "added-1"}, 200); again != added {
		t.Errorf("the key of a deck from Go returned %q, want %q", again, added)
	}
	write.upload("/api/v1/decks/"+added+"/versions", pageZip(t, page), map[string]string{"idempotency_key": "added-2"}, 201)
	write.send("POST", "/api/v1/groups/"+inner+"/move", object{"index": 0, "parent_id": work}, 200)
	write.send("POST", "/api/v1/decks/"+deck+"/move", object{"group_id": nil, "index": 0}, 200)
}

func expectSame(t *testing.T, title string, want, got map[string]upgrade.Answer) {
	t.Helper()
	if opened := want["/api/v1/library"]; opened.Status != http.StatusOK || len(want) < 20 {
		t.Fatalf("%s: only %d answers to compare, library %d", title, len(want), opened.Status)
	}
	paths := maps.Clone(want)
	maps.Copy(paths, got)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		for _, difference := range upgrade.Differences(upgrade.Plain(t, want[path]), upgrade.Plain(t, got[path])) {
			t.Errorf("%s: GET %s: %s", title, path, difference)
		}
	}
}
