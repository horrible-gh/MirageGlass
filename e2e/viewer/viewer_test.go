// Package viewer drives the viewer of the console in a real browser, against
// the built executable.
package viewer

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mirageglass/internal/testkit"
)

// Every test has at most one browser open: the server takes the thumbnails
// while the decks are registered, before the test opens its own. So the number
// of tests that run together is also the number of browsers.
const maxBrowsers = "2"

// buildFolder holds the executable that all tests share.
var buildFolder string

func TestMain(m *testing.M) {
	flag.Parse()
	if err := flag.Set("test.parallel", maxBrowsers); err != nil {
		panic(err)
	}
	folder, err := os.MkdirTemp("", "mirageglass-viewer-")
	if err != nil {
		panic(err)
	}
	buildFolder = folder
	code := m.Run()
	os.RemoveAll(folder)
	os.Exit(code)
}

var (
	buildOnce  sync.Once
	executable string
)

// builtExecutable builds the executable for the first test that needs it.
func builtExecutable(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		// The folder of the build is removed with the test that made it.
		built := testkit.Build(t)
		kept := filepath.Join(buildFolder, filepath.Base(built))
		if err := os.Rename(built, kept); err != nil {
			t.Fatal(err)
		}
		executable = kept
	})
	if executable == "" {
		t.Fatal("the executable was not built")
	}
	return executable
}

// --- server ------------------------------------------------------------------

type app struct {
	*testkit.Process
	t *testing.T
}

// start runs a server with a storage folder of its own, in parallel with the
// other tests.
func start(t *testing.T) *app {
	t.Helper()
	t.Parallel()
	return &app{t: t, Process: testkit.StartExecutable(t, builtExecutable(t), map[string]string{
		"MIRAGEGLASS_STORAGE":            filepath.Join(t.TempDir(), "storage"),
		"MIRAGEGLASS_TOKEN":              testkit.Token,
		"MIRAGEGLASS_CAPTURE_TIMEOUT_MS": "3000",
	})}
}

func (a *app) expect(response *testkit.Response, status int, target any) {
	a.t.Helper()
	if response.Status != status {
		a.t.Fatalf("status %d, want %d: %s", response.Status, status, response.Body)
	}
	if target != nil {
		response.JSON(a.t, target)
	}
}

type created struct{ ID string }

func (a *app) createGroup(name string) string {
	a.t.Helper()
	var group created
	a.expect(a.Do(a.t, http.MethodPost, "/api/v1/groups", testkit.Auth(), map[string]any{"name": name}),
		http.StatusCreated, &group)
	return group.ID
}

// createDeck registers a deck that shows its own name.
func (a *app) createDeck(name, key string) string {
	a.t.Helper()
	return a.uploadDeck(name, key, testkit.MakeZip(a.t, map[string]string{"index.html": document(name)}))
}

func (a *app) uploadDeck(name, key string, archive []byte) string {
	a.t.Helper()
	var deck created
	a.expect(a.Upload(a.t, "/api/v1/decks", testkit.Auth(), archive,
		map[string]string{"name": name, "idempotency_key": key}), http.StatusCreated, &deck)
	return deck.ID
}

func (a *app) uploadVersion(deck, key string, archive []byte) {
	a.t.Helper()
	a.expect(a.Upload(a.t, "/api/v1/decks/"+deck+"/versions", testkit.Auth(), archive,
		map[string]string{"idempotency_key": key}), http.StatusCreated, nil)
}

// arrange moves decks into a group, or out of all groups if it is nil, in the
// given order.
func (a *app) arrange(group any, decks ...string) {
	a.t.Helper()
	for index, deck := range decks {
		a.expect(a.Do(a.t, http.MethodPost, "/api/v1/decks/"+deck+"/move", testkit.Auth(),
			map[string]any{"group_id": group, "index": index}), http.StatusOK, nil)
	}
}

// groupDecks returns the decks of a group in the order of the library.
func (a *app) groupDecks(group string) []string {
	a.t.Helper()
	var library struct {
		Groups []struct {
			ID    string
			Decks []created
		}
	}
	a.expect(a.Do(a.t, http.MethodGet, "/api/v1/library", testkit.Auth(), nil), http.StatusOK, &library)
	for _, item := range library.Groups {
		if item.ID == group {
			ids := []string{}
			for _, deck := range item.Decks {
				ids = append(ids, deck.ID)
			}
			return ids
		}
	}
	a.t.Fatalf("the library has no group %s", group)
	return nil
}

func document(body string) string {
	return "<!doctype html><html><body>" + body + "</body></html>"
}

// twoScreens builds an archive with the screens Overview and Details.
func twoScreens(t *testing.T, index, overview, details string) []byte {
	t.Helper()
	manifest, err := json.Marshal(map[string]any{"screens": []map[string]string{
		{"key": "overview", "tag": "Overview", "entry": "overview/index.html"},
		{"key": "details", "tag": "Details", "entry": "details/index.html"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return testkit.MakeZip(t, map[string]string{
		"screens.json":        string(manifest),
		"index.html":          document(index),
		"overview/index.html": document(overview),
		"details/index.html":  document(details),
	})
}

// --- browser -----------------------------------------------------------------

// required turns the skip of a missing browser into a failure.
type required struct{ testing.TB }

func (r required) Skip(arguments ...any) {
	r.TB.Helper()
	r.TB.Fatal(arguments...)
}

func (r required) Skipf(format string, arguments ...any) {
	r.TB.Helper()
	r.TB.Fatalf(format, arguments...)
}

func (r required) SkipNow() {
	r.TB.Helper()
	r.TB.Fatal("the test must not be skipped")
}

// openPage starts a browser with one page. Register the decks first.
func openPage(t *testing.T, width, height int64) *testkit.Page {
	t.Helper()
	return testkit.LaunchBrowser(required{t}).NewPage(width, height)
}

// openDeck opens the console at a deck.
func (a *app) openDeck(page *testkit.Page, deck string) {
	a.t.Helper()
	page.Goto(a.URL + "/#" + deck)
	page.Locator("#app").ExpectVisible()
}

// expectLibrary waits until the library is on the screen with current data.
func expectLibrary(t *testing.T, page *testkit.Page) {
	t.Helper()
	page.Locator("#library").ExpectVisible()
	// The button is disabled while the library loads.
	page.Locator("#library-refresh").ExpectEnabled()
}

func resize(t *testing.T, page *testkit.Page, width, height int64) {
	t.Helper()
	page.SetViewport(width, height)
	page.WaitForFunction("width => innerWidth === width", width)
}

// visibleBox measures an element that must be visible. BoundingBox alone returns
// an empty box for a hidden element.
func visibleBox(t *testing.T, element *testkit.Locator) testkit.Box {
	t.Helper()
	element.ExpectVisible()
	return element.BoundingBox()
}

func evaluated[T any](t *testing.T, page *testkit.Page, expression string) T {
	t.Helper()
	var value T
	page.Evaluate(expression, &value)
	return value
}

func evaluatedOn[T any](t *testing.T, element *testkit.Locator, function string) T {
	t.Helper()
	var value T
	element.Evaluate(function, &value)
	return value
}

func attribute(t *testing.T, element *testkit.Locator, name string) string {
	t.Helper()
	value, _ := element.Attribute(name)
	return value
}

func railDeck(page *testkit.Page, deck string) *testkit.Locator {
	return page.Locator(fmt.Sprintf(`#deck-list .deck-item[data-deck-id="%s"]`, deck))
}

// railDecks returns the decks in the rail from top to bottom.
func railDecks(t *testing.T, page *testkit.Page) []string {
	t.Helper()
	var ids []string
	page.Locator("#deck-list > .deck-item").EvaluateAll("items => items.map(item => item.dataset.deckId)", &ids)
	return ids
}

func expectRailDecks(t *testing.T, page *testkit.Page, want ...string) {
	t.Helper()
	got := railDecks(t, page)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the rail has the decks %q, want %q", got, want)
	}
}

func expectRailOrder(t *testing.T, page *testkit.Page, want ...string) {
	t.Helper()
	if got := railDecks(t, page); !slices.Equal(got, want) {
		t.Fatalf("the rail has the order %q, want %q", got, want)
	}
}

func expectTitle(t *testing.T, page *testkit.Page, want string) {
	t.Helper()
	page.Locator("#bar .title").ExpectText(want)
}

func expectHash(t *testing.T, page *testkit.Page, deck string) {
	t.Helper()
	if hash := evaluated[string](t, page, "location.hash"); hash != "#"+deck {
		t.Fatalf("the hash is %q, want %q", hash, "#"+deck)
	}
}

// expectPreview waits until the preview shows a deck with the given content.
func expectPreview(t *testing.T, page *testkit.Page, deck, content string) {
	t.Helper()
	page.Locator("#frame-a").ExpectAttributeMatches("src", "/v/"+deck+"/")
	page.Frame("#frame-a").Locator("body").ExpectText(content)
}

// expectActive checks that the deck, and no other, is marked in the rail.
func expectActive(t *testing.T, page *testkit.Page, deck string) {
	t.Helper()
	railDeck(page, deck).ExpectClass("deck-item active")
	if count := page.Locator("#deck-list .deck-item.active").Count(); count != 1 {
		t.Fatalf("%d decks are active", count)
	}
}

// --- order of answers --------------------------------------------------------

// gate holds back the first request for an address.
type gate struct {
	page    *testkit.Page
	path    string
	held    chan struct{}
	release func()
}

func holdFirst(t *testing.T, page *testkit.Page, path string) *gate {
	t.Helper()
	open := make(chan struct{})
	g := &gate{page: page, path: path, held: make(chan struct{}), release: sync.OnceFunc(func() { close(open) })}
	t.Cleanup(g.release)
	var taken atomic.Bool
	page.Route("**"+path, func(*testkit.Route) {
		if taken.CompareAndSwap(false, true) {
			close(g.held)
			<-open
		}
	})
	return g
}

// expectHeld waits until the request has been made.
func (g *gate) expectHeld(t *testing.T) {
	t.Helper()
	select {
	case <-g.held:
	case <-time.After(10 * time.Second):
		t.Fatalf("the page did not request %s", g.path)
	}
}

// finish lets the request go and waits until the page has dealt with the
// answer.
func (g *gate) finish(t *testing.T) {
	t.Helper()
	response := g.page.ExpectResponse(func(response *testkit.PageResponse) bool {
		return strings.HasSuffix(response.URL, g.path)
	}, g.release)
	if response.Status != http.StatusOK {
		t.Fatalf("%s: status %d", response.URL, response.Status)
	}
	response.Body()
	settle(t, g.page)
}

// finishUnused is finish for an answer that must not lead to further requests.
func (g *gate) finishUnused(t *testing.T) {
	t.Helper()
	before := len(g.page.Requests())
	g.finish(t)
	for _, request := range g.page.Requests()[before:] {
		if strings.Contains(request.URL, "/api/") {
			t.Fatalf("the late answer led to %s %s", request.Method, request.URL)
		}
	}
}

// settle waits until the page has worked through everything that arrived
// before: later requests are answered and drawn after it.
func settle(t *testing.T, page *testkit.Page) {
	t.Helper()
	page.Evaluate(`async () => {
		for (let i = 0; i < 3; i++) {
			await (await fetch('/healthz', {cache: 'no-store'})).text();
			await new Promise(resolve => requestAnimationFrame(() => setTimeout(resolve)));
		}
	}`, nil)
}
