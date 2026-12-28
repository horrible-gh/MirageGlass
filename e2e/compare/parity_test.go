package compare

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mirageglass/e2e/upgrade"
	"mirageglass/internal/testkit"
)

// --- differences that are accepted ---------------------------------------------------

type allowance struct {
	// request and field are regular expressions for the name of the step and
	// the place of the difference.
	request, field string
	// older limits the entry to a FastAPI other than the pinned one.
	older  bool
	reason string
}

var allowances = []allowance{
	{
		request: `malformed JSON`, field: `^body\.detail\[0\]\.(loc\[1\]|ctx\.error)$`,
		reason: "The position and the wording come from the JSON parser of each language. Status, type and message are equal.",
	},
	{
		request: `manifest is not JSON`, field: `^body\.detail$`,
		reason: "The sentence ends with the wording of the JSON parser of each language.",
	},
	{
		request: `^GET /(docs|redoc|docs/oauth2-redirect)$`, field: `^body$`,
		reason: "FastAPI writes these pages and changes them between releases. They only load the viewer for /openapi.json, which is compared.",
	},
	{
		request: `^empty name and no key$`, field: `^body\.detail$`,
		older: true, reason: "Older releases of FastAPI accept an empty form text where the pinned one reports a missing field.",
	},
	{
		request: `^GET /openapi\.json$`, field: `^body\.components\.schemas\.(ValidationError\.properties\.(input|ctx)|Body_\w+\.properties\.file\.(format|contentMediaType))$`,
		older: true, reason: "Older releases of FastAPI describe uploads and validation errors differently.",
	},
	{
		request: `^GET /v/\{deck\}/LICENSE$`, field: `^content_type$`,
		older: true, reason: "Older releases of Starlette send files of an unknown type as text.",
	},
}

// --- script --------------------------------------------------------------------------

// step is one request. Names in braces, such as "{deck}", stand for the ID that
// an earlier step saved; every server has its own.
type step struct {
	// name is shown instead of the method and the path.
	name         string
	method, path string
	headers      map[string]string
	// anonymous leaves out the token.
	anonymous bool
	// body is sent as JSON, a string as it is with the JSON media type.
	body any
	// archive makes the request an upload with these fields.
	archive []byte
	fields  map[string]string
	// save keeps the "id" of the answer under this name.
	save string
	// want is the status that Python has to give, so that a step cannot test
	// something else than it says.
	want int
}

func (s step) title() string {
	if s.name != "" {
		return s.name
	}
	return s.method + " " + s.path
}

// pair is both servers with their own empty storage.
type pair struct {
	servers [2]*server
	ids     [2]map[string]string
	pinned  bool
}

func startPair(t *testing.T, extra map[string]string) *pair {
	t.Helper()
	return &pair{
		servers: [2]*server{startPython(t, t.TempDir(), extra), startGo(t, t.TempDir(), extra)},
		ids:     [2]map[string]string{{}, {}},
		pinned:  pinnedFastAPI(t),
	}
}

func (p *pair) run(t *testing.T, steps ...step) {
	t.Helper()
	for _, step := range steps {
		var answers [2]any
		for index, server := range p.servers {
			response := p.send(t, index, step)
			if step.save != "" {
				var created struct{ ID string }
				response.JSON(t, &created)
				p.ids[index][step.save] = created.ID
			}
			if index == 0 && response.Status != step.want {
				t.Errorf("%s: %s answered %d, want %d: %s", step.title(), server.name, response.Status, step.want, response.Body)
			}
			answers[index] = p.normalize(t, index, upgrade.NewAnswer(t, response))
		}
		for _, difference := range upgrade.Differences(answers[0], answers[1]) {
			if !p.allowed(step.title(), difference.Field) {
				t.Errorf("%s: %s", step.title(), difference)
			}
		}
	}
}

func (p *pair) allowed(request, field string) bool {
	for _, entry := range allowances {
		if entry.older && p.pinned {
			continue
		}
		if regexp.MustCompile(entry.request).MatchString(request) && regexp.MustCompile(entry.field).MatchString(field) {
			return true
		}
	}
	return false
}

func (p *pair) send(t *testing.T, index int, step step) *testkit.Response {
	t.Helper()
	headers := map[string]string{}
	if !step.anonymous {
		headers = testkit.Auth()
	}
	for name, value := range step.headers {
		headers[name] = strings.ReplaceAll(value, "{server}", p.servers[index].URL)
	}
	client, path := p.servers[index].Client, p.fill(index, step.path)
	if step.archive != nil || step.fields != nil {
		fields := map[string]string{}
		for name, value := range step.fields {
			fields[name] = p.fill(index, value)
		}
		return client.Upload(t, path, headers, step.archive, fields)
	}
	var body any
	if step.body != nil {
		if _, ok := headers["Content-Type"]; !ok {
			headers["Content-Type"] = "application/json"
		}
		text, ok := step.body.(string)
		if !ok {
			data, err := json.Marshal(step.body)
			if err != nil {
				t.Fatal(err)
			}
			text = string(data)
		}
		body = p.fill(index, text)
	}
	return client.Do(t, step.method, path, headers, body)
}

// fill replaces the names in braces with the IDs of one server.
func (p *pair) fill(index int, text string) string {
	for name, id := range p.ids[index] {
		text = strings.ReplaceAll(text, "{"+name+"}", id)
	}
	return text
}

// The parts of an answer that are new every time. The patterns are strict: a
// timestamp in another form stays and shows up as a difference.
var (
	timestampRE = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{6})?\+00:00"`)
	sessionRE   = regexp.MustCompile(`mirageglass_console=[\w-]+\.[\w-]+;`)
	expiresRE   = regexp.MustCompile(`expires=\w{3}, \d\d \w{3} \d{4} \d\d:\d\d:\d\d GMT`)
)

// normalize replaces IDs, timestamps, random values and the server's own port.
func (p *pair) normalize(t *testing.T, index int, answer upgrade.Answer) any {
	t.Helper()
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), p.servers[index].URL, "{server}")
	for name, id := range p.ids[index] {
		if id != "" {
			text = strings.ReplaceAll(text, id, "{"+name+"}")
		}
	}
	text = timestampRE.ReplaceAllStringFunc(text, func(match string) string {
		if strings.Contains(match, ".") {
			return `"{time with microseconds}"`
		}
		return `"{time}"`
	})
	text = sessionRE.ReplaceAllString(text, "mirageglass_console={session};")
	text = expiresRE.ReplaceAllString(text, "expires={time}")
	value := upgrade.Parse(t, []byte(text))
	sortEqualGroups(value)
	return value
}

// sortEqualGroups orders neighbors in the list of groups by their replaced ID if
// they have the same position below different parents. The servers fall back to
// the random ID there.
func sortEqualGroups(answer any) {
	body, _ := answer.(object)["body"].(object)
	groups, _ := body["groups"].([]any)
	field := func(group any, name string) string { return fmt.Sprint(group.(object)[name]) }
	for start := 0; start < len(groups); {
		end := start + 1
		for end < len(groups) && field(groups[end], "sort_order") == field(groups[start], "sort_order") {
			end++
		}
		slices.SortFunc(groups[start:end], func(a, b any) int { return strings.Compare(field(a, "id"), field(b, "id")) })
		start = end
	}
}

// each runs a function for both servers.
func (p *pair) each(run func(server *server, ids map[string]string)) {
	for index, server := range p.servers {
		run(server, p.ids[index])
	}
}

// nextSecond waits until decks created now sort after the earlier ones: the
// newest-first listing falls back to the random ID within one second.
func nextSecond() {
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(1010 * time.Millisecond)))
}

func get(path string, want int) step { return step{method: "GET", path: path, want: want} }

func send(method, path string, body any, want int) step {
	return step{method: method, path: path, body: body, want: want}
}

type object = map[string]any

// --- archives ------------------------------------------------------------------------

const (
	page = "<!doctype html><title>deck</title><link rel=\"stylesheet\" href=\"assets/style.css\"><h1>one</h1>"

	hangul     = "\ud55c\uae00 \ub371"
	hangulPath = "\ud654\uba74 1"
)

func pageZip(t *testing.T, content string) []byte {
	return testkit.MakeZip(t, map[string]string{"index.html": content})
}

// zipWith adds one entry with a special header to a valid archive.
func zipWith(t *testing.T, header *zip.FileHeader, content string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, entry := range []struct {
		header  *zip.FileHeader
		content string
	}{{&zip.FileHeader{Name: "index.html"}, page}, {header, content}} {
		target, err := archive.CreateHeader(entry.header)
		if err != nil {
			t.Fatal(err)
		}
		target.Write([]byte(entry.content))
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func symlink() *zip.FileHeader {
	header := &zip.FileHeader{Name: "link"}
	header.SetMode(fs.ModeSymlink | 0o777)
	return header
}

// screensZip has two screens and no index.html at the root. The path of the
// first one needs escaping in an address.
func screensZip(t *testing.T, first, second string) []byte {
	t.Helper()
	manifest, err := json.Marshal(object{"screens": []object{
		{"key": "home", "tag": " " + hangul + " ", "entry": hangulPath + "/index.html"},
		{"key": "detail", "tag": "Detail", "entry": "pages/detail.html"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return testkit.MakeZip(t, map[string]string{
		"screens.json": string(manifest), hangulPath + "/index.html": first, "pages/detail.html": second,
	})
}

func manifestZip(t *testing.T, manifest string) []byte {
	return testkit.MakeZip(t, map[string]string{"screens.json": manifest, "home.html": page})
}

// --- tests ---------------------------------------------------------------------------

func TestParityOfEveryRoute(t *testing.T) {
	t.Parallel()
	p := startPair(t, nil)
	t.Run("Shell", func(t *testing.T) { compareShell(t, p) })
	t.Run("Authorization", func(t *testing.T) { compareAuthorization(t, p) })
	t.Run("Uploads", func(t *testing.T) { compareUploads(t, p) })
	t.Run("RejectedUploads", func(t *testing.T) { compareRejectedUploads(t, p) })
	t.Run("Versions", func(t *testing.T) { compareVersions(t, p) })
	t.Run("Viewer", func(t *testing.T) { compareViewer(t, p) })
	t.Run("Groups", func(t *testing.T) { compareGroups(t, p) })
	t.Run("Decks", func(t *testing.T) { compareDecks(t, p) })
	t.Run("ConsoleSession", func(t *testing.T) { compareConsoleSession(t, p) })
	t.Run("Deletion", func(t *testing.T) { compareDeletion(t, p) })
}

func compareShell(t *testing.T, p *pair) {
	p.run(t,
		get("/", 200),
		get("/healthz", 200),
		get("/static/app.css", 200),
		get("/static/library.js", 200),
		get("/static/locales/ko.js", 200),
		get("/static/missing.js", 404),
		get("/static/", 404),
		get("/static", 307),
		step{method: "HEAD", path: "/static/app.css", want: 200},
		step{method: "HEAD", path: "/", want: 405},
		send("POST", "/healthz", nil, 405),
		send("POST", "/static/app.css", nil, 405),
		get("/missing", 404),
		get("/api/v1/missing", 404),
		get("/api/v1/decks/", 307),
		get("/api/v1/decks/?page=1", 307),
		get("/openapi.json", 200),
		get("/docs", 200),
		get("/docs/oauth2-redirect", 200),
		get("/redoc", 200),
		get("/api/v1/help", 200),
		// Nothing is stored yet.
		get("/api/v1/library", 200),
		get("/api/v1/decks", 200),
	)
}

func compareAuthorization(t *testing.T, p *pair) {
	index := object{"index": 0}
	for _, write := range []step{
		{method: "POST", path: "/api/v1/decks", archive: pageZip(t, page), fields: map[string]string{"name": "x", "idempotency_key": "x"}},
		{method: "POST", path: "/api/v1/decks/none/versions", archive: pageZip(t, page), fields: map[string]string{"idempotency_key": "x"}},
		send("PATCH", "/api/v1/decks/none/versions/1", object{"note": "x"}, 0),
		send("POST", "/api/v1/decks/none/versions/1/activate", nil, 0),
		send("DELETE", "/api/v1/decks/none", nil, 0),
		send("PATCH", "/api/v1/decks/none", object{"name": "x"}, 0),
		send("POST", "/api/v1/decks/none/move", index, 0),
		send("POST", "/api/v1/decks/move", object{"deck_ids": []string{"none"}, "index": 0}, 0),
		send("PUT", "/api/v1/decks/none/favorite", object{"favorite": true}, 0),
		send("PUT", "/api/v1/decks/favorites", object{"deck_ids": []string{"none"}, "favorite": true}, 0),
		send("POST", "/api/v1/decks/none/visit", nil, 0),
		send("POST", "/api/v1/groups", object{"name": "x"}, 0),
		send("PATCH", "/api/v1/groups/none", object{"name": "x"}, 0),
		send("DELETE", "/api/v1/groups/none", nil, 0),
		send("POST", "/api/v1/groups/none/move", index, 0),
	} {
		write.anonymous, write.want = true, 401
		withoutToken, wrongToken := write, write
		withoutToken.name = "without a token: " + write.title()
		wrongToken.name = "wrong token: " + write.title()
		wrongToken.headers = map[string]string{"Authorization": "Bearer wrong"}
		p.run(t, withoutToken, wrongToken)
	}
	p.run(t,
		// Reading the body comes before the token, checking its fields after it.
		step{name: "malformed JSON without a token", method: "POST", path: "/api/v1/groups", body: `{"name": `, anonymous: true, want: 422},
		step{name: "invalid field without a token", method: "POST", path: "/api/v1/groups", body: object{}, anonymous: true, want: 401},
	)
}

func compareUploads(t *testing.T, p *pair) {
	deck := testkit.MakeZip(t, map[string]string{
		"index.html":                 page,
		"assets/style.css":           "body{margin:0}",
		"assets/app.js":              "export const one = 1;",
		"assets/module.mjs":          "export const two = 2;",
		"assets/data.json":           `{"value": 1}`,
		"assets/icon.svg":            "<svg xmlns=\"http://www.w3.org/2000/svg\"/>",
		"docs/index.html":            "<h1>docs</h1>",
		"docs/table.csv":             "a,b\n1,2\n",
		"docs/" + hangul + ".txt":    hangul,
		"vendor.js":                  "1",
		"LICENSE":                    "free",
		"binary.bin":                 "\x00\xff\x01",
		"with space & more/#1?.html": "<p>escaped</p>",
	})
	upload := func(name, key, note string) map[string]string {
		return map[string]string{"name": name, "idempotency_key": key, "note": note}
	}
	post := func(title string, archive []byte, fields map[string]string, want int) step {
		return step{name: title, method: "POST", path: "/api/v1/decks", archive: archive, fields: fields, want: want}
	}
	first := post("register a deck", deck, upload(hangul, "first", hangul+"\nsecond line\t"), 201)
	first.save = "deck"
	replay := post("repeat a registration", deck, upload("another name", "first", "another note"), 200)
	screens := post("register screens", screensZip(t, "<p>home</p>", "<p>detail</p>"), upload("Screens", "screens", ""), 201)
	screens.save = "screens"
	plain := post("register a deck without a note", pageZip(t, page),
		map[string]string{"name": strings.Repeat("\ub098", 200), "idempotency_key": "third"}, 201)
	plain.save = "plain"

	p.run(t, first, replay)
	nextSecond()
	p.run(t, screens)
	nextSecond()
	p.run(t, plain,
		post("no name", deck, map[string]string{"idempotency_key": "x"}, 422),
		post("empty name and no key", deck, map[string]string{"name": ""}, 422),
		post("note with a control character", deck, upload("x", "x", "a\x00b"), 422),
		post("note too long", deck, upload("x", "x", strings.Repeat("\uac00", 4001)), 422),
		step{name: "no form at all", method: "POST", path: "/api/v1/decks", want: 422},
		step{name: "JSON instead of a form", method: "POST", path: "/api/v1/decks", body: object{"name": "x"}, want: 422},
		step{
			name: "form without a file", method: "POST", path: "/api/v1/decks",
			headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			body:    "name=x&idempotency_key=x", want: 422,
		},
		step{
			name: "text instead of a file", method: "POST", path: "/api/v1/decks",
			headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
			body:    "file=text&name=x&idempotency_key=x", want: 422,
		},
		step{
			name: "multipart without a boundary", method: "POST", path: "/api/v1/decks",
			headers: map[string]string{"Content-Type": "multipart/form-data"}, body: "x", want: 400,
		},
		get("/api/v1/decks", 200),
		get("/api/v1/library", 200),
	)
	for _, id := range []string{"{deck}", "{screens}", "{plain}"} {
		p.run(t,
			get("/api/v1/decks/"+id, 200),
			get("/api/v1/decks/"+id+"/versions", 200),
			get("/api/v1/decks/"+id+"/screens", 200),
			get("/api/v1/decks/"+id+"/files", 200),
			get("/api/v1/decks/"+id+"/download", 200),
		)
	}
}

func compareRejectedUploads(t *testing.T, p *pair) {
	for index, rejected := range []struct {
		title   string
		archive []byte
	}{
		{"not an archive", []byte("plain text")},
		{"empty file", []byte{}},
		{"no index.html at the root", testkit.MakeZip(t, map[string]string{"deck/index.html": page})},
		{"parent folder", zipWith(t, &zip.FileHeader{Name: "../evil.txt"}, "x")},
		{"parent folder inside", zipWith(t, &zip.FileHeader{Name: "a/../../evil.txt"}, "x")},
		{"absolute path", zipWith(t, &zip.FileHeader{Name: "/evil.txt"}, "x")},
		{"symbolic link", zipWith(t, symlink(), "/etc/passwd")},
		{"manifest is not JSON", manifestZip(t, "{screens")},
		{"manifest is not UTF-8", manifestZip(t, "\"\xff\"")},
		{"manifest is a list", manifestZip(t, `[]`)},
		{"manifest without screens", manifestZip(t, `{"screens": []}`)},
		{"screen is not an object", manifestZip(t, `{"screens": ["home"]}`)},
		{"screen without a key", manifestZip(t, `{"screens": [{"tag": "Home", "entry": "home.html"}]}`)},
		{"screen with an invalid key", manifestZip(t, `{"screens": [{"key": "Home Page", "tag": "Home", "entry": "home.html"}]}`)},
		{"screen with a numeric key", manifestZip(t, `{"screens": [{"key": 7, "tag": "Home", "entry": "home.html"}]}`)},
		{"repeated screen", manifestZip(t, `{"screens": [{"key": "a", "tag": "A", "entry": "home.html"}, {"key": "a", "tag": "B", "entry": "home.html"}]}`)},
		{"screen without a tag", manifestZip(t, `{"screens": [{"key": "a", "tag": " ", "entry": "home.html"}]}`)},
		{"screen outside the archive", manifestZip(t, `{"screens": [{"key": "a", "tag": "A", "entry": "../home.html"}]}`)},
		{"screen that is missing", manifestZip(t, `{"screens": [{"key": "a", "tag": "A", "entry": "other.html"}]}`)},
	} {
		p.run(t, step{
			name: "register: " + rejected.title, method: "POST", path: "/api/v1/decks", archive: rejected.archive,
			fields: map[string]string{"name": fmt.Sprintf("Rejected %d", index), "idempotency_key": fmt.Sprintf("rejected-%d", index)},
			want:   400,
		})
	}

	// The key of a failed registration can be used again.
	nextSecond()
	p.run(t, step{
		name: "register with the key of a rejected upload", method: "POST", path: "/api/v1/decks", archive: pageZip(t, page),
		fields: map[string]string{"name": "Second try", "idempotency_key": "rejected-0"}, save: "retried", want: 201,
	})

	p.each(func(server *server, ids map[string]string) { ids["failed"] = server.deckID(t, "Rejected 1") })
	p.run(t,
		get("/api/v1/decks/{failed}", 200),
		get("/api/v1/decks/{failed}/versions", 200),
		get("/api/v1/decks/{failed}/screens", 409),
		get("/api/v1/decks/{failed}/screens/main/versions", 404),
		get("/api/v1/decks/{failed}/files", 409),
		get("/api/v1/decks/{failed}/download", 409),
		get("/api/v1/decks/{failed}/download?version=1", 409),
		get("/v/{failed}/", 404),
		get("/v/{failed}/v1/", 409),
		get("/thumbs/{failed}.png", 404),
		send("POST", "/api/v1/decks/{failed}/versions/1/activate", nil, 409),
		send("PATCH", "/api/v1/decks/{failed}/versions/1", object{"note": "why it failed"}, 200),
		// Writes answer with another form of a deck while it is not ready.
		send("PATCH", "/api/v1/decks/{failed}", object{"name": "Failed"}, 200),
		send("PUT", "/api/v1/decks/{failed}/favorite", object{"favorite": true}, 200),
		send("POST", "/api/v1/decks/{failed}/visit", nil, 200),
		send("POST", "/api/v1/decks/{failed}/move", object{"group_id": nil, "index": 1}, 200),
		get("/api/v1/library", 200),
	)
}

func compareVersions(t *testing.T, p *pair) {
	add := func(title, deck string, archive []byte, fields map[string]string, want int) step {
		return step{name: title, method: "POST", path: "/api/v1/decks/" + deck + "/versions", archive: archive, fields: fields, want: want}
	}
	second := map[string]string{"idempotency_key": "deck-2", "note": "second", "name": "ignored"}
	p.run(t,
		add("add a version", "{deck}", pageZip(t, "<h1>two</h1>"), second, 201),
		add("repeat a version", "{deck}", pageZip(t, "<h1>two</h1>"), second, 200),
		add("a key of another deck", "{plain}", pageZip(t, page), second, 200),
		add("add a rejected version", "{deck}", []byte("no archive"), map[string]string{"idempotency_key": "deck-3"}, 400),
		add("version of a missing deck", "missing", pageZip(t, page), map[string]string{"idempotency_key": "x"}, 404),
		add("version without a key", "{deck}", pageZip(t, page), map[string]string{}, 422),
		add("version with an invalid note", "{deck}", pageZip(t, page), map[string]string{"idempotency_key": "x", "note": "\x01"}, 422),
		step{name: "version without a form", method: "POST", path: "/api/v1/decks/{deck}/versions", want: 422},
		add("change one screen", "{screens}", screensZip(t, "<p>home</p>", "<p>changed</p>"), map[string]string{"idempotency_key": "screens-2"}, 201),

		get("/api/v1/decks/{deck}", 200),
		get("/api/v1/decks/{deck}/versions", 200),
		get("/api/v1/decks/missing", 404),
		get("/api/v1/decks/missing/versions", 404),
		get("/api/v1/decks/{deck}/screens?version=1", 200),
		get("/api/v1/decks/{deck}/screens?version=3", 409),
		get("/api/v1/decks/{deck}/screens?version=9", 404),
		get("/api/v1/decks/{deck}/screens?version=one", 422),
		get("/api/v1/decks/{deck}/screens?version=", 422),
		get("/api/v1/decks/missing/screens", 404),
		get("/api/v1/decks/{deck}/screens/main/versions", 200),
		get("/api/v1/decks/{deck}/screens/other/versions", 404),
		get("/api/v1/decks/missing/screens/main/versions", 404),
		get("/api/v1/decks/{screens}/screens", 200),
		get("/api/v1/decks/{screens}/screens/home/versions", 200),
		get("/api/v1/decks/{screens}/screens/detail/versions", 200),
		get("/api/v1/decks/{deck}/files?version=1", 200),
		get("/api/v1/decks/{deck}/files?version=2", 200),
		get("/api/v1/decks/{deck}/files?version=3", 409),
		get("/api/v1/decks/{deck}/files?version=9", 404),
		get("/api/v1/decks/{deck}/files?version=1.5", 422),
		get("/api/v1/decks/missing/files", 404),
		get("/api/v1/decks/{deck}/download", 200),
		get("/api/v1/decks/{deck}/download?version=1", 200),
		get("/api/v1/decks/{deck}/download?version=3", 409),
		get("/api/v1/decks/{deck}/download?version=9", 404),
		get("/api/v1/decks/{deck}/download?version=x", 422),
		get("/api/v1/decks/missing/download", 404),

		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{"note": hangul + "\n"}, 200),
		step{name: "note of 4000 characters", method: "PATCH", path: "/api/v1/decks/{deck}/versions/1", body: object{"note": strings.Repeat("\uac00", 4000)}, want: 200},
		step{name: "note of 4001 characters", method: "PATCH", path: "/api/v1/decks/{deck}/versions/1", body: object{"note": strings.Repeat("\uac00", 4001)}, want: 422},
		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{"note": "a\x07b"}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{"note": nil}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{"note": 1}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/one", object{"note": "x"}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/one", object{}, 422),
		send("PATCH", "/api/v1/decks/{deck}/versions/9", object{"note": "x"}, 404),
		send("PATCH", "/api/v1/decks/missing/versions/1", object{"note": "x"}, 404),
		send("PATCH", "/api/v1/decks/{deck}/versions/1", object{"note": ""}, 200),

		send("POST", "/api/v1/decks/{deck}/versions/1/activate", nil, 200),
		send("POST", "/api/v1/decks/{deck}/versions/3/activate", nil, 409),
		send("POST", "/api/v1/decks/{deck}/versions/9/activate", nil, 404),
		send("POST", "/api/v1/decks/{deck}/versions/one/activate", nil, 422),
		send("POST", "/api/v1/decks/missing/versions/1/activate", nil, 404),
		send("POST", "/api/v1/decks/{screens}/versions/1/activate", nil, 200),
		get("/api/v1/decks/{deck}/versions", 200),
		get("/api/v1/decks/{screens}/screens/home/versions", 200),
		get("/api/v1/decks/{screens}/screens/detail/versions", 200),
	)
}

func compareViewer(t *testing.T, p *pair) {
	p.run(t, get("/thumbs/{deck}.png", 404), get("/thumbs/missing.png", 404))
	p.each(func(server *server, ids map[string]string) { server.addThumbnail(t, ids["deck"], 1) })
	hangulFile := (&strings.Builder{})
	for _, char := range []byte(hangul) {
		fmt.Fprintf(hangulFile, "%%%02X", char)
	}
	p.run(t,
		get("/thumbs/{deck}.png", 200),
		get("/api/v1/decks/{deck}", 200),
		get("/v/{deck}", 307),
		get("/v/missing", 307),
		get("/v/missing/", 404),
		get("/v/{deck}/", 200),
		get("/v/{deck}/index.html", 200),
		get("/v/{deck}/assets/style.css", 200),
		get("/v/{deck}/assets/app.js", 200),
		get("/v/{deck}/assets/module.mjs", 200),
		get("/v/{deck}/assets/data.json", 200),
		get("/v/{deck}/assets/icon.svg", 200),
		get("/v/{deck}/assets", 404),
		get("/v/{deck}/docs", 200),
		get("/v/{deck}/docs/", 200),
		get("/v/{deck}/docs/table.csv", 200),
		get("/v/{deck}/docs/"+hangulFile.String()+".txt", 200),
		get("/v/{deck}/with%20space%20&%20more/%231%3F.html", 200),
		get("/v/{deck}/LICENSE", 200),
		get("/v/{deck}/binary.bin", 200),
		get("/v/{deck}/missing.css", 404),
		get("/v/{deck}/%2e%2e/%2e%2e/thumb.png", 404),
		get("/v/{deck}/..%2fthumb.png", 404),
		// Everything that starts with "v" is read as a version.
		get("/v/{deck}/vendor.js", 422),
		get("/v/{deck}/v1", 307),
		get("/v/{deck}/v1/", 200),
		get("/v/{deck}/v1/vendor.js", 200),
		get("/v/{deck}/v1/docs/", 200),
		get("/v/{deck}/v1/missing.css", 404),
		get("/v/{deck}/v2/", 200),
		get("/v/{deck}/v3/", 409),
		get("/v/{deck}/v9/", 404),
		get("/v/{deck}/v0/", 404),
		get("/v/{deck}/vx/", 422),
		get("/v/missing/v1/", 404),
		get("/v/{screens}/", 307),
		get("/v/{screens}/v2/", 307),
		get("/v/{screens}/v2/pages/detail.html", 200),
		step{name: "part of a file", method: "GET", path: "/v/{deck}/v1/assets/app.js", headers: map[string]string{"Range": "bytes=0-5"}, want: 206},
		step{method: "HEAD", path: "/v/{deck}/", want: 405},
		send("POST", "/v/{deck}/", nil, 405),
	)
}

func compareGroups(t *testing.T, p *pair) {
	create := func(name, save string, parent any) step {
		return step{method: "POST", path: "/api/v1/groups", body: object{"name": name, "parent_id": parent}, save: save, want: 201}
	}
	post := func(title string, body any, want int) step {
		return step{name: "create a group: " + title, method: "POST", path: "/api/v1/groups", body: body, want: want}
	}
	const longName = "\uac00"
	p.run(t,
		step{method: "POST", path: "/api/v1/groups", body: object{"name": "  Work\u3000"}, save: "work", want: 201},
		create(hangul, "play", nil),
		create("Nested", "nested", "{work}"),
		create("Deep", "deep", "{nested}"),
		create("Nested", "same", "{play}"),
		create(strings.Repeat(longName, 120), "long", nil),
		post("121 characters", object{"name": strings.Repeat(longName, 121)}, 422),
		post("duplicate", object{"name": "Work"}, 409),
		post("duplicate below a group", object{"name": "Nested", "parent_id": "{work}"}, 409),
		post("missing parent", object{"name": "x", "parent_id": "missing"}, 404),
		post("blank name", object{"name": " \t "}, 422),
		post("control character", object{"name": "a\u0007b"}, 422),
		post("formatting character", object{"name": "a\u200bb"}, 422),
		post("no name", object{"parent_id": nil}, 422),
		post("name is null", object{"name": nil}, 422),
		post("name is a number", object{"name": 5}, 422),
		post("empty parent", object{"name": "x", "parent_id": ""}, 422),
		post("numeric parent and no name", object{"parent_id": 5}, 422),
		post("list", "[]", 422),
		post("string", `"x"`, 422),
		post("null", "null", 422),
		post("no body", nil, 422),
		post("malformed JSON", `{"name": "x"`, 422),
		step{
			name: "create a group: text", method: "POST", path: "/api/v1/groups", body: `{"name": "x"}`,
			headers: map[string]string{"Content-Type": "text/plain"}, want: 422,
		},

		send("PATCH", "/api/v1/groups/{nested}", object{"name": "Renamed"}, 200),
		send("PATCH", "/api/v1/groups/{nested}", object{"name": "Renamed"}, 200),
		send("PATCH", "/api/v1/groups/{play}", object{"name": "Work"}, 409),
		send("PATCH", "/api/v1/groups/missing", object{"name": "x"}, 404),
		send("PATCH", "/api/v1/groups/{play}", object{"name": ""}, 422),
		send("PATCH", "/api/v1/groups/{play}", object{}, 422),

		send("POST", "/api/v1/groups/{work}/move", object{"index": 0}, 200),
		send("POST", "/api/v1/groups/{work}/move", object{"index": 99}, 200),
		send("POST", "/api/v1/groups/{work}/move", object{"index": -5}, 200),
		// Without a parent a group stays below its own.
		send("POST", "/api/v1/groups/{deep}/move", object{"index": 0}, 200),
		send("POST", "/api/v1/groups/{deep}/move", object{"index": 1, "parent_id": nil}, 200),
		send("POST", "/api/v1/groups/{deep}/move", object{"index": 0, "parent_id": "{nested}"}, 200),
		send("POST", "/api/v1/groups/{work}/move", object{"index": 0, "parent_id": "{deep}"}, 409),
		send("POST", "/api/v1/groups/{work}/move", object{"index": 0, "parent_id": "{work}"}, 409),
		send("PATCH", "/api/v1/groups/{nested}", object{"name": "Nested"}, 200),
		send("POST", "/api/v1/groups/{same}/move", object{"index": 0, "parent_id": "{work}"}, 409),
		send("POST", "/api/v1/groups/{same}/move", object{"index": 0, "parent_id": "missing"}, 404),
		send("POST", "/api/v1/groups/missing/move", object{"index": 0}, 404),
		send("POST", "/api/v1/groups/{same}/move", object{}, 422),
		send("POST", "/api/v1/groups/{same}/move", object{"index": "0"}, 422),
		send("POST", "/api/v1/groups/{same}/move", object{"index": true}, 422),
		send("POST", "/api/v1/groups/{same}/move", object{"index": 1.5}, 422),
		send("POST", "/api/v1/groups/{same}/move", object{"index": 0, "parent_id": ""}, 422),
		get("/api/v1/library", 200),
	)
}

func compareDecks(t *testing.T, p *pair) {
	move := func(ids any, group any, index any, want int) step {
		return send("POST", "/api/v1/decks/move", object{"deck_ids": ids, "group_id": group, "index": index}, want)
	}
	all := []string{"{plain}", "{deck}", "{screens}"}
	p.run(t,
		send("PATCH", "/api/v1/decks/{plain}", object{"name": " Plain "}, 200),
		send("PATCH", "/api/v1/decks/{plain}", object{"name": strings.Repeat("x", 121)}, 422),
		send("PATCH", "/api/v1/decks/{plain}", object{"name": false}, 422),
		send("PATCH", "/api/v1/decks/missing", object{"name": "x"}, 404),

		send("POST", "/api/v1/decks/{deck}/move", object{"group_id": "{work}", "index": 0}, 200),
		send("POST", "/api/v1/decks/{plain}/move", object{"group_id": "{work}", "index": -1}, 200),
		send("POST", "/api/v1/decks/{plain}/move", object{"group_id": "{work}", "index": 9}, 200),
		send("POST", "/api/v1/decks/{plain}/move", object{"index": 0}, 200),
		send("POST", "/api/v1/decks/{plain}/move", object{"group_id": "missing", "index": 0}, 404),
		send("POST", "/api/v1/decks/missing/move", object{"index": 0}, 404),
		send("POST", "/api/v1/decks/{plain}/move", object{"group_id": 1, "index": "0"}, 422),
		send("POST", "/api/v1/decks/{plain}/move", object{}, 422),

		move(all, "{deep}", 0, 200),
		move(all, "{deep}", 0, 200),
		move([]string{"{screens}", "{deck}"}, "{play}", 5, 200),
		move([]string{"{screens}"}, nil, 1, 200),
		move([]string{"{deck}", "missing"}, nil, 0, 404),
		move([]string{"{deck}"}, "missing", 0, 404),
		move([]string{"{deck}", "{deck}"}, nil, 0, 422),
		move([]string{" "}, nil, 0, 422),
		move([]string{}, nil, 0, 422),
		move([]any{1, "{deck}", nil}, nil, 0, 422),
		move("{deck}", nil, 0, 422),
		move([]string{"{deck}"}, nil, -1, 422),
		send("POST", "/api/v1/decks/move", object{}, 422),

		send("PUT", "/api/v1/decks/{deck}/favorite", object{"favorite": true}, 200),
		send("PUT", "/api/v1/decks/{deck}/favorite", object{"favorite": 1}, 422),
		send("PUT", "/api/v1/decks/{deck}/favorite", object{}, 422),
		send("PUT", "/api/v1/decks/missing/favorite", object{"favorite": true}, 404),
		send("PUT", "/api/v1/decks/favorites", object{"deck_ids": all, "favorite": true}, 200),
		send("PUT", "/api/v1/decks/favorites", object{"deck_ids": []string{"{deck}"}, "favorite": false}, 200),
		send("PUT", "/api/v1/decks/favorites", object{"deck_ids": []string{"{deck}", "missing"}, "favorite": true}, 404),
		send("PUT", "/api/v1/decks/favorites", object{"deck_ids": []string{}, "favorite": "yes"}, 422),
		send("PUT", "/api/v1/decks/favorites", object{}, 422),

		send("POST", "/api/v1/decks/{deck}/visit", nil, 200),
		send("POST", "/api/v1/decks/missing/visit", nil, 404),
		get("/api/v1/decks/{deck}", 200),
		get("/api/v1/decks", 200),
		get("/api/v1/library", 200),
	)
}

func compareConsoleSession(t *testing.T, p *pair) {
	visit := func(title string, headers map[string]string, want int) step {
		return step{name: "console write " + title, method: "POST", path: "/api/v1/decks/{deck}/visit", headers: headers, anonymous: true, want: want}
	}
	p.run(t,
		// The first test already received the cookie, and a fresh one is kept.
		get("/", 200),
		visit("from the console", map[string]string{"Origin": "{server}"}, 200),
		visit("with a referrer", map[string]string{"Referer": "{server}/?deck=1"}, 200),
		visit("with fetch metadata", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200),
		visit("from another site", map[string]string{"Origin": "http://example.com"}, 401),
		visit("from another site by referrer", map[string]string{"Referer": "http://example.com/"}, 401),
		visit("without an origin", nil, 401),
		// Behind a proxy that ends HTTPS the cookie is issued again.
		step{name: "console over HTTPS", method: "GET", path: "/", headers: map[string]string{"X-Forwarded-Proto": "https"}, want: 200},
	)
}

func compareDeletion(t *testing.T, p *pair) {
	p.run(t,
		send("DELETE", "/api/v1/groups/{play}", nil, 409),
		send("DELETE", "/api/v1/groups/{work}", nil, 409),
		send("DELETE", "/api/v1/groups/{long}", nil, 204),
		send("DELETE", "/api/v1/groups/{long}", nil, 404),
		send("DELETE", "/api/v1/decks/{deck}", nil, 204),
		send("DELETE", "/api/v1/decks/{deck}", nil, 404),
		get("/api/v1/decks/{deck}", 404),
		get("/v/{deck}/", 404),
		get("/v/{deck}/v1/", 404),
		get("/thumbs/{deck}.png", 404),
		get("/api/v1/decks", 200),
		get("/api/v1/library", 200),
	)
	p.each(func(server *server, ids map[string]string) {
		if left, _ := filepath.Glob(filepath.Join(server.storage, "decks", ids["deck"])); len(left) > 0 {
			t.Errorf("%s left the files of a deleted deck", server.name)
		}
	})
}

// The limits of uploads and the console switch come from the environment.
func TestParityOfSettings(t *testing.T) {
	t.Parallel()
	p := startPair(t, map[string]string{
		"MIRAGEGLASS_CONSOLE_WRITE":   "off",
		"MIRAGEGLASS_MAX_ZIP_BYTES":   "2000",
		"MIRAGEGLASS_MAX_ENTRIES":     "3",
		"MIRAGEGLASS_MAX_ENTRY_BYTES": "300",
		"MIRAGEGLASS_MAX_TOTAL_BYTES": "500",
	})
	register := func(title string, entries map[string]string, want int) step {
		return step{
			name: title, method: "POST", path: "/api/v1/decks", archive: testkit.MakeZip(t, entries),
			fields: map[string]string{"name": title, "idempotency_key": title}, want: want,
		}
	}
	large := strings.Repeat("x", 300)
	// Random enough to stay large in the archive.
	var incompressible strings.Builder
	for index := range 1500 {
		fmt.Fprintf(&incompressible, "%x", index*index*7919%65521)
	}
	accepted := register("at the limits", map[string]string{"index.html": large, "a": strings.Repeat("x", 200), "b": ""}, 201)
	accepted.save = "deck"
	p.run(t,
		get("/", 200),
		accepted,
		register("too many entries", map[string]string{"index.html": "", "a": "", "b": "", "c": ""}, 400),
		register("large entry", map[string]string{"index.html": large + "x"}, 400),
		register("large total", map[string]string{"index.html": large, "a": large}, 400),
		register("large archive", map[string]string{"index.html": incompressible.String()}, 400),
		step{
			name: "console write while it is off", method: "POST", path: "/api/v1/decks/{deck}/visit",
			headers: map[string]string{"Origin": "{server}"}, anonymous: true, want: 401,
		},
		send("POST", "/api/v1/decks/{deck}/visit", nil, http.StatusOK),
	)
}
