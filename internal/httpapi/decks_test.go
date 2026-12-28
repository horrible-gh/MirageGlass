package httpapi_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mirageglass/internal/config"
	"mirageglass/internal/files"
	"mirageglass/internal/store"
	"mirageglass/internal/testkit"
)

// deckApp is a server together with the requests the deck tests repeat.
type deckApp struct {
	*testkit.Instance
	t *testing.T
}

func startDecks(t *testing.T, options testkit.Options) deckApp {
	t.Helper()
	return deckApp{testkit.Start(t, options), t}
}

func (a deckApp) get(path string, status int) *testkit.Response {
	a.t.Helper()
	response := a.Get(a.t, path)
	expectStatus(a.t, response, status)
	return response
}

func (a deckApp) send(method, path string, body any, status int) *testkit.Response {
	a.t.Helper()
	response := a.Do(a.t, method, path, testkit.Auth(), body)
	expectStatus(a.t, response, status)
	return response
}

// upload posts an archive with the token; fields are name-value pairs.
func (a deckApp) upload(path string, archive []byte, status int, fields ...string) *testkit.Response {
	a.t.Helper()
	form := map[string]string{}
	for index := 0; index < len(fields); index += 2 {
		form[fields[index]] = fields[index+1]
	}
	response := a.Upload(a.t, path, testkit.Auth(), archive, form)
	expectStatus(a.t, response, status)
	return response
}

func (a deckApp) deck(response *testkit.Response) (deck store.PublicDeck) {
	a.t.Helper()
	response.JSON(a.t, &deck)
	return deck
}

func (a deckApp) create(archive []byte, key string) string {
	a.t.Helper()
	return a.deck(a.upload("/api/v1/decks", archive, 201, "name", "Test deck", "idempotency_key", key)).ID
}

func (a deckApp) add(deckID string, archive []byte, key string) store.PublicDeck {
	a.t.Helper()
	return a.deck(a.upload("/api/v1/decks/"+deckID+"/versions", archive, 201, "idempotency_key", key))
}

func (a deckApp) expectText(path, want string) {
	a.t.Helper()
	if body := string(a.get(path, 200).Body); !strings.Contains(body, want) {
		a.t.Errorf("%s: %q lacks %q", path, body, want)
	}
}

// expectNoLeftovers checks that no request left a temporary file behind. A
// download removes its archive just after the client has received it.
func (a deckApp) expectNoLeftovers() {
	a.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(a.Settings.TmpDir())
		if err == nil && len(entries) == 0 {
			return
		}
		if err != nil || time.Now().After(deadline) {
			a.t.Errorf("temporary files %v, %v", entries, err)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type versionList struct {
	DeckID        string `json:"deck_id"`
	ActiveVersion *int64 `json:"active_version"`
	LatestVersion *int64 `json:"latest_version"`
	Items         []struct {
		Version  int64  `json:"version"`
		Status   string `json:"status"`
		IsActive bool   `json:"is_active"`
		Note     string `json:"note"`
	} `json:"items"`
}

func (a deckApp) versions(deckID string) (list versionList) {
	a.t.Helper()
	a.get("/api/v1/decks/"+deckID+"/versions", 200).JSON(a.t, &list)
	return list
}

func (a deckApp) fileList(path string) map[string]int64 {
	a.t.Helper()
	var list struct{ Items []files.Entry }
	a.get(path, 200).JSON(a.t, &list)
	paths := []string{}
	sizes := map[string]int64{}
	for _, entry := range list.Items {
		paths = append(paths, entry.Path)
		sizes[entry.Path] = entry.Size
	}
	if !slices.IsSorted(paths) {
		a.t.Errorf("unsorted paths %v", paths)
	}
	return sizes
}

func page(t *testing.T, text string) []byte {
	t.Helper()
	return testkit.MakeZip(t, map[string]string{"index.html": "<!doctype html><html><body>" + text + "</body></html>"})
}

func unzip(t *testing.T, data []byte) (names []string, contents map[string]string) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	contents = map[string]string{}
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, file.Name)
		contents[file.Name] = string(content)
	}
	return names, contents
}

// --- decks ---------------------------------------------------------------------

func TestDeckWritesNeedAuthorization(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	fields := map[string]string{"name": "no token", "idempotency_key": "auth"}
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer nope"}} {
		expectBody(t, app.Upload(t, "/api/v1/decks", headers, page(t, ""), fields), 401, unauthorized)
		expectBody(t, app.Upload(t, "/api/v1/decks/zzzzzzzz/versions", headers, page(t, ""), fields), 401, unauthorized)
		expectBody(t, app.Do(t, "DELETE", "/api/v1/decks/whatever", headers, nil), 401, unauthorized)
		expectBody(t, app.Do(t, "POST", "/api/v1/decks/whatever/versions/1/activate", headers, nil), 401, unauthorized)
	}
	id := app.create(page(t, "console"), "auth")
	note := "/api/v1/decks/" + id + "/versions/1"
	app.get("/", 200)
	body := map[string]string{"note": "Authorized"}
	expectStatus(t, app.Do(t, "PATCH", note, nil, body), 401)
	expectStatus(t, app.Do(t, "PATCH", note, map[string]string{"Origin": "https://other.example"}, body), 401)
	expectStatus(t, app.Do(t, "PATCH", note, map[string]string{"Origin": app.URL}, body), 200)
	app.Settings.ConsoleWriteEnabled = false
	expectStatus(t, app.Do(t, "PATCH", note, map[string]string{"Origin": app.URL}, body), 401)
	app.send("PATCH", note, body, 200)
}

func TestDeckLifecycle(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	const name = "Lifecycle deck \u2014 caf\u00e9 \u30c7\u30c3\u30ad"
	archive := testkit.MakeZip(t, map[string]string{"index.html": "<h1>deck</h1>", "assets/style.css": "body{margin:0}"})
	response := app.upload("/api/v1/decks", archive, 201, "name", name, "idempotency_key", "life")
	deck := app.deck(response)
	root := "/v/" + deck.ID
	if deck.Status != "ready" || deck.Name != name || deck.ViewerURL != root+"/" || *deck.Version != 1 ||
		*deck.LatestVersion != 1 || deck.ThumbURL == nil || *deck.ThumbURL != "/thumbs/"+deck.ID+".png" {
		t.Errorf("deck %s", response.Body)
	}
	expectBody(t, app.get("/api/v1/decks/"+deck.ID, 200), 200, string(response.Body))
	expectBody(t, app.get("/api/v1/decks", 200), 200, `{"items":[`+string(response.Body)+`]}`)

	if location := app.get(root, 307).Header.Get("Location"); location != root+"/" {
		t.Errorf("Location %q", location)
	}
	app.get(root+"/", 200)
	app.expectText(root+"/assets/style.css", "margin")
	if kind := app.get("/thumbs/"+deck.ID+".png", 200).Header.Get("Content-Type"); kind != "image/png" {
		t.Errorf("thumbnail type %q", kind)
	}

	again := app.upload("/api/v1/decks", archive, 200, "name", "ignored", "idempotency_key", "life")
	expectBody(t, again, 200, string(response.Body))

	if body := app.send("DELETE", "/api/v1/decks/"+deck.ID, nil, 204).Body; len(body) != 0 {
		t.Errorf("delete answered %q", body)
	}
	expectBody(t, app.get("/api/v1/decks/"+deck.ID, 404), 404, `{"detail":"not found"}`)
	app.get(root+"/", 404)
	app.send("DELETE", "/api/v1/decks/"+deck.ID, nil, 404)
	expectBody(t, app.get("/api/v1/decks", 200), 200, `{"items":[]}`)
	if _, err := os.Stat(files.DeckDir(app.Settings, deck.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the files are still there: %v", err)
	}
	app.expectNoLeftovers()
}

func TestUnknownDeckIsNotFound(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	for _, path := range []string{"", "/download", "/files", "/versions", "/screens", "/screens/main/versions"} {
		expectBody(t, app.Get(t, "/api/v1/decks/zzzzzzzz"+path), 404, `{"detail":"not found"}`)
	}
	expectBody(t, app.Get(t, "/thumbs/zzzzzzzz.png"), 404, `{"detail":"not found"}`)
	app.upload("/api/v1/decks/zzzzzzzz/versions", page(t, ""), 404, "idempotency_key", "unknown")
	app.send("POST", "/api/v1/decks/zzzzzzzz/versions/1/activate", nil, 404)
	app.send("PATCH", "/api/v1/decks/zzzzzzzz/versions/1", map[string]string{"note": ""}, 404)
}

func TestRejectedDeckReleasesItsKey(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	fields := []string{"name", "Retry", "idempotency_key", "retry"}
	bad := testkit.MakeZip(t, map[string]string{"sub/index.html": ""})
	expectBody(t, app.upload("/api/v1/decks", bad, 400, fields...), 400, `{"detail":"No index.html at the zip root."}`)
	app.upload("/api/v1/decks", []byte("not a zip"), 400, fields...)
	app.expectNoLeftovers()
	deck := app.deck(app.upload("/api/v1/decks", page(t, "good"), 201, fields...))
	app.expectText("/v/"+deck.ID+"/", "good")
	if folders, err := os.ReadDir(app.Settings.DecksDir()); err != nil || len(folders) != 1 {
		t.Errorf("deck folders %v, %v", folders, err)
	}
}

func TestUploadBeyondTheSizeLimitIsNotKept(t *testing.T) {
	app := startDecks(t, testkit.Options{Environ: map[string]string{"MIRAGEGLASS_MAX_ZIP_BYTES": "1000"}})
	var stored int64
	app.Store.SetCheckpoint(func(string) error {
		return filepath.WalkDir(app.Settings.TmpDir(), func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.Name() == "upload.zip" {
				info, _ := entry.Info()
				stored = info.Size()
			}
			return err
		})
	})
	response := app.upload("/api/v1/decks", make([]byte, 5<<20), 400, "name", "Large", "idempotency_key", "large")
	expectBody(t, response, 400, `{"detail":"Zip size limit exceeded."}`)
	if stored != 1001 {
		t.Errorf("%d bytes of the upload were stored", stored)
	}
	app.expectNoLeftovers()
}

func TestUploadFormProblems(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	missing := func(names ...string) string {
		var issues []string
		for _, name := range names {
			issues = append(issues, `{"type":"missing","loc":["body","`+name+`"],"msg":"Field required","input":null}`)
		}
		return `{"detail":[` + strings.Join(issues, ",") + `]}`
	}
	expectBody(t, app.upload("/api/v1/decks", page(t, ""), 422), 422, missing("name", "idempotency_key"))
	expectBody(t, app.upload("/api/v1/decks", page(t, ""), 422, "name", "", "idempotency_key", "a"), 422, missing("name"))
	expectBody(t, app.send("POST", "/api/v1/decks", nil, 422), 422, missing("file", "name", "idempotency_key"))
	expectBody(t, app.send("POST", "/api/v1/decks", map[string]string{"name": "a"}, 422), 422,
		missing("file", "name", "idempotency_key"))
	expectBody(t, app.send("POST", "/api/v1/decks/zzzzzzzz/versions", nil, 422), 422, missing("file", "idempotency_key"))

	post := func(contentType, body string) *testkit.Response {
		headers := testkit.Auth()
		headers["Content-Type"] = contentType
		return app.Do(t, "POST", "/api/v1/decks", headers, body)
	}
	expectBody(t, post("application/x-www-form-urlencoded", "name=a&idempotency_key=b"), 422, missing("file"))
	expectBody(t, post("multipart/form-data", ""), 400, `{"detail":"Missing boundary in multipart."}`)
	expectStatus(t, post("multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\ncut"), 400)
	text := post("multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\ntext\r\n--x--\r\n")
	expectStatus(t, text, 422)
	if !bytes.Contains(text.Body, []byte(`"type":"value_error","loc":["body","file"]`)) {
		t.Errorf("text instead of a file: %s", text.Body)
	}
	expectBody(t, app.get("/api/v1/decks", 200), 200, `{"items":[]}`)
	app.expectNoLeftovers()
}

func TestDownloadRoundTripAndFileList(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	source := map[string]string{
		"index.html": "<p>round trip</p>", "assets/images/pixel.txt": "nested asset",
		"assets/style.css": "body{color:#123}", "\ud654\uba74/a b.txt": "\ud55c\uae00",
	}
	id := app.create(testkit.MakeZip(t, source), "download")
	sizes := map[string]int64{}
	for path, content := range source {
		sizes[path] = int64(len(content))
	}
	if got := app.fileList("/api/v1/decks/" + id + "/files"); !reflect.DeepEqual(got, sizes) {
		t.Errorf("files %v", got)
	}

	response := app.get("/api/v1/decks/"+id+"/download", 200)
	for header, want := range map[string]string{
		"Content-Type": "application/zip", "Content-Disposition": `attachment; filename="` + id + `.zip"`,
		"Cache-Control": "no-store", "Accept-Ranges": "bytes",
	} {
		if got := response.Header.Get(header); got != want {
			t.Errorf("%s: %q, want %q", header, got, want)
		}
	}
	names, contents := unzip(t, response.Body)
	if !slices.Equal(names, slices.Sorted(maps.Keys(source))) || !reflect.DeepEqual(contents, source) {
		t.Errorf("archive %v", contents)
	}
	app.expectNoLeftovers()

	copied := app.create(response.Body, "download-copy")
	if copied == id {
		t.Error("the copy has the ID of its source")
	}
	expectBody(t, app.Get(t, "/v/"+copied+"/index.html"), 200, source["index.html"])
}

func TestReadsOfADeckThatIsNotReady(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, ""), "not-ready")
	if err := app.Store.SetVersionStatus(id, 1, store.StatusProcessing, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/download", "/files", "/screens"} {
		expectBody(t, app.Get(t, "/api/v1/decks/"+id+path), 409, `{"detail":"deck is not ready"}`)
		expectBody(t, app.Get(t, "/api/v1/decks/"+id+path+"?version=1"), 409, `{"detail":"version is not ready"}`)
	}
	app.send("POST", "/api/v1/decks/"+id+"/versions/1/activate", nil, 409)
	app.get("/v/"+id+"/", 404)
	app.get("/thumbs/"+id+".png", 404)
}

func TestReadsWithoutSourceFiles(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, ""), "no-source")
	if err := os.RemoveAll(files.VersionSrcDir(app.Settings, id, 1)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/download", "/files"} {
		expectBody(t, app.Get(t, "/api/v1/decks/"+id+path), 404, `{"detail":"source files not found"}`)
	}
	app.expectNoLeftovers()
}

func TestCaptureFailureDoesNotBlockTheRegistration(t *testing.T) {
	var captured string
	app := startDecks(t, testkit.Options{Capture: func(htmlPath, _ string, _ *config.Settings) bool {
		captured = filepath.ToSlash(htmlPath)
		return false
	}})
	archive := testkit.MakeZip(t, map[string]string{
		"screens.json": `{"screens":[{"key":"b","tag":"B","entry":"b/index.html"},{"key":"a","tag":"A","entry":"a.html"}]}`,
		"a.html":       "a", "b/index.html": "b",
	})
	deck := app.deck(app.upload("/api/v1/decks", archive, 201, "name", "Plain", "idempotency_key", "capture"))
	if deck.Status != "ready" || deck.ThumbURL != nil || !strings.HasSuffix(captured, "/src/b/index.html") {
		t.Errorf("deck %+v, captured %s", deck, captured)
	}
	app.get("/thumbs/"+deck.ID+".png", 404)
}

// --- versions --------------------------------------------------------------------

func TestNewVersionSwitchesTheSharedLink(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "first version"), "switch-1")
	app.expectText("/v/"+id+"/", "first version")
	deck := app.add(id, page(t, "second version"), "switch-2")
	if deck.ID != id || *deck.Version != 2 || *deck.LatestVersion != 2 {
		t.Errorf("deck %+v", deck)
	}
	app.expectText("/v/"+id+"/", "second version")

	again := app.deck(app.upload("/api/v1/decks/"+id+"/versions", page(t, "ignored"), 200, "idempotency_key", "switch-2"))
	if *again.LatestVersion != 2 {
		t.Errorf("a repeated upload made version %d", *again.LatestVersion)
	}
	app.expectText("/v/"+id+"/", "second version")

	list := app.versions(id)
	if list.DeckID != id || *list.ActiveVersion != 2 || *list.LatestVersion != 2 || len(list.Items) != 2 ||
		list.Items[0].Version != 1 || list.Items[0].IsActive || list.Items[1].Version != 2 || !list.Items[1].IsActive {
		t.Errorf("versions %+v", list)
	}
}

func TestOrganizingDecksKeepsLinksAndTheDeckList(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "first version"), "organize-1")
	app.add(id, page(t, "second version"), "organize-2")
	app.create(page(t, "another deck"), "organize-3")
	listed := func() []store.PublicDeck {
		t.Helper()
		var list struct{ Items []store.PublicDeck }
		app.get("/api/v1/decks", 200).JSON(t, &list)
		return list.Items
	}
	order := func() (ids []string) {
		t.Helper()
		for _, deck := range listed() {
			ids = append(ids, deck.ID)
		}
		return ids
	}
	wantOrder, versions := order(), string(app.get("/api/v1/decks/"+id+"/versions", 200).Body)
	if len(wantOrder) != 2 {
		t.Fatalf("decks %v", wantOrder)
	}
	unchanged := func(after string) {
		t.Helper()
		app.expectText("/v/"+id+"/", "second version")
		app.expectText("/v/"+id+"/v1/", "first version")
		expectBody(t, app.Get(t, "/api/v1/decks/"+id+"/versions"), 200, versions)
		if got := order(); !slices.Equal(got, wantOrder) {
			t.Errorf("deck list after %s: %v, want %v", after, got, wantOrder)
		}
	}
	createGroup := func(body map[string]any) string {
		t.Helper()
		var group store.Group
		app.send("POST", "/api/v1/groups", body, 201).JSON(t, &group)
		return group.ID
	}

	parent := createGroup(map[string]any{"name": "Parent"})
	child := createGroup(map[string]any{"name": "Child", "parent_id": parent})
	app.send("POST", "/api/v1/decks/"+id+"/move", map[string]any{"group_id": child, "index": 0}, 200)
	unchanged("moving the deck")
	app.send("POST", "/api/v1/groups/"+child+"/move", map[string]any{"index": 0, "parent_id": nil}, 200)
	unchanged("moving its group")
	app.send("POST", "/api/v1/decks/move", map[string]any{"deck_ids": []string{id}, "group_id": nil, "index": 0}, 200)
	app.send("DELETE", "/api/v1/groups/"+child, nil, 204)
	unchanged("deleting its group")

	// The viewer was opened above, but only an explicit visit is recorded.
	if deck := app.deck(app.get("/api/v1/decks/"+id, 200)); deck.LastViewedAt != nil || deck.Favorite {
		t.Errorf("before the visit: %+v", deck)
	}
	app.send("PUT", "/api/v1/decks/"+id+"/favorite", map[string]any{"favorite": true}, 200)
	visited := app.deck(app.send("POST", "/api/v1/decks/"+id+"/visit", nil, 200)).LastViewedAt
	if visited == nil {
		t.Fatal("the visit has no time")
	}
	reads := []store.PublicDeck{app.deck(app.get("/api/v1/decks/"+id, 200))}
	for _, deck := range listed() {
		if deck.ID == id {
			reads = append(reads, deck)
		}
	}
	for _, deck := range reads {
		if !deck.Favorite || deck.LastViewedAt == nil || *deck.LastViewedAt != *visited {
			t.Errorf("after the visit: %+v", deck)
		}
	}
	if len(reads) != 2 {
		t.Errorf("the deck was read %d times", len(reads))
	}
	unchanged("the favorite and the visit")
}

func TestFailedUploadLeavesTheActiveVersion(t *testing.T) {
	broken := false
	app := startDecks(t, testkit.Options{Capture: func(htmlPath, pngPath string, settings *config.Settings) bool {
		if broken {
			panic("injected")
		}
		return testkit.FakeCapture(htmlPath, pngPath, settings)
	}})
	id := app.create(page(t, "good version"), "fail-1")
	expectUntouched := func(what string) {
		t.Helper()
		if deck := app.deck(app.get("/api/v1/decks/"+id, 200)); *deck.Version != 1 || *deck.LatestVersion != 2 {
			t.Errorf("%s: deck %+v", what, deck)
		}
		if list := app.versions(id); list.Items[1].Status != "failed" {
			t.Errorf("%s: versions %+v", what, list)
		}
		app.expectText("/v/"+id+"/", "good version")
		app.get("/v/"+id+"/v2/", 409)
		app.send("POST", "/api/v1/decks/"+id+"/versions/2/activate", nil, 409)
		if _, err := os.Stat(files.VersionDir(app.Settings, id, 2)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: files of the failed version: %v", what, err)
		}
		app.expectNoLeftovers()
	}
	path := "/api/v1/decks/" + id + "/versions"
	app.upload(path, testkit.MakeZip(t, map[string]string{"sub/index.html": ""}), 400, "idempotency_key", "fail-2")
	expectUntouched("rejected archive")

	const failed = `{"detail":"Failed to process the upload."}`
	broken = true
	expectBody(t, app.upload(path, page(t, "bad"), 500, "idempotency_key", "fail-2"), 500, failed)
	expectUntouched("panic during the capture")
	broken = false

	app.Store.SetCheckpoint(func(name string) error {
		if name == "version_finish.after_ready" {
			return errors.New("injected")
		}
		return nil
	})
	expectBody(t, app.upload(path, page(t, "bad"), 500, "idempotency_key", "fail-2"), 500, failed)
	expectUntouched("failure after the files were moved")
	app.Store.SetCheckpoint(nil)

	if deck := app.add(id, page(t, "repaired"), "fail-2"); *deck.Version != 2 {
		t.Errorf("deck %+v", deck)
	}
	app.expectText("/v/"+id+"/", "repaired")
}

func TestDeckDeletedDuringAnUploadLeavesNoFiles(t *testing.T) {
	var remove func()
	app := startDecks(t, testkit.Options{Capture: func(string, string, *config.Settings) bool {
		if remove != nil {
			remove()
		}
		return false
	}})
	id := app.create(page(t, ""), "gone-1")
	remove = func() { app.send("DELETE", "/api/v1/decks/"+id, nil, 204) }
	app.upload("/api/v1/decks/"+id+"/versions", page(t, ""), 500, "idempotency_key", "gone-2")
	if folders, err := os.ReadDir(app.Settings.DecksDir()); err != nil || len(folders) != 0 {
		t.Errorf("deck folders %v, %v", folders, err)
	}
	app.expectNoLeftovers()
}

func TestReadSpecificVersion(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "orig"), "read-1")
	app.add(id, testkit.MakeZip(t, map[string]string{"index.html": "latest", "assets/x.txt": "two"}), "read-2")
	base := "/api/v1/decks/" + id

	expectName := func(path, want string) []byte {
		t.Helper()
		response := app.get(path, 200)
		if got := response.Header.Get("Content-Disposition"); got != `attachment; filename="`+want+`"` {
			t.Errorf("%s: %q", path, got)
		}
		return response.Body
	}
	expectName(base+"/download", id+".zip")
	expectName(base+"/download?version=2", id+"_v2.zip")
	first := expectName(base+"/download?version=1", id+"_v1.zip")
	if _, contents := unzip(t, first); !strings.Contains(contents["index.html"], "orig") {
		t.Errorf("version 1: %v", contents)
	}
	if got := app.fileList(base + "/files?version=1"); len(got) != 1 {
		t.Errorf("files of version 1: %v", got)
	}
	expectBody(t, app.Get(t, base+"/files?version=99"), 404, `{"detail":"version not found"}`)
	expectStatus(t, app.Get(t, base+"/files?version=x"), 422)

	if deck := app.add(id, first, "read-3"); *deck.Version != 3 {
		t.Errorf("deck %+v", deck)
	}
	app.expectText("/v/"+id+"/", "orig")
}

func TestRollbackActivatesAnEarlierVersion(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "page one"), "roll-1")
	app.add(id, page(t, "page two"), "roll-2")
	deck := app.deck(app.send("POST", "/api/v1/decks/"+id+"/versions/1/activate", nil, 200))
	if *deck.Version != 1 || *deck.LatestVersion != 2 {
		t.Errorf("deck %+v", deck)
	}
	app.expectText("/v/"+id+"/", "page one")
	missing := app.send("POST", "/api/v1/decks/"+id+"/versions/9/activate", nil, 404)
	expectBody(t, missing, 404, `{"detail":"version not found"}`)
	app.send("POST", "/api/v1/decks/"+id+"/versions/x/activate", nil, 422)
}

func TestVersionNotes(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.deck(app.upload("/api/v1/decks", page(t, "First"), 201,
		"name", "Notes", "idempotency_key", "notes-1", "note", "First note")).ID
	path := "/api/v1/decks/" + id + "/versions"
	app.upload(path, page(t, "Second"), 201, "idempotency_key", "notes-2", "note", "Second note")
	app.upload(path, page(t, "Ignored"), 200, "idempotency_key", "notes-2", "note", "Ignored note")
	notes := func() (list []string) {
		for _, item := range app.versions(id).Items {
			list = append(list, item.Note)
		}
		return list
	}
	if got := notes(); !slices.Equal(got, []string{"First note", "Second note"}) {
		t.Errorf("notes %q", got)
	}
	before := app.get("/v/"+id+"/v1/", 200).Body

	const text = "Updated summary\nSecond line"
	var changed map[string]any
	app.send("PATCH", path+"/1", map[string]string{"note": text}, 200).JSON(t, &changed)
	if changed["note"] != text || changed["is_active"] != false || changed["version"] != 1.0 ||
		changed["status"] != "ready" || changed["has_thumb"] != true || changed["created_at"] == nil || len(changed) != 6 {
		t.Errorf("version %v", changed)
	}
	expectBody(t, app.Get(t, "/v/"+id+"/v1/"), 200, string(before))
	var history versionList
	app.get("/api/v1/decks/"+id+"/screens/main/versions", 200).JSON(t, &history)
	if history.Items[0].Note != text || history.Items[1].Note != "Second note" {
		t.Errorf("history %+v", history)
	}
	app.send("PATCH", path+"/1", map[string]string{"note": ""}, 200)
	app.send("PATCH", path+"/1", map[string]string{"note": strings.Repeat("\ud55c", 4000)}, 200)

	for _, note := range []any{strings.Repeat("x", 4001), "a\x00b", 42, nil} {
		app.send("PATCH", path+"/1", map[string]any{"note": note}, 422)
	}
	expectBody(t, app.send("PATCH", path+"/99", map[string]string{"note": "Missing"}, 404), 404,
		`{"detail":{"code":"not_found","message":"version not found"}}`)

	invalid := app.upload(path, page(t, ""), 422, "idempotency_key", "notes-3", "note", strings.Repeat("\ud55c", 4001))
	if !bytes.Contains(invalid.Body, []byte(`"code":"invalid_note"`)) {
		t.Errorf("invalid note: %s", invalid.Body)
	}
	if got := len(notes()); got != 2 {
		t.Errorf("%d versions after a refused note", got)
	}
}

// --- concurrency -----------------------------------------------------------------

// uploadTogether sends the same number of uploads at once, one per key.
func (a deckApp) uploadTogether(path string, keys []string) []*testkit.Response {
	responses := make([]*testkit.Response, len(keys))
	var group sync.WaitGroup
	for index, key := range keys {
		archive := page(a.t, fmt.Sprintf("upload %d", index))
		fields := map[string]string{"name": "Together", "idempotency_key": key}
		group.Go(func() {
			responses[index] = a.Upload(a.t, path, testkit.Auth(), archive, fields)
		})
	}
	group.Wait()
	return responses
}

func TestConcurrentUploadsWithOneKeyMakeOneDeck(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	keys := slices.Repeat([]string{"same"}, 8)
	// The first round starts with an unused key, the second with a failed one.
	for round := 1; round <= 2; round++ {
		ids, created := map[string]bool{}, 0
		for _, response := range app.uploadTogether("/api/v1/decks", keys) {
			if response.Status == 201 {
				created++
			} else if response.Status != 200 {
				t.Errorf("round %d: %d %s", round, response.Status, response.Body)
			}
			ids[app.deck(response).ID] = true
		}
		if created != 1 || len(ids) != 1 {
			t.Errorf("round %d: %d created, decks %v", round, created, ids)
		}
		folders, err := os.ReadDir(app.Settings.DecksDir())
		if err != nil || len(folders) != 1 || !ids[folders[0].Name()] {
			t.Errorf("round %d: deck folders %v, %v", round, folders, err)
		}
		reason := "injected"
		for id := range ids {
			if err := app.Store.SetVersionStatus(id, 1, store.StatusFailed, &reason); err != nil {
				t.Fatal(err)
			}
		}
	}
	app.expectNoLeftovers()
}

func TestConcurrentVersionsOfOneDeck(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "base"), "together")
	var keys []string
	for index := range 8 {
		keys = append(keys, fmt.Sprintf("together-%d", index))
	}
	for _, response := range app.uploadTogether("/api/v1/decks/"+id+"/versions", keys) {
		expectStatus(t, response, 201)
	}
	list := app.versions(id)
	contents := map[string]bool{}
	for index, item := range list.Items {
		if item.Version != int64(index+1) || item.Status != "ready" {
			t.Errorf("version %+v at %d", item, index)
		}
		contents[string(app.get(fmt.Sprintf("/v/%s/v%d/", id, item.Version), 200).Body)] = true
	}
	if len(list.Items) != 9 || len(contents) != 9 || *list.LatestVersion != 9 {
		t.Errorf("%d versions with %d contents", len(list.Items), len(contents))
	}
	app.expectNoLeftovers()
}

// --- screens ---------------------------------------------------------------------

func screensZip(t *testing.T, contents map[string]string, entries ...string) []byte {
	t.Helper()
	var screens []files.Screen
	for _, entry := range entries {
		key, _, _ := strings.Cut(entry, "/")
		screens = append(screens, files.Screen{Key: key, Tag: strings.ToUpper(key), Entry: entry})
	}
	manifest, err := json.Marshal(map[string]any{"screens": screens})
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"screens.json": string(manifest)}
	maps.Copy(all, contents)
	return testkit.MakeZip(t, all)
}

func TestPlainArchiveHasOneScreen(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(page(t, "solo"), "plain")
	base := "/api/v1/decks/" + id + "/screens"
	expectBody(t, app.Get(t, base), 200,
		`{"deck_id":"`+id+`","version":1,"items":[{"key":"main","tag":"Test deck","viewer_path":""}]}`)
	var history versionList
	app.get(base+"/main/versions", 200).JSON(t, &history)
	if len(history.Items) != 1 || history.Items[0].Version != 1 || !history.Items[0].IsActive {
		t.Errorf("history %+v", history)
	}
	expectBody(t, app.Get(t, base+"/missing/versions"), 404, `{"detail":"screen not found"}`)
}

func TestManifestRegistersScreens(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(screensZip(t, map[string]string{
		"overview/index.html": "overview v1", "settings/start.html": "settings v1",
	}, "overview/index.html", "settings/start.html"), "screens")
	expectBody(t, app.Get(t, "/api/v1/decks/"+id+"/screens?version=1"), 200, `{"deck_id":"`+id+`","version":1,"items":[`+
		`{"key":"overview","tag":"OVERVIEW","viewer_path":"overview/"},`+
		`{"key":"settings","tag":"SETTINGS","viewer_path":"settings/start.html"}]}`)
	app.expectText("/v/"+id+"/overview/", "overview v1")
	app.expectText("/v/"+id+"/settings/start.html", "settings v1")
}

func TestManifestProblemsAreRejected(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	for key, archive := range map[string][]byte{
		"missing entry": screensZip(t, nil, "a/index.html"),
		"duplicate key": screensZip(t, map[string]string{"a/index.html": "x", "a/b.html": "y"}, "a/index.html", "a/b.html"),
	} {
		app.upload("/api/v1/decks", archive, 400, "name", "Bad", "idempotency_key", key)
	}
}

func TestScreenHistoryCountsOnlyItsOwnChanges(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	version := func(a, b string) []byte {
		return screensZip(t, map[string]string{"a/index.html": a, "b/index.html": b}, "a/index.html", "b/index.html")
	}
	id := app.create(version("a-1", "b-1"), "history-1")
	app.add(id, version("a-2", "b-1"), "history-2")
	app.add(id, version("a-2", "b-3"), "history-3")

	expect := func(key string, active int64, deckVersions ...int64) {
		t.Helper()
		var history struct {
			ScreenKey     string `json:"screen_key"`
			ActiveVersion int64  `json:"active_version"`
			LatestVersion int64  `json:"latest_version"`
			Items         []struct {
				Version     int64 `json:"version"`
				DeckVersion int64 `json:"deck_version"`
				IsActive    bool  `json:"is_active"`
			} `json:"items"`
		}
		app.get("/api/v1/decks/"+id+"/screens/"+key+"/versions", 200).JSON(t, &history)
		if history.ScreenKey != key || history.ActiveVersion != active ||
			history.LatestVersion != int64(len(deckVersions)) || len(history.Items) != len(deckVersions) {
			t.Fatalf("history of %s: %+v", key, history)
		}
		for index, item := range history.Items {
			number := int64(index + 1)
			if item.Version != number || item.DeckVersion != deckVersions[index] || item.IsActive != (number == active) {
				t.Errorf("history of %s: %+v", key, history)
			}
		}
	}
	// "a" is unchanged since version 2 and stays active there.
	expect("a", 2, 1, 2)
	expect("b", 2, 1, 3)
	app.send("POST", "/api/v1/decks/"+id+"/versions/2/activate", nil, 200)
	expect("a", 2, 1, 2)
	expect("b", 1, 1, 3)
}
