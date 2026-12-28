// Package library drives the library screen of the built executable in a real
// browser. It has tests only.
package library

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mirageglass/internal/testkit"
)

// waitLimit bounds the waits for something that the server or the page does.
const waitLimit = 20 * time.Second

// ungrouped stands for the decks without a group where a group ID is expected.
const ungrouped = ""

var (
	// binFolder holds the executable that all tests of the package share.
	binFolder  string
	executable string
	buildOnce  sync.Once
	// browserSlots limits how many browsers run at the same time.
	browserSlots = make(chan struct{}, 2)
)

func TestMain(m *testing.M) {
	folder, err := os.MkdirTemp("", "mirageglass-library-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binFolder = folder
	code := m.Run()
	os.RemoveAll(folder)
	os.Exit(code)
}

// builtExecutable builds on the first call and returns the path.
func builtExecutable(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		built := testkit.Build(t)
		// The folder of the build ends with this test. Moving the file, unlike
		// copying it, never leaves it open for writing while a parallel test
		// starts a process, which would keep the executable from starting.
		moved := filepath.Join(binFolder, filepath.Base(built))
		if err := os.Rename(built, moved); err != nil {
			t.Fatal(err)
		}
		executable = moved
	})
	if executable == "" {
		t.Fatal("the executable was not built")
	}
	return executable
}

// --- values ---------------------------------------------------------------------

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
}

// waitEqual reads until the value is the wanted one, or ends the test.
func waitEqual[T any](t *testing.T, what string, want T, read func() T) {
	t.Helper()
	got := read()
	for deadline := time.Now().Add(waitLimit); !reflect.DeepEqual(got, want); got = read() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: got %+v after %v, want %+v", what, got, waitLimit, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// sorted returns the IDs in an order that does not depend on their positions.
func sorted(ids ...string) []string { return slices.Sorted(slices.Values(ids)) }

// --- server ---------------------------------------------------------------------

type deck struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	GroupID      *string `json:"group_id"`
	SortOrder    int     `json:"sort_order"`
	Favorite     bool    `json:"favorite"`
	LastViewedAt *string `json:"last_viewed_at"`
}

type group struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parent_id"`
	Decks    []deck  `json:"decks"`
}

type libraryData struct {
	Groups    []group `json:"groups"`
	Ungrouped struct {
		Decks []deck `json:"decks"`
	} `json:"ungrouped"`
}

type version struct {
	Version int    `json:"version"`
	Status  string `json:"status"`
	Note    string `json:"note"`
}

type versionList struct {
	ActiveVersion int       `json:"active_version"`
	Items         []version `json:"items"`
}

// section returns the deck IDs of a group, or of the ungrouped decks, in order.
func (l libraryData) section(t *testing.T, groupID string) []string {
	t.Helper()
	decks := l.Ungrouped.Decks
	if groupID != ungrouped {
		decks = l.group(t, groupID).Decks
	}
	return deckIDs(decks)
}

func (l libraryData) group(t *testing.T, id string) group {
	t.Helper()
	index := slices.IndexFunc(l.Groups, func(item group) bool { return item.ID == id })
	if index < 0 {
		t.Fatalf("the library has no group %s", id)
	}
	return l.Groups[index]
}

func deckIDs(decks []deck) []string {
	ids := []string{}
	for _, item := range decks {
		ids = append(ids, item.ID)
	}
	return ids
}

// server is a running executable, used as an automation client would.
type server struct {
	t       *testing.T
	process *testkit.Process
	token   string
}

// startServer runs the executable with a storage folder of its own. The
// environment entries are added to its settings.
func startServer(t *testing.T, environ map[string]string) *server {
	t.Helper()
	path := builtExecutable(t)
	s := &server{t: t, token: "library-flow-token"}
	settings := map[string]string{
		"MIRAGEGLASS_STORAGE": filepath.Join(t.TempDir(), "storage"),
		"MIRAGEGLASS_TOKEN":   s.token,
		// Thumbnails would start one more browser for every upload. This
		// program refuses the arguments of a browser and ends at once, so decks
		// are registered without a thumbnail.
		"MIRAGEGLASS_BROWSER": path,
	}
	for name, value := range environ {
		settings[name] = value
	}
	s.process = testkit.StartExecutable(t, path, settings)
	t.Cleanup(func() {
		// A process cannot be interrupted on Windows, only killed.
		if err := s.process.Interrupt(t); err != nil && runtime.GOOS != "windows" {
			t.Errorf("the server ended with %v:\n%s", err, s.process.Output())
		}
	})
	return s
}

func (s *server) url() string { return s.process.URL }

func (s *server) headers() map[string]string {
	return map[string]string{"Authorization": "Bearer " + s.token}
}

func (s *server) check(what string, response *testkit.Response, status int) *testkit.Response {
	s.t.Helper()
	if response.Status != status {
		s.t.Fatalf("%s: status %d, want %d: %s", what, response.Status, status, response.Body)
	}
	return response
}

// send sends a request with the operation token and checks the status.
func (s *server) send(method, path string, body any, status int) *testkit.Response {
	s.t.Helper()
	return s.check(method+" "+path, s.process.Do(s.t, method, path, s.headers(), body), status)
}

func (s *server) upload(path string, archive []byte, fields map[string]string) *testkit.Response {
	s.t.Helper()
	return s.check("upload to "+path, s.process.Upload(s.t, path, s.headers(), archive, fields), http.StatusCreated)
}

func (s *server) read(path string, target any) {
	s.t.Helper()
	s.send(http.MethodGet, path, nil, http.StatusOK).JSON(s.t, target)
}

func (s *server) library() libraryData {
	s.t.Helper()
	var data libraryData
	s.read("/api/v1/library", &data)
	return data
}

// everything returns the whole library response, to compare all its fields.
func (s *server) everything() any {
	s.t.Helper()
	var data any
	s.read("/api/v1/library", &data)
	return data
}

func (s *server) section(groupID string) []string {
	s.t.Helper()
	return s.library().section(s.t, groupID)
}

func (s *server) groupIDs() []string {
	s.t.Helper()
	ids := []string{}
	for _, item := range s.library().Groups {
		ids = append(ids, item.ID)
	}
	return ids
}

func (s *server) deck(id string) deck {
	s.t.Helper()
	var data deck
	s.read("/api/v1/decks/"+id, &data)
	return data
}

func (s *server) versions(id string) versionList {
	s.t.Helper()
	var data versionList
	s.read("/api/v1/decks/"+id+"/versions", &data)
	return data
}

func (s *server) createGroup(name string) group {
	s.t.Helper()
	return s.postGroup(map[string]any{"name": name})
}

func (s *server) createSubgroup(name, parentID string) group {
	s.t.Helper()
	return s.postGroup(map[string]any{"name": name, "parent_id": parentID})
}

func (s *server) postGroup(body map[string]any) group {
	s.t.Helper()
	var created group
	s.send(http.MethodPost, "/api/v1/groups", body, http.StatusCreated).JSON(s.t, &created)
	return created
}

// createDeck registers a deck whose only page shows its name.
func (s *server) createDeck(name, key string) deck {
	s.t.Helper()
	return s.createDeckFrom(name, key, testkit.MakeZip(s.t, map[string]string{
		"index.html": "<!doctype html><html><body>" + name + "</body></html>",
	}))
}

func (s *server) createDeckFrom(name, key string, archive []byte) deck {
	s.t.Helper()
	var created deck
	s.upload("/api/v1/decks", archive, map[string]string{"name": name, "idempotency_key": key}).JSON(s.t, &created)
	return created
}

func (s *server) moveDeck(id, groupID string, index int) {
	s.t.Helper()
	var target any
	if groupID != ungrouped {
		target = groupID
	}
	s.send(http.MethodPost, "/api/v1/decks/"+id+"/move",
		map[string]any{"group_id": target, "index": index}, http.StatusOK)
}

func (s *server) moveDecks(ids []string, groupID string) {
	s.t.Helper()
	s.send(http.MethodPost, "/api/v1/decks/move",
		map[string]any{"deck_ids": ids, "group_id": groupID, "index": 0}, http.StatusOK)
}

func (s *server) setFavorite(id string, favorite bool) {
	s.t.Helper()
	s.send(http.MethodPut, "/api/v1/decks/"+id+"/favorite", map[string]any{"favorite": favorite}, http.StatusOK)
}

// --- browser --------------------------------------------------------------------

// required turns skipping into a failure: without a browser these tests would
// check nothing.
type required struct{ testing.TB }

func (r required) Skip(reason ...any) {
	r.Helper()
	r.Fatal(reason...)
}

// launchBrowser waits for a free slot and starts a browser for the test.
func launchBrowser(t *testing.T) *testkit.Browser {
	t.Helper()
	browserSlots <- struct{}{}
	// This runs after the browser has been closed.
	t.Cleanup(func() { <-browserSlots })
	return testkit.LaunchBrowser(required{t})
}

// console is a page of the browser that shows the console of a server.
type console struct {
	*testkit.Page
	t      *testing.T
	server *server
}

// openConsole starts a browser and opens the library screen.
func openConsole(t *testing.T, s *server, options testkit.ContextOptions) *console {
	t.Helper()
	c := newConsole(t, s, options)
	c.Goto(s.url() + "/")
	c.Locator("#library").ExpectVisible()
	return c
}

// newConsole starts a browser with an empty page.
func newConsole(t *testing.T, s *server, options testkit.ContextOptions) *console {
	t.Helper()
	return &console{launchBrowser(t).NewContext(options).NewPage(), t, s}
}

func size(width, height int64) testkit.ContextOptions {
	return testkit.ContextOptions{Width: width, Height: height}
}

func (c *console) project(id string) *testkit.Locator {
	return c.Locator(`#project-nav .project-item[data-group-id="` + id + `"]`)
}

func (c *console) cards() *testkit.Locator { return c.Locator("#lib-groups .lib-card") }

func (c *console) card(id string) *testkit.Locator {
	return c.Locator(`#lib-groups .lib-card[data-deck-id="` + id + `"]`)
}

func (c *console) menuAction(action string) *testkit.Locator {
	return c.Locator(`.lib-menu-item[data-action="` + action + `"]`)
}

// label returns a text of the console by its key.
func (c *console) label(key string) string {
	c.t.Helper()
	var text string
	c.Evaluate("key => t(key)", &text, key)
	return text
}

// zoom returns the zoom style of an element.
func (c *console) zoom(css string) string {
	c.t.Helper()
	var value string
	c.Locator(css).Evaluate("element => element.style.zoom", &value)
	return value
}

func (c *console) expectAttributeSet(css, name string) {
	c.t.Helper()
	if value, _ := c.Locator(css).Attribute(name); value == "" {
		c.t.Fatalf("%s has no %s", css, name)
	}
}

// settle waits until the page has finished a move or an upload and shows the
// library that it loaded afterwards.
func (c *console) settle() {
	c.t.Helper()
	c.WaitForFunction(`() => !organizationMoveInFlight && !uploadInFlight &&
		!document.getElementById('library-refresh').disabled`)
}

func (c *console) chooseScope(groupID string) {
	c.t.Helper()
	if groupID == ungrouped {
		c.Locator("#nav-ungrouped").Click()
	} else {
		c.project(groupID).Locator(".side-link").Click()
	}
	c.Locator("#lib-sort").SelectOption("manual")
}

// projectIDs returns the groups in the sidebar in their visible order.
func (c *console) projectIDs() []string {
	c.t.Helper()
	var ids []string
	c.Locator("#project-nav .project-item").EvaluateAll("groups => groups.map(group => group.dataset.groupId)", &ids)
	return ids
}

// shownSection returns the visible cards of a group in their visible order.
func (c *console) shownSection(groupID string) []string {
	c.t.Helper()
	var ids []string
	c.Locator(`#lib-groups .lib-card[data-group-id="`+groupID+`"]`).
		EvaluateAll("cards => cards.map(card => card.dataset.deckId)", &ids)
	return ids
}

// expectSection waits until the server has the order, then opens the section and
// compares all its cards.
func (c *console) expectSection(groupID string, want []string) {
	c.t.Helper()
	waitEqual(c.t, fmt.Sprintf("section %q on the server", groupID), want,
		func() []string { return c.server.section(groupID) })
	c.settle()
	c.chooseScope(groupID)
	for more := c.Locator("#load-more"); more.IsVisible(); {
		more.Click()
	}
	c.cards().ExpectCount(len(want))
	equal(c.t, fmt.Sprintf("section %q on the page", groupID), c.shownSection(groupID), want)
}

// expectServerState compares every section with the server and returns the whole
// library response.
func (c *console) expectServerState() any {
	c.t.Helper()
	everything, library := c.server.everything(), c.server.library()
	groupIDs := []string{}
	for _, item := range library.Groups {
		groupIDs = append(groupIDs, item.ID)
	}
	waitEqual(c.t, "the projects on the page", groupIDs, c.projectIDs)
	// Ungrouped is a scope of its own, never a real project row.
	c.Locator("#nav-ungrouped").ExpectCount(1)
	for _, item := range append(library.Groups, group{ID: ungrouped, Decks: library.Ungrouped.Decks}) {
		for index, member := range item.Decks {
			equal(c.t, "the sort order of "+member.Name, member.SortOrder, index)
		}
		c.expectSection(item.ID, deckIDs(item.Decks))
	}
	c.Locator("#nav-all").Click()
	c.Locator("#lib-sort").SelectOption("manual")
	return everything
}

func (c *console) enableSelection() {
	c.t.Helper()
	toggle := c.Locator("#selection-toggle")
	if pressed, _ := toggle.Attribute("aria-pressed"); pressed != "true" {
		toggle.Click()
	}
}

func (c *console) openMoveDialog(deckID string) {
	c.t.Helper()
	c.card(deckID).Locator(".lib-kebab").Click()
	c.menuAction("move").Click()
	c.Locator("#dialog-overlay").ExpectVisible()
	c.Locator("#dialog-cancel").ExpectFocused()
}

func (c *console) confirmMove(groupID string, index int) {
	c.t.Helper()
	c.Locator("#dialog-move-group").SelectOption("group:" + groupID)
	c.Locator("#dialog-move-index").SelectOption(fmt.Sprint(index))
	c.Locator("#dialog-confirm").Click()
}

// posts returns the POST requests of the page to addresses with the ending.
func (c *console) posts(ending string) []*testkit.PageRequest {
	return slices.DeleteFunc(c.Requests(), func(request *testkit.PageRequest) bool {
		return request.Method != http.MethodPost || !strings.HasSuffix(request.URL, ending)
	})
}

// moves returns how many moves of decks and groups the page has requested.
func (c *console) moves() int { return len(c.posts("/move")) }

// expectMoves waits until the page is idle and compares the number of moves.
func (c *console) expectMoves(want int) {
	c.t.Helper()
	c.settle()
	waitEqual(c.t, "requests to move something", want, c.moves)
}

// expectBatch checks that the page moved exactly these decks, in this order and
// in a single request.
func (c *console) expectBatch(want []string) {
	c.t.Helper()
	c.settle()
	waitEqual(c.t, "requests to move decks", 1, func() int { return len(c.posts("/api/v1/decks/move")) })
	equal(c.t, "the decks in the request", movedDecks(c.t, c.posts("/api/v1/decks/move")[0]), want)
}

func movedDecks(t *testing.T, request *testkit.PageRequest) []string {
	t.Helper()
	var body struct {
		DeckIDs []string `json:"deck_ids"`
	}
	request.JSON(t, &body)
	return body.DeckIDs
}

// expectPost runs an action and returns the response to the POST request that it
// causes, after checking the status.
func (c *console) expectPost(ending string, status int, action func()) *testkit.PageResponse {
	c.t.Helper()
	response := c.ExpectResponse(func(response *testkit.PageResponse) bool {
		return response.Request.Method == http.MethodPost && strings.HasSuffix(response.URL, ending)
	}, action)
	if response.Status != status {
		c.t.Fatalf("POST %s: status %d, want %d", response.URL, response.Status, status)
	}
	return response
}

// expectNoTrouble checks that no script failed and no native dialog opened.
func (c *console) expectNoTrouble() {
	c.t.Helper()
	if errors, dialogs := c.Errors(), c.Dialogs(); len(errors) > 0 || len(dialogs) > 0 {
		c.t.Fatalf("script errors %q, native dialogs %+v", errors, dialogs)
	}
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
