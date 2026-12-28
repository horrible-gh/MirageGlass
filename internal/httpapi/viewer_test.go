package httpapi_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mirageglass/internal/config"
	"mirageglass/internal/files"
	"mirageglass/internal/testkit"
)

const immutable = "public, max-age=31536000, immutable"

// expectPolicy checks status and Cache-Control and returns the response.
func (a deckApp) expectPolicy(method, path string, status int, policy string) *testkit.Response {
	a.t.Helper()
	response := a.Do(a.t, method, path, nil, nil)
	if got := response.Header.Get("Cache-Control"); response.Status != status || got != policy {
		a.t.Errorf("%s %s: %d, %q", method, path, response.Status, got)
	}
	return response
}

func TestActiveViewerReloadsAndVersionedAssetsAreImmutable(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	archive := func(mark string) []byte {
		return testkit.MakeZip(t, map[string]string{"index.html": mark, "static/site.css": "body{color:blue}"})
	}
	id := app.create(archive("CACHE-V1"), "cache-1")
	active, v1, v2 := "/v/"+id+"/", "/v/"+id+"/v1/", "/v/"+id+"/v2/"
	expectView := func(path, policy, want string) {
		t.Helper()
		if got := string(app.expectPolicy("GET", path, 200, policy).Body); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	expectView(active, "no-store", "CACHE-V1")
	expectView(v1, immutable, "CACHE-V1")
	expectView(v1+"static/site.css", immutable, "body{color:blue}")
	for _, path := range []string{
		"/api/v1/decks", "/api/v1/decks/" + id, "/api/v1/decks/" + id + "/versions",
		"/api/v1/decks/" + id + "/screens", "/api/v1/decks/" + id + "/screens/main/versions", "/thumbs/" + id + ".png",
	} {
		app.expectPolicy("GET", path, 200, "no-store")
	}
	app.expectPolicy("GET", "/v/"+id+"/v99/", 404, "no-store")
	app.expectPolicy("GET", v1+"missing.css", 404, "no-store")
	app.expectPolicy("GET", "/v/"+id+"/v1", 307, "no-store")
	app.expectPolicy("GET", "/v/"+id+"/v01/", 200, "no-store")
	app.expectPolicy("HEAD", v1, 405, "no-store")

	app.add(id, archive("CACHE-V2"), "cache-2")
	expectView(active, "no-store", "CACHE-V2")
	expectView(v2, immutable, "CACHE-V2")
	expectView(v1, immutable, "CACHE-V1")

	app.send("POST", "/api/v1/decks/"+id+"/versions/1/activate", nil, 200)
	expectView(active, "no-store", "CACHE-V1")
	expectView(v2, immutable, "CACHE-V2")
	expectView(v1, immutable, "CACHE-V1")
}

func TestViewerAddresses(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(testkit.MakeZip(t, map[string]string{
		"index.html": "home", "\ud654\uba74/a b.html": "page", "sub/index.html": "sub", "vendor.js": "",
	}), "addresses")
	for _, root := range []string{"/v/" + id, "/v/" + id + "/v1"} {
		if location := app.get(root, 307).Header.Get("Location"); location != root+"/" {
			t.Errorf("%s: Location %q", root, location)
		}
		for path, want := range map[string]string{
			"/": "home", "/index.html": "home", "/sub/": "sub", "/sub": "sub", "/%ED%99%94%EB%A9%B4/a%20b.html": "page",
		} {
			expectBody(t, app.Get(t, root+path), 200, want)
		}
		for _, path := range []string{"/missing.html", "/%2e%2e/thumb.png", "/..%2fthumb.png", "/%2findex.html"} {
			expectBody(t, app.Get(t, root+path), 404, `{"detail":"not found"}`)
		}
	}
	expectBody(t, app.Get(t, "/v/"+id+"/v99/"), 404, `{"detail":"version not found"}`)
	app.get("/v/zzzzzzzz/v1/", 404)
	app.get("/v/zzzzzzzz/", 404)
	// As before, a root file that starts with "v" is taken for a version.
	app.get("/v/"+id+"/vendor.js", 422)
	app.get("/v/"+id+"/v1/vendor.js", 200)
}

func TestViewerFileHeadersAndRanges(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	id := app.create(testkit.MakeZip(t, map[string]string{"index.html": "0123456789"}), "ranges")
	path := "/v/" + id + "/v1/"
	whole := app.get(path, 200)
	etag := whole.Header.Get("ETag")
	if _, err := time.Parse(time.RFC1123, whole.Header.Get("Last-Modified")); err != nil || etag == "" ||
		whole.Header.Get("Accept-Ranges") != "bytes" || whole.Header.Get("Content-Length") != "10" {
		t.Errorf("headers %v", whole.Header)
	}
	part := app.Do(t, "GET", path, map[string]string{"Range": "bytes=2-4", "If-Range": etag}, nil)
	if part.Status != 206 || string(part.Body) != "234" || part.Header.Get("Content-Range") != "bytes 2-4/10" ||
		part.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("range: %d %q %v", part.Status, part.Body, part.Header)
	}
	stale := app.Do(t, "GET", path, map[string]string{"Range": "bytes=2-4", "If-Range": `"old"`}, nil)
	expectBody(t, stale, 200, "0123456789")
	beyond := app.Do(t, "GET", path, map[string]string{"Range": "bytes=20-"}, nil)
	if beyond.Status != 416 || beyond.Header.Get("Content-Range") != "bytes */10" {
		t.Errorf("range beyond the end: %d %v", beyond.Status, beyond.Header)
	}
	expectStatus(t, app.Do(t, "GET", path, map[string]string{"If-None-Match": etag}, nil), 200)
}

func TestManifestRoots(t *testing.T) {
	app := startDecks(t, testkit.Options{})
	contents := func(mark string) map[string]string {
		return map[string]string{"first/index.html": "first " + mark, "second/index.html": "second " + mark}
	}
	entries := []string{"first/index.html", "second/index.html"}
	id := app.create(screensZip(t, contents("v1"), entries...), "roots-1")
	expectRedirect := func(root, want string) {
		t.Helper()
		location := app.expectPolicy("GET", root, 307, "no-store").Header.Get("Location")
		if location != root+"first/" {
			t.Errorf("%s: Location %q", root, location)
		}
		app.expectText(location, want)
	}
	expectRedirect("/v/"+id+"/", "first v1")
	app.add(id, screensZip(t, contents("v2"), entries...), "roots-2")
	expectRedirect("/v/"+id+"/", "first v2")
	expectRedirect("/v/"+id+"/v2/", "first v2")
	expectRedirect("/v/"+id+"/v1/", "first v1")
	app.expectText("/v/"+id+"/second/", "second v2")
	app.get("/v/"+id+"/missing.html", 404)

	withIndex := contents("v1")
	withIndex["index.html"] = "manifest root"
	other := app.create(screensZip(t, withIndex, entries...), "roots-3")
	app.expectText("/v/"+other+"/", "manifest root")
}

func TestLegacyDeckIsServedAfterTheStart(t *testing.T) {
	dir := t.TempDir()
	first := startDecks(t, testkit.Options{Dir: dir})
	id := first.create(page(t, "legacy page"), "legacy")
	settings := first.Settings
	first.Stop()

	// Put the files back where they were before versions existed.
	for from, to := range map[string]string{
		files.VersionSrcDir(settings, id, 1):    filepath.Join(files.DeckDir(settings, id), "src"),
		files.VersionThumbPath(settings, id, 1): filepath.Join(files.DeckDir(settings, id), "thumb.png"),
	} {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(files.VersionsDir(settings, id)); err != nil {
		t.Fatal(err)
	}

	app := startDecks(t, testkit.Options{Dir: dir, Capture: func(string, string, *config.Settings) bool { return false }})
	app.expectText("/v/"+id+"/", "legacy page")
	app.expectText("/v/"+id+"/v1/", "legacy page")
	app.get("/thumbs/"+id+".png", 200)
}
