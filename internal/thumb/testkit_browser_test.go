package thumb_test

import (
	"bytes"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mirageglass/internal/testkit"
)

// The browser helper of the test kit shares the launch and the waiting code of
// this package, so it is tested here, against a page that uses everything the
// tests of the console need.

const rows = `<style>
.row { display: flex; width: 200px; height: 30px; }
.row button { flex: 1; }
</style>
<div class="row" data-id="A"><button draggable="true"><span>Alpha</span></button></div>
<div class="row" data-id="B"><button draggable="true"><span>Beta</span></button></div>
<div id="pad" style="width: 200px; height: 30px">Pad</div>
<script>
// Like the projects of the console: a row takes the drop, but the button in it
// is what can be dragged.
for (const row of document.querySelectorAll('.row')) {
  const button = row.firstChild, id = row.dataset.id;
  button.ondragstart = event => { event.dataTransfer.setData('text/plain', id); top.log.push(['dragstart', id]); };
  button.ondragend = () => top.log.push(['dragend', id]);
  row.ondragover = event => event.preventDefault();
  row.ondrop = event => {
    event.preventDefault();
    const rect = row.getBoundingClientRect(), half = event.clientY < rect.top + rect.height / 2 ? 'before' : 'after';
    top.log.push(['drop', event.dataTransfer.getData('text/plain'), half, id]);
  };
}
const pad = document.getElementById('pad');
pad.onmousedown = event => { event.preventDefault(); top.log.push(['down', event.offsetY]); };
pad.onmouseup = event => top.log.push(['up', event.offsetX, event.offsetY]);
</script>`

const controls = `<!doctype html>
<html><head><meta charset="utf-8"><title>Controls</title><style>
body { margin: 8px; }
.item { width: 120px; height: 30px; margin: 4px; background: #ddd; }
#space { height: 3000px; }
</style></head><body>
<button id="plain" class="one two" data-kind="a/v1/b">  Press
   me <script>/* not text */</script></button>
<button id="off" disabled>Off</button>
<button id="gone" style="display:none">Gone</button>
<input id="name"><textarea id="note">old</textarea>
<select id="choice"><option value="a">A</option><option value="b">B</option></select>
<input id="box" type="checkbox">
<input id="file" type="file" hidden>
<a id="save" href="/deck.zip">Save</a>
<div id="list">
<div class="item" draggable="true" data-id="1">First</div>
<div class="item" draggable="true" data-id="2">Second</div>
<div class="item" draggable="true" data-id="3">Third</div>
</div>
<iframe id="frame" src="/frame"></iframe>
<div id="rows">` + rows + `</div>
<div id="space"></div>
<button id="late" style="visibility:hidden">Late</button>
<script>
window.log = [];
const byId = id => document.getElementById(id);
byId('plain').onclick = event => log.push(['click', event.ctrlKey, event.shiftKey, event.isTrusted]);
byId('late').onclick = event => log.push(['late', event.offsetX, event.offsetY]);
byId('name').onkeydown = event => log.push(['key', event.key]);
byId('choice').onchange = event => log.push(['choice', event.target.value]);
byId('file').onchange = async event => {
  const file = event.target.files[0];
  log.push(['file', file.name, file.type, await file.text()]);
};
for (const item of document.querySelectorAll('.item')) {
  item.ondragstart = event => event.dataTransfer.setData('text/plain', item.dataset.id);
  item.ondragover = event => event.preventDefault();
  item.ondrop = event => {
    event.preventDefault();
    log.push(['drop', event.dataTransfer.getData('text/plain'), item.dataset.id, event.offsetY]);
  };
  item.ondragend = () => log.push(['dragend', item.dataset.id]);
}
const send = async name => {
  const response = await fetch('/echo', {method: 'POST', body: JSON.stringify({name})});
  return [response.status, await response.text()];
};
</script>
</body></html>`

func startControls(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "1", HttpOnly: true})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, controls)
		case "/frame":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<body><button onclick="this.textContent = 'Clicked'">Inside</button>`+rows+`</body>`)
		case "/echo":
			w.Header().Set("Content-Type", "application/json")
			io.Copy(w, r.Body)
		case "/deck.zip":
			w.Header().Set("Content-Disposition", `attachment; filename="deck_v3.zip"`)
			io.WriteString(w, "zip content")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func expectLog(t *testing.T, page *testkit.Page, want ...string) {
	t.Helper()
	var log []string
	testkit.Eventually(t, 5*time.Second, "the page logs "+strings.Join(want, " "), func() bool {
		page.Evaluate("log.map(entry => JSON.stringify(entry))", &log)
		return len(log) >= len(want)
	})
	if !slices.Equal(log, want) {
		t.Errorf("log %q, want %q", log, want)
	}
	page.Evaluate("log.length = 0;", nil)
}

func TestBrowserHelperActions(t *testing.T) {
	browser := testkit.LaunchBrowser(t)
	page := browser.NewPage(1000, 700)
	page.AddInitScript("window.early = document.readyState;")
	page.Goto(startControls(t) + "/")

	var early string
	if page.Evaluate("window.early", &early); early != "loading" {
		t.Errorf("the init script ran at %q", early)
	}
	plain := page.Locator("#plain")
	plain.ExpectVisible()
	plain.ExpectText("Press me")
	plain.ExpectTextContains("Press")
	plain.ExpectClass("one two")
	plain.ExpectNotClass("one")
	plain.ExpectAttribute("data-kind", "a/v1/b")
	plain.ExpectAttributeMatches("data-kind", "/v1/")
	plain.ExpectNotEmpty()
	plain.ExpectEnabled()
	page.Locator("#off").ExpectDisabled()
	page.Locator("#gone").ExpectHidden()
	page.Locator("#missing").ExpectHidden()
	if page.Locator("#gone").IsVisible() || !plain.IsVisible() {
		t.Error("wrong visibility")
	}

	plain.Click()
	plain.Click(testkit.Control)
	plain.Click(testkit.Shift)
	expectLog(t, page, `["click",false,false,true]`, `["click",true,false,true]`, `["click",false,true,true]`)

	// A click waits for the element and scrolls to it.
	page.Evaluate("() => { setTimeout(() => { document.getElementById('late').style.visibility = ''; }, 300); }", nil)
	page.Locator("#late").ClickAt(5, 6)
	expectLog(t, page, `["late",5,6]`)

	name, note := page.Locator("#name"), page.Locator("#note")
	name.Fill("first")
	name.Fill("second")
	name.ExpectValue("second")
	name.ExpectFocused()
	name.Press("Enter")
	page.Press("ArrowDown")
	page.Press("Escape")
	expectLog(t, page, `["key","Enter"]`, `["key","ArrowDown"]`, `["key","Escape"]`)
	name.Fill("")
	name.ExpectValue("")
	expectLog(t, page, `["key","Delete"]`)
	note.Fill("one\ntwo")
	if value := note.InputValue(); value != "one\ntwo" {
		t.Errorf("text area %q", value)
	}
	page.Locator("#choice").SelectOption("b")
	expectLog(t, page, `["choice","b"]`)
	box := page.Locator("#box")
	box.ExpectChecked(false)
	box.Check()
	box.Uncheck()
	page.Locator("#file").SetInputFiles(testkit.InputFile{Name: "a.zip", MIMEType: "application/zip", Data: []byte("data")})
	expectLog(t, page, `["file","a.zip","application/zip","data"]`)

	items := page.Locator("#list").Locator(".item")
	items.ExpectCount(3)
	items.Nth(1).ExpectText("Second")
	items.HasText("third").ExpectAttribute("data-id", "3")
	var ids []string
	items.EvaluateAll("items => items.map(item => item.dataset.id)", &ids)
	if !slices.Equal(ids, []string{"1", "2", "3"}) {
		t.Errorf("ids %q", ids)
	}
	var id string
	if items.First().Evaluate("(item, suffix) => item.dataset.id + suffix", &id, "!"); id != "1!" {
		t.Errorf("id %q", id)
	}
	items.First().DragToAt(items.Nth(2), 20, 3)
	expectLog(t, page, `["drop","1","3",3]`, `["dragend","1"]`)
	items.First().DragTo(items.First())
	expectLog(t, page, `["drop","1","1",15]`, `["dragend","1"]`)

	inside := page.Frame("#frame").Locator("body > button")
	inside.Click()
	inside.ExpectText("Clicked")

	// The mouse drags what it presses, which may be a child of the element.
	for _, area := range []*testkit.Locator{page.Locator("#rows"), page.Frame("#frame").Locator("body")} {
		first, second := area.Locator(".row").Nth(0), area.Locator(".row").Nth(1)
		second.DragToAt(first, 30, 2)
		expectLog(t, page, `["dragstart","B"]`, `["drop","B","before","A"]`, `["dragend","B"]`)
		first.DragToAt(second, 30, 28)
		expectLog(t, page, `["dragstart","A"]`, `["drop","A","after","B"]`, `["dragend","A"]`)
		first.DragTo(first)
		expectLog(t, page, `["dragstart","A"]`, `["drop","A","after","A"]`, `["dragend","A"]`)

		// Without anything draggable the page only gets mouse events.
		pad := area.Locator("#pad")
		pad.DragToAt(pad, 150, 20)
		expectLog(t, page, `["down",15]`, `["up",150,20]`)
	}

	page.SetViewport(500, 400)
	page.WaitForFunction("width => innerWidth === width", 500)
	before := plain.BoundingBox()
	page.Evaluate("scrollTo(0, 5)", nil)
	if after := plain.BoundingBox(); after.Y != before.Y-5 || after.Width != before.Width {
		t.Errorf("box %+v, then %+v", before, after)
	}

	folder := filepath.Join(t.TempDir(), "pictures")
	t.Setenv("MIRAGEGLASS_TEST_SCREENSHOTS", folder)
	page.Capture("controls")
	data, err := os.ReadFile(filepath.Join(folder, "controls.png"))
	if err != nil {
		t.Fatal(err)
	}
	picture, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || picture.Width != 500 || picture.Height < 3000 {
		t.Errorf("picture %dx%d %v", picture.Width, picture.Height, err)
	}
	page.SetContent("<p>Replaced</p>")
	page.Locator("p").ExpectText("Replaced")
	if errors := page.Errors(); len(errors) > 0 {
		t.Errorf("script errors %q", errors)
	}
}

func TestBrowserHelperRecords(t *testing.T) {
	browser := testkit.LaunchBrowser(t)
	address := startControls(t)
	context := browser.NewContext(testkit.ContextOptions{
		Width: 800, Height: 600, Touch: true, Permissions: []string{"clipboard-read", "clipboard-write"},
	})
	page := context.NewPage()
	page.Goto(address + "/")

	send := func(name string) (status float64, body string) {
		t.Helper()
		var result [2]any
		page.Evaluate("send", &result, name)
		return result[0].(float64), result[1].(string)
	}
	var sent, received struct{ Name string }
	response := page.ExpectResponse(func(response *testkit.PageResponse) bool {
		return response.Request.Method == "POST" && strings.HasSuffix(response.URL, "/echo")
	}, func() { send("one") })
	response.Request.JSON(t, &sent)
	response.JSON(&received)
	if response.Status != 200 || sent.Name != "one" || received.Name != "one" {
		t.Errorf("status %d, sent %+v, received %+v", response.Status, sent, received)
	}

	page.Route("**/echo", func(route *testkit.Route) { route.Fulfill(500, "application/json", "{}") })
	if status, body := send("two"); status != 500 || body != "{}" {
		t.Errorf("fulfilled: %v %s", status, body)
	}
	page.Unroute("**/echo")
	page.Delay("**/echo", 400*time.Millisecond)
	start := time.Now()
	if status, body := send("three"); status != 200 || body != `{"name":"three"}` {
		t.Errorf("delayed: %v %s", status, body)
	}
	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Errorf("delayed by %v", elapsed)
	}
	posts := 0
	for _, request := range page.Requests() {
		if request.Method == "POST" {
			posts++
		}
	}
	if posts != 3 {
		t.Errorf("%d POST requests", posts)
	}

	download := page.ExpectDownload(func() { page.Locator("#save").Click() })
	if download.SuggestedFilename != "deck_v3.zip" || string(download.Data) != "zip content" {
		t.Errorf("download %s %q", download.SuggestedFilename, download.Data)
	}

	var text string
	page.Evaluate("navigator.clipboard.writeText('copied')", nil)
	if page.Evaluate("navigator.clipboard.readText()", &text); text != "copied" {
		t.Errorf("clipboard %q", text)
	}
	var touch bool
	if page.Evaluate("'ontouchstart' in window && navigator.maxTouchPoints > 0", &touch); !touch {
		t.Error("no touch screen")
	}

	var answer bool
	page.Evaluate("confirm('Sure?')", &answer)
	page.Evaluate("() => { console.warn('careful', 1); setTimeout(() => { throw new Error('broken'); }); }", nil)
	testkit.Eventually(t, 5*time.Second, "the error is recorded", func() bool { return len(page.Errors()) > 0 })
	if dialogs := page.Dialogs(); answer || len(dialogs) != 1 || dialogs[0] != (testkit.Dialog{Type: "confirm", Message: "Sure?"}) {
		t.Errorf("answer %v, dialogs %+v", answer, dialogs)
	}
	if errors := page.Errors(); !strings.HasPrefix(errors[0], "Error: broken") {
		t.Errorf("script errors %q", errors)
	}
	if console := page.Console(); !slices.Contains(console, testkit.ConsoleMessage{Type: "warning", Text: "careful 1"}) {
		t.Errorf("console %+v", console)
	}

	// Sessions do not share cookies or storage.
	cookies := func(context *testkit.BrowserContext) string {
		names := []string{}
		for _, cookie := range context.Cookies() {
			names = append(names, fmt.Sprintf("%s=%s %v", cookie.Name, cookie.Value, cookie.HTTPOnly))
		}
		return strings.Join(names, ",")
	}
	page.Evaluate("localStorage.setItem('key', 'kept');", nil)
	second := browser.NewContext(testkit.ContextOptions{})
	if got := cookies(second); got != "" {
		t.Errorf("a new session has the cookies %s", got)
	}
	fresh := second.NewPage()
	fresh.Goto(address + "/")
	var stored *string
	if fresh.Evaluate("localStorage.getItem('key')", &stored); stored != nil {
		t.Errorf("a new session has the value %q", *stored)
	}
	second.Close()
	if got := cookies(context); got != "session=1 true" {
		t.Errorf("cookies %s", got)
	}
	context.ClearCookies()
	if got := cookies(context); got != "" {
		t.Errorf("cookies %s after clearing", got)
	}
	page.Reload()
	if page.Evaluate("localStorage.getItem('key')", &stored); stored == nil || *stored != "kept" {
		t.Error("the storage did not survive the reload")
	}
	if got := cookies(context); got == "" {
		t.Error("the page was not requested again")
	}
}
