package testkit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/input"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"mirageglass/internal/config"
	"mirageglass/internal/thumb"
)

// This file drives a headless browser for tests of the console. A call that
// cannot do its work ends the test, so call everything here from the goroutine
// of the test.
//
//	browser := testkit.LaunchBrowser(t)
//	page := browser.NewPage(1280, 900)
//	page.Goto(app.URL + "/")
//	page.Locator("#new-group").Click()
//	page.Locator("#dialog-title").ExpectText("New project")

const (
	// actionTimeout limits navigation, actions and waits.
	actionTimeout = 30 * time.Second
	// expectTimeout limits the Expect methods. See Locator.Within.
	expectTimeout = 5 * time.Second
	pollInterval  = 50 * time.Millisecond
)

// Eventually waits until the condition holds, or ends the test.
func Eventually(t testing.TB, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !condition(); time.Sleep(pollInterval) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v: %s", timeout, what)
		}
	}
}

// --- browser ---------------------------------------------------------------------

// Browser is a running headless browser.
type Browser struct {
	t     testing.TB
	ctx   context.Context
	close func()

	mutex     sync.Mutex
	downloads []*download
}

type download struct {
	id, url, name string
	state         browser.DownloadProgressState
}

// LaunchBrowser starts the browser that MIRAGEGLASS_TEST_BROWSER names, or else
// the one that thumbnails would use, and closes it when the test ends. Without
// any browser the test is skipped.
func LaunchBrowser(t testing.TB) *Browser {
	t.Helper()
	executable := os.Getenv("MIRAGEGLASS_TEST_BROWSER")
	if executable != "" {
		if _, err := exec.LookPath(executable); err != nil {
			t.Fatalf("MIRAGEGLASS_TEST_BROWSER: %v", err)
		}
	} else {
		settings, err := config.Load(config.Options{BaseDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		found, ok := thumb.FindBrowser(settings)
		if !ok {
			t.Skip("Chrome, Chromium or Edge is not installed")
		}
		executable = found
	}
	// The folder for downloads must outlive the browser, so it comes first.
	t.TempDir()
	allocator, closeAllocator := chromedp.NewExecAllocator(context.Background(), thumb.LaunchOptions(executable)...)
	ctx, closeTab := chromedp.NewContext(allocator)
	b := &Browser{t: t, ctx: ctx, close: sync.OnceFunc(func() {
		closeAllocator()
		closeTab()
	})}
	t.Cleanup(b.Close)
	if err := chromedp.Do(ctx); err != nil {
		t.Fatalf("start %s: %v", executable, err)
	}
	if err := chromedp.ListenBrowser(ctx, b.record); err != nil {
		t.Fatal(err)
	}
	return b
}

// Close ends the browser with all its pages.
func (b *Browser) Close() { b.close() }

func (b *Browser) record(event any) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	switch event := event.(type) {
	case *browser.EventDownloadWillBegin:
		b.downloads = append(b.downloads, &download{id: event.GUID, url: event.URL, name: event.SuggestedFilename})
	case *browser.EventDownloadProgress:
		for _, item := range b.downloads {
			if item.id == event.GUID {
				item.state = event.State
			}
		}
	}
}

// ContextOptions adjusts NewContext.
type ContextOptions struct {
	// Width and Height set the viewport; zero means 1280x720.
	Width, Height int64
	// Touch makes the pages see a touch screen.
	Touch bool
	// Permissions are granted to every site, for example "clipboard-read".
	Permissions []string
}

// BrowserContext is an independent browser session with its own cookies and storage.
type BrowserContext struct {
	browser   *Browser
	id        cdp.BrowserContextID
	options   ContextOptions
	downloads string
	pages     []*Page
}

// NewContext opens a session without cookies or stored data.
func (b *Browser) NewContext(options ContextOptions) *BrowserContext {
	b.t.Helper()
	if options.Width == 0 || options.Height == 0 {
		options.Width, options.Height = 1280, 720
	}
	created, err := chromedp.CallBrowser(b.ctx, target.CreateBrowserContext, target.CreateBrowserContextParams{})
	if err != nil {
		b.t.Fatal(err)
	}
	c := &BrowserContext{browser: b, id: created.BrowserContextID, options: options, downloads: b.t.TempDir()}
	if _, err := chromedp.CallBrowser(b.ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior: browser.SetDownloadBehaviorBehaviorAllowAndName, BrowserContextID: c.id,
		DownloadPath: c.downloads, EventsEnabled: new(true),
	}); err != nil {
		b.t.Fatal(err)
	}
	for _, name := range options.Permissions {
		if _, err := chromedp.CallBrowser(b.ctx, browser.SetPermission, browser.SetPermissionParams{
			Permission: &browser.PermissionDescriptor{Name: name},
			Setting:    browser.PermissionSettingGranted, BrowserContextID: c.id,
		}); err != nil {
			b.t.Fatalf("grant %s: %v", name, err)
		}
	}
	return c
}

// NewPage opens a page in a session of its own.
func (b *Browser) NewPage(width, height int64) *Page {
	b.t.Helper()
	return b.NewContext(ContextOptions{Width: width, Height: height}).NewPage()
}

// Close closes the session and its pages.
func (c *BrowserContext) Close() {
	c.browser.t.Helper()
	for _, p := range c.pages {
		p.Close()
	}
	if _, err := chromedp.CallBrowser(c.browser.ctx, target.DisposeBrowserContext,
		target.DisposeBrowserContextParams{BrowserContextID: c.id}); err != nil {
		c.browser.t.Fatal(err)
	}
}

// Cookies returns all cookies of the session.
func (c *BrowserContext) Cookies() []*network.Cookie {
	c.browser.t.Helper()
	result, err := chromedp.CallBrowser(c.browser.ctx, storage.GetCookies, storage.GetCookiesParams{BrowserContextID: c.id})
	if err != nil {
		c.browser.t.Fatal(err)
	}
	return result.Cookies
}

// ClearCookies removes all cookies of the session.
func (c *BrowserContext) ClearCookies() {
	c.browser.t.Helper()
	if _, err := chromedp.CallBrowser(c.browser.ctx, storage.ClearCookies,
		storage.ClearCookiesParams{BrowserContextID: c.id}); err != nil {
		c.browser.t.Fatal(err)
	}
}

// --- page ------------------------------------------------------------------------

// Page is one tab. It records requests, responses, script errors, console
// messages and native dialogs from its start. Native dialogs are dismissed.
type Page struct {
	t       testing.TB
	context *BrowserContext
	ctx     context.Context
	close   func()

	mutex     sync.Mutex
	requests  []*PageRequest
	responses []*PageResponse
	active    map[network.RequestID]*PageRequest
	errors    []string
	console   []ConsoleMessage
	dialogs   []Dialog
	routes    []*pageRoute
	dragged   chan *input.DragData
}

// Dialog is a native dialog that a page opened, such as an alert.
type Dialog struct{ Type, Message string }

// ConsoleMessage is an entry in the console of the browser.
type ConsoleMessage struct{ Type, Text string }

// NewPage opens an empty tab in the session.
func (c *BrowserContext) NewPage() *Page {
	t := c.browser.t
	t.Helper()
	p := &Page{t: t, context: c, active: map[network.RequestID]*PageRequest{}}
	p.ctx, p.close = chromedp.NewContext(c.browser.ctx,
		chromedp.WithExistingBrowserContext(c.id), chromedp.WithListener(p.record))
	// The tab lives as long as the context of its first command, so that one
	// must not carry a deadline.
	watchdog := time.AfterFunc(actionTimeout, p.close)
	defer watchdog.Stop()
	if err := chromedp.Do(p.ctx,
		p.viewport(c.options.Width, c.options.Height),
		thumb.DefaultMedia(),
		// Pages in the background behave as if they had the focus.
		command(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
	); err != nil {
		t.Fatalf("open a page: %v", err)
	}
	c.pages = append(c.pages, p)
	return p
}

// Close closes the tab.
func (p *Page) Close() { p.close() }

// Context returns the session of the page.
func (p *Page) Context() *BrowserContext { return p.context }

func command[P, R any](name cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, tab *chromedp.Target) error {
		_, err := cdp.Call(ctx, tab, name, params)
		return err
	})
}

// do runs browser commands with the usual time limit.
func (p *Page) do(what string, actions ...chromedp.Action[chromedp.Void]) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, actionTimeout)
	defer cancel()
	if err := chromedp.Do(ctx, actions...); err != nil {
		p.t.Fatalf("%s: %v", what, err)
	}
}

func (p *Page) viewport(width, height int64) chromedp.Action[chromedp.Void] {
	if p.context.options.Touch {
		return chromedp.EmulateViewport(width, height, chromedp.EmulateTouch)
	}
	return chromedp.EmulateViewport(width, height)
}

// SetViewport changes the size of the visible area.
func (p *Page) SetViewport(width, height int64) {
	p.t.Helper()
	p.do("set the viewport", p.viewport(width, height))
}

// Goto opens an address and waits until the network is quiet.
func (p *Page) Goto(address string) {
	p.t.Helper()
	p.do("open "+address, thumb.Quiet(chromedp.Navigate(address)))
}

// Reload loads the page again and waits until the network is quiet.
func (p *Page) Reload() {
	p.t.Helper()
	p.do("reload", thumb.Quiet(chromedp.Reload()))
}

// SetContent replaces the document.
func (p *Page) SetContent(html string) {
	p.t.Helper()
	p.Evaluate(`html => new Promise(resolve => {
		document.open();
		document.write(html);
		document.close();
		if (document.readyState === 'complete') resolve();
		else addEventListener('load', () => resolve(), {once: true});
	})`, nil, html)
}

// AddInitScript runs a script in every document that the page opens from now
// on, before the scripts of the document.
func (p *Page) AddInitScript(source string) {
	p.t.Helper()
	p.do("add an init script", command(page.AddScriptToEvaluateOnNewDocument,
		page.AddScriptToEvaluateOnNewDocumentParams{Source: source}))
}

// URL returns the current address.
func (p *Page) URL() string {
	p.t.Helper()
	var address string
	p.Evaluate("location.href", &address)
	return address
}

// Wait pauses the test. Prefer waiting for a condition.
func (p *Page) Wait(duration time.Duration) { time.Sleep(duration) }

// --- scripts ---------------------------------------------------------------------

// Evaluate runs a JavaScript expression, waits for it if it is a promise, and
// decodes its value into result, which may be nil. If the expression is a
// function, it is called with the arguments.
func (p *Page) Evaluate(expression string, result any, arguments ...any) {
	p.t.Helper()
	if err := p.evaluate(expression, result, arguments); err != nil {
		p.t.Fatalf("evaluate %s: %v", expression, err)
	}
}

// WaitForFunction waits until a JavaScript expression, or the function that it
// is, returns a true value.
func (p *Page) WaitForFunction(expression string, arguments ...any) {
	p.t.Helper()
	p.poll(actionTimeout, "wait for "+expression, func() string {
		var value any
		if err := p.evaluate(expression, &value, arguments); err != nil {
			return err.Error()
		}
		switch value {
		case nil, false, 0.0, "":
			return fmt.Sprintf("the value is %v", value)
		}
		return ""
	})
}

func (p *Page) evaluate(expression string, result any, arguments []any) error {
	ctx, cancel := context.WithTimeout(p.ctx, actionTimeout)
	defer cancel()
	value, err := chromedp.Run(ctx, chromedp.Evaluate[*runtime.RemoteObject](
		expression, chromedp.EvalAwaitPromise, userGesture))
	if err != nil {
		return err
	}
	switch {
	case value.Type == runtime.RemoteObjectTypeFunction:
		return p.call(expression, result, arguments...)
	case value.ObjectID != "":
		data, err := chromedp.Run(ctx, chromedp.CallFunctionOn[[]byte]("function() { return this; }",
			func(params *runtime.CallFunctionOnParams) { params.ObjectID = value.ObjectID }))
		if err != nil {
			return err
		}
		return decode(data, result)
	default:
		return decode(value.Value, result)
	}
}

// call calls a JavaScript function.
func (p *Page) call(function string, result any, arguments ...any) error {
	list := []string{}
	for _, argument := range arguments {
		data, err := json.Marshal(argument)
		if err != nil {
			return err
		}
		list = append(list, string(data))
	}
	ctx, cancel := context.WithTimeout(p.ctx, actionTimeout)
	defer cancel()
	function = strings.TrimRight(function, "; \t\r\n")
	data, err := chromedp.Run(ctx, chromedp.Evaluate[[]byte](
		"("+function+")("+strings.Join(list, ", ")+")", chromedp.EvalAwaitPromise, userGesture))
	if err != nil {
		return err
	}
	return decode(data, result)
}

func userGesture(params *runtime.EvaluateParams) { params.UserGesture = new(true) }

func decode(data []byte, result any) error {
	if result == nil {
		return nil
	}
	if len(data) == 0 {
		// The value is undefined.
		data = []byte("null")
	}
	return json.Unmarshal(data, result)
}

// poll repeats an attempt until it returns no problem, or ends the test with
// the last one.
func (p *Page) poll(timeout time.Duration, what string, attempt func() (problem string)) {
	p.t.Helper()
	for deadline := time.Now().Add(timeout); ; time.Sleep(pollInterval) {
		problem := attempt()
		if problem == "" {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s: timed out after %v: %s", what, timeout, problem)
		}
	}
}

// --- what the page did --------------------------------------------------------------

// PageRequest is a request that a page sent.
type PageRequest struct {
	Method, URL string
	Body        []byte

	id network.RequestID
	// ended is guarded by the mutex of the page.
	ended bool
}

// JSON decodes the body of the request.
func (r *PageRequest) JSON(t testing.TB, target any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, target); err != nil {
		t.Fatalf("%s %s: no JSON in %q: %v", r.Method, r.URL, r.Body, err)
	}
}

// PageResponse is a response that a page received.
type PageResponse struct {
	Request *PageRequest
	URL     string
	Status  int
	Header  map[string]any

	page *Page
}

// Body returns the content. The browser forgets it when the page is left.
func (r *PageResponse) Body() []byte {
	p := r.page
	p.t.Helper()
	p.poll(actionTimeout, "read "+r.URL, func() string {
		p.mutex.Lock()
		defer p.mutex.Unlock()
		if !r.Request.ended {
			return "the response is not complete"
		}
		return ""
	})
	ctx, cancel := context.WithTimeout(p.ctx, actionTimeout)
	defer cancel()
	result, err := chromedp.Call(ctx, network.GetResponseBody, network.GetResponseBodyParams{RequestID: r.Request.id})
	if err != nil {
		p.t.Fatalf("read %s: %v", r.URL, err)
	}
	return result.Body
}

// JSON decodes the content.
func (r *PageResponse) JSON(target any) {
	r.page.t.Helper()
	if data := r.Body(); json.Unmarshal(data, target) != nil {
		r.page.t.Fatalf("%s: unexpected content %q", r.URL, data)
	}
}

// Requests returns the requests so far, oldest first.
func (p *Page) Requests() []*PageRequest { return snapshot(p, &p.requests) }

// Responses returns the responses so far, oldest first.
func (p *Page) Responses() []*PageResponse { return snapshot(p, &p.responses) }

// Errors returns the uncaught script errors so far.
func (p *Page) Errors() []string { return snapshot(p, &p.errors) }

// Console returns the console entries so far.
func (p *Page) Console() []ConsoleMessage { return snapshot(p, &p.console) }

// Dialogs returns the native dialogs so far.
func (p *Page) Dialogs() []Dialog { return snapshot(p, &p.dialogs) }

func snapshot[T any](p *Page, list *[]T) []T {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return slices.Clone(*list)
}

// ExpectResponse runs an action and returns the first response after its start
// that matches.
func (p *Page) ExpectResponse(match func(*PageResponse) bool, action func()) *PageResponse {
	p.t.Helper()
	seen := len(p.Responses())
	action()
	var found *PageResponse
	p.poll(actionTimeout, "wait for a response", func() string {
		later := p.Responses()[seen:]
		if index := slices.IndexFunc(later, match); index >= 0 {
			found = later[index]
			return ""
		}
		return fmt.Sprintf("none of %d responses matches", len(later))
	})
	return found
}

// Download is a finished download.
type Download struct {
	URL, SuggestedFilename string
	Data                   []byte
}

// ExpectDownload runs an action and returns the download that it starts.
func (p *Page) ExpectDownload(action func()) *Download {
	p.t.Helper()
	b := p.context.browser
	b.mutex.Lock()
	seen := len(b.downloads)
	b.mutex.Unlock()
	action()
	var finished download
	p.poll(actionTimeout, "wait for a download", func() string {
		b.mutex.Lock()
		defer b.mutex.Unlock()
		if len(b.downloads) == seen {
			return "none started"
		}
		finished = *b.downloads[seen]
		if finished.state == "" || finished.state == browser.DownloadProgressStateInProgress {
			return finished.name + " is not complete"
		}
		return ""
	})
	if finished.state != browser.DownloadProgressStateCompleted {
		p.t.Fatalf("the download of %s was %s", finished.url, finished.state)
	}
	data, err := os.ReadFile(filepath.Join(p.context.downloads, finished.id))
	if err != nil {
		p.t.Fatal(err)
	}
	return &Download{URL: finished.url, SuggestedFilename: finished.name, Data: data}
}

// record follows the events of the tab. It must not wait for the browser.
func (p *Page) record(event any) {
	thumb.DismissDialog(p.ctx, event)
	if paused, ok := event.(*fetch.EventRequestPaused); ok {
		go p.answer(paused)
		return
	}
	p.mutex.Lock()
	defer p.mutex.Unlock()
	switch event := event.(type) {
	case *network.EventRequestWillBeSent:
		if event.RedirectResponse != nil {
			p.addResponse(event.RequestID, event.RedirectResponse)
			p.endRequest(event.RequestID)
		}
		request := newRequest(event.Request)
		request.id = event.RequestID
		p.requests = append(p.requests, request)
		p.active[event.RequestID] = request
	case *network.EventResponseReceived:
		p.addResponse(event.RequestID, event.Response)
	case *network.EventLoadingFinished:
		p.endRequest(event.RequestID)
	case *network.EventLoadingFailed:
		p.endRequest(event.RequestID)
	case *runtime.EventExceptionThrown:
		message := event.ExceptionDetails.Text
		if exception := event.ExceptionDetails.Exception; exception != nil && exception.Description != "" {
			message = exception.Description
		}
		p.errors = append(p.errors, message)
	case *runtime.EventConsoleAPICalled:
		parts := []string{}
		for _, argument := range event.Args {
			parts = append(parts, consoleText(argument))
		}
		p.console = append(p.console, ConsoleMessage{string(event.Type), strings.Join(parts, " ")})
	case *cdplog.EventEntryAdded:
		p.console = append(p.console, ConsoleMessage{string(event.Entry.Level), event.Entry.Text})
	case *page.EventJavascriptDialogOpening:
		p.dialogs = append(p.dialogs, Dialog{string(event.Type), event.Message})
	case *input.EventDragIntercepted:
		select {
		case p.dragged <- event.Data:
		default:
		}
	}
}

func newRequest(sent *network.Request) *PageRequest {
	request := &PageRequest{Method: sent.Method, URL: sent.URL}
	for _, entry := range sent.PostDataEntries {
		request.Body = append(request.Body, entry.Bytes...)
	}
	return request
}

func (p *Page) addResponse(id network.RequestID, response *network.Response) {
	if request := p.active[id]; request != nil {
		p.responses = append(p.responses, &PageResponse{
			Request: request, URL: response.URL, Status: int(response.Status), Header: response.Headers, page: p,
		})
	}
}

func (p *Page) endRequest(id network.RequestID) {
	if request := p.active[id]; request != nil {
		request.ended = true
		delete(p.active, id)
	}
}

func consoleText(value *runtime.RemoteObject) string {
	var text string
	if json.Unmarshal(value.Value, &text) == nil {
		return text
	}
	if value.Description != "" {
		return value.Description
	}
	return string(value.Value)
}

// --- request interception ------------------------------------------------------------

type pageRoute struct {
	pattern string
	match   *regexp.Regexp
	handler func(*Route)
}

// Route is a request that waits for an answer.
type Route struct {
	Request *PageRequest

	page     *Page
	id       fetch.RequestID
	answered bool
}

// Route passes every request whose address matches the pattern to a handler
// before it is sent. In a pattern, ** stands for any text and * for any text
// without a slash. The latest matching route wins. The handler runs on a
// goroutine of its own, so it may wait, but it must not use the page. A request
// that it does not answer is sent when it returns.
func (p *Page) Route(pattern string, handler func(*Route)) {
	p.t.Helper()
	expression := regexp.QuoteMeta(pattern)
	expression = strings.ReplaceAll(expression, `\*\*`, `.*`)
	expression = strings.ReplaceAll(expression, `\*`, `[^/]*`)
	p.mutex.Lock()
	p.routes = append(p.routes, &pageRoute{pattern, regexp.MustCompile(`^` + expression + `$`), handler})
	p.mutex.Unlock()
	p.do("intercept requests", command(fetch.Enable, fetch.EnableParams{}))
}

// Delay holds every request whose address matches the pattern for a while.
func (p *Page) Delay(pattern string, duration time.Duration) {
	p.t.Helper()
	p.Route(pattern, func(*Route) { time.Sleep(duration) })
}

// Unroute removes the routes with the pattern.
func (p *Page) Unroute(pattern string) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.routes = slices.DeleteFunc(p.routes, func(r *pageRoute) bool { return r.pattern == pattern })
}

func (p *Page) answer(paused *fetch.EventRequestPaused) {
	route := &Route{Request: newRequest(paused.Request), page: p, id: paused.RequestID}
	var handler func(*Route)
	p.mutex.Lock()
	for _, candidate := range p.routes {
		if candidate.match.MatchString(route.Request.URL) {
			handler = candidate.handler
		}
	}
	p.mutex.Unlock()
	if handler != nil {
		handler(route)
	}
	route.Continue()
}

// The answers ignore errors: the page may have given up on the request.

// Fulfill answers the request without sending it.
func (r *Route) Fulfill(status int, contentType, body string) {
	if r.answer() {
		chromedp.Call(r.page.ctx, fetch.FulfillRequest, fetch.FulfillRequestParams{
			RequestID: r.id, ResponseCode: int64(status), Body: []byte(body),
			ResponseHeaders: []*fetch.HeaderEntry{{Name: "Content-Type", Value: contentType}},
		})
	}
}

// Continue sends the request unchanged.
func (r *Route) Continue() {
	if r.answer() {
		chromedp.Call(r.page.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: r.id})
	}
}

// Abort fails the request as if the network were down.
func (r *Route) Abort() {
	if r.answer() {
		chromedp.Call(r.page.ctx, fetch.FailRequest, fetch.FailRequestParams{
			RequestID: r.id, ErrorReason: network.ErrorReasonFailed,
		})
	}
}

func (r *Route) answer() bool {
	first := !r.answered
	r.answered = true
	return first
}

// --- keyboard and pictures -------------------------------------------------------------

// Modifier is a key that is held during a click or a key press.
type Modifier = chromedp.Modifier

const (
	Alt     = chromedp.ModifierAlt
	Control = chromedp.ModifierCtrl
	Meta    = chromedp.ModifierMeta
	Shift   = chromedp.ModifierShift
)

var namedKeys = map[string]string{
	"ArrowDown": kb.ArrowDown, "ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight, "ArrowUp": kb.ArrowUp,
	"Backspace": kb.Backspace, "Delete": kb.Delete, "End": kb.End, "Enter": kb.Enter, "Escape": kb.Escape,
	"Home": kb.Home, "PageDown": kb.PageDown, "PageUp": kb.PageUp, "Space": " ", "Tab": kb.Tab,
}

// Press presses a key in the focused element: a character, or a name such as
// "Enter", "Escape" or "ArrowDown".
func (p *Page) Press(key string, modifiers ...Modifier) {
	p.t.Helper()
	text, ok := namedKeys[key]
	if !ok {
		if len([]rune(key)) != 1 {
			p.t.Fatalf("unknown key %q", key)
		}
		text = key
	}
	p.do("press "+key, chromedp.KeyEvent(text, chromedp.KeyModifiers(modifiers...)))
}

// Screenshot returns a PNG of the whole page. Animations are taken at their
// end, and endless ones at their start.
func (p *Page) Screenshot() []byte {
	p.t.Helper()
	p.Evaluate(`() => {
		const paused = [];
		for (const animation of document.getAnimations()) {
			if (animation.effect?.getComputedTiming().endTime === Infinity) {
				if (animation.playState !== 'running') continue;
				paused.push([animation, animation.currentTime]);
				animation.pause();
				animation.currentTime = 0;
			} else {
				animation.finish();
			}
		}
		const style = document.createElement('style');
		style.textContent = 'input, textarea, [contenteditable] { caret-color: transparent !important; }';
		document.documentElement.append(style);
		window.__endScreenshot = () => {
			delete window.__endScreenshot;
			style.remove();
			for (const [animation, time] of paused) {
				animation.currentTime = time;
				animation.play();
			}
		};
	}`, nil)
	defer p.Evaluate("window.__endScreenshot()", nil)
	ctx, cancel := context.WithTimeout(p.ctx, actionTimeout)
	defer cancel()
	image, err := chromedp.Run(ctx, chromedp.FullScreenshot(100))
	if err != nil {
		p.t.Fatalf("take a screenshot: %v", err)
	}
	return image
}

// Capture saves a screenshot as name.png in the folder that
// MIRAGEGLASS_TEST_SCREENSHOTS names. Without the variable it does nothing.
func (p *Page) Capture(name string) {
	p.t.Helper()
	folder := os.Getenv("MIRAGEGLASS_TEST_SCREENSHOTS")
	if folder == "" {
		return
	}
	if err := os.MkdirAll(folder, 0o777); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, name+".png"), p.Screenshot(), 0o666); err != nil {
		p.t.Fatal(err)
	}
}

// --- elements ------------------------------------------------------------------------------

// Locator describes how to find elements. Each use searches again. An action
// waits until exactly one element matches and is ready for it.
type Locator struct {
	page    *Page
	steps   []locatorStep
	timeout time.Duration
}

type locatorStep struct {
	CSS   string `json:"css,omitempty"`
	Text  string `json:"text,omitempty"`
	Index *int   `json:"index,omitempty"`
	Frame bool   `json:"frame,omitempty"`
}

// Locator finds elements by a CSS selector.
func (p *Page) Locator(css string) *Locator {
	return (&Locator{page: p, timeout: expectTimeout}).Locator(css)
}

// Frame returns the document in the frame that the selector finds.
func (p *Page) Frame(css string) *Locator { return p.Locator(css).with(locatorStep{Frame: true}) }

func (l *Locator) with(step locatorStep) *Locator {
	return &Locator{l.page, append(slices.Clone(l.steps), step), l.timeout}
}

// Locator finds elements inside the elements of l.
func (l *Locator) Locator(css string) *Locator { return l.with(locatorStep{CSS: css}) }

// HasText keeps the elements that contain the text, ignoring case.
func (l *Locator) HasText(text string) *Locator { return l.with(locatorStep{Text: text}) }

// Nth keeps one element, counted from zero, or from the end when negative.
func (l *Locator) Nth(index int) *Locator { return l.with(locatorStep{Index: &index}) }

// First keeps the first element.
func (l *Locator) First() *Locator { return l.Nth(0) }

// Within changes how long the Expect methods wait.
func (l *Locator) Within(timeout time.Duration) *Locator { return &Locator{l.page, l.steps, timeout} }

func (l *Locator) String() string {
	var text strings.Builder
	for _, step := range l.steps {
		switch {
		case step.CSS != "":
			text.WriteString(" " + step.CSS)
		case step.Text != "":
			fmt.Fprintf(&text, " (with %q)", step.Text)
		case step.Index != nil:
			fmt.Fprintf(&text, " [%d]", *step.Index)
		default:
			text.WriteString(" >")
		}
	}
	return strings.TrimSpace(text.String())
}

// elementScript defines what the scripts of a Locator share. A box is in the
// coordinates of the page, also for elements in frames.
const elementScript = `
const elementText = node => {
	if (node.nodeType === 3) return node.nodeValue;
	if (/^(SCRIPT|NOSCRIPT|STYLE)$/.test(node.nodeName)) return '';
	if (node.nodeName === 'INPUT' && /^(button|reset|submit)$/.test(node.type)) return node.value;
	return Array.from(node.childNodes, elementText).join('');
};
const clean = text => text.replace(/[\u200b\u00ad]/g, '').replace(/\s+/g, ' ').trim();
const resolve = steps => {
	let found = [document];
	for (const step of steps) {
		if (step.css !== undefined) {
			const inside = new Set(found.flatMap(root => Array.from(root.querySelectorAll(step.css))));
			found = [...inside].sort((a, b) => a.compareDocumentPosition(b) & 4 ? -1 : 1);
		} else if (step.text !== undefined) {
			const text = clean(step.text).toLowerCase();
			found = found.filter(element => clean(elementText(element)).toLowerCase().includes(text));
		} else if (step.index !== undefined) {
			const element = found.at(step.index);
			found = element ? [element] : [];
		} else {
			found = found.map(frame => frame.contentDocument).filter(Boolean);
		}
	}
	return found;
};
const isVisible = element => {
	const rect = element.getBoundingClientRect();
	const style = element.ownerDocument.defaultView.getComputedStyle(element);
	return rect.width > 0 && rect.height > 0 && style.visibility === 'visible';
};
const isEnabled = element => !element.matches(':disabled') && !element.closest('[aria-disabled="true"]');
const frameOffset = element => {
	let x = 0, y = 0;
	for (let frame = element.ownerDocument.defaultView.frameElement; frame;
			frame = frame.ownerDocument.defaultView.frameElement) {
		const rect = frame.getBoundingClientRect();
		x += rect.x + frame.clientLeft;
		y += rect.y + frame.clientTop;
	}
	return {x, y};
};
const box = element => {
	const rect = element.getBoundingClientRect(), offset = frameOffset(element);
	return {x: rect.x + offset.x, y: rect.y + offset.y, width: rect.width, height: rect.height};
};
const nextFrame = () => new Promise(resolve => {
	requestAnimationFrame(resolve);
	setTimeout(resolve, 100);
});
// one returns the only match when it is ready to be used.
const one = (steps, needs) => {
	const found = resolve(steps);
	if (found.length !== 1) return {problem: found.length + ' elements match'};
	const element = found[0];
	if (needs && !isVisible(element)) return {problem: 'the element is not visible'};
	if (needs && !isEnabled(element)) return {problem: 'the element is disabled'};
	return {element};
};
`

// script calls a function that can use elementScript.
func (l *Locator) script(function string, result any, arguments ...any) error {
	return l.page.call("(...args) => {"+elementScript+"return ("+strings.TrimRight(function, "; \t\r\n")+")(...args); }",
		result, append([]any{l.steps}, arguments...)...)
}

// act repeats a script until it reports no problem.
func (l *Locator) act(what, function string, result any, arguments ...any) {
	l.page.t.Helper()
	l.page.poll(actionTimeout, what+" "+l.String(), func() string {
		var data json.RawMessage
		if err := l.script(function, &data, arguments...); err != nil {
			return err.Error()
		}
		var outcome struct{ Problem string }
		if err := json.Unmarshal(data, &outcome); err != nil {
			return err.Error()
		}
		if outcome.Problem == "" && result != nil {
			if err := json.Unmarshal(data, result); err != nil {
				return err.Error()
			}
		}
		return outcome.Problem
	})
}

// Point is a position in CSS pixels.
type Point struct{ X, Y float64 }

// Box is a rectangle in CSS pixels, relative to the visible area of the page.
type Box struct{ X, Y, Width, Height float64 }

// aim scrolls the element into view and returns where to point at it: at the
// offset from its corner, or at its middle. It waits until the element stands
// still and nothing covers it.
func (l *Locator) aim(what string, offset *Point) Point {
	l.page.t.Helper()
	var point Point
	l.act(what, `async (steps, offset) => {
		const {element, problem} = one(steps, true);
		if (problem) return {problem};
		element.scrollIntoViewIfNeeded();
		const before = box(element);
		await nextFrame();
		await nextFrame();
		const after = box(element);
		if (['x', 'y', 'width', 'height'].some(key => before[key] !== after[key])) {
			return {problem: 'the element is moving'};
		}
		const view = element.ownerDocument.defaultView;
		let x, y;
		if (offset) {
			const rect = element.getBoundingClientRect();
			x = rect.x + element.clientLeft + offset.X;
			y = rect.y + element.clientTop + offset.Y;
		} else {
			const rect = Array.from(element.getClientRects()).find(rect => rect.width > 0 && rect.height > 0);
			x = (Math.max(rect.left, 0) + Math.min(rect.right, view.innerWidth)) / 2;
			y = (Math.max(rect.top, 0) + Math.min(rect.bottom, view.innerHeight)) / 2;
		}
		const hit = element.ownerDocument.elementFromPoint(x, y);
		if (!hit) return {problem: 'the element is outside of the visible area'};
		if (!element.contains(hit)) return {problem: 'covered by ' + hit.cloneNode().outerHTML};
		const frame = frameOffset(element);
		return {X: x + frame.x, Y: y + frame.y};
	}`, &point, offset)
	return point
}

func mouse(kind input.DispatchMouseEventType, at Point, options ...chromedp.MouseOption) chromedp.Action[chromedp.Void] {
	return chromedp.MouseEvent(kind, at.X, at.Y, options...)
}

// Click clicks the middle of the element.
func (l *Locator) Click(modifiers ...Modifier) {
	l.page.t.Helper()
	l.click(nil, modifiers)
}

// ClickAt clicks at a distance from the top left corner of the element.
func (l *Locator) ClickAt(x, y float64, modifiers ...Modifier) {
	l.page.t.Helper()
	l.click(&Point{x, y}, modifiers)
}

func (l *Locator) click(offset *Point, modifiers []Modifier) {
	l.page.t.Helper()
	at := l.aim("click", offset)
	l.page.do("click "+l.String(),
		mouse(chromedp.MouseMoved, at, chromedp.ButtonNone, chromedp.ButtonModifiers(modifiers...)),
		chromedp.MouseClickXY(at.X, at.Y, chromedp.ButtonModifiers(modifiers...)))
}

// Hover moves the mouse over the element.
func (l *Locator) Hover() {
	l.page.t.Helper()
	l.page.do("hover over "+l.String(), mouse(chromedp.MouseMoved, l.aim("hover over", nil), chromedp.ButtonNone))
}

// Focus gives the element the keyboard focus.
func (l *Locator) Focus() {
	l.page.t.Helper()
	l.act("focus", `steps => {
		const {element, problem} = one(steps);
		if (problem) return {problem};
		element.focus();
		return {};
	}`, nil)
}

// Press focuses the element and presses a key. See Page.Press.
func (l *Locator) Press(key string, modifiers ...Modifier) {
	l.page.t.Helper()
	l.Focus()
	l.page.Press(key, modifiers...)
}

// Fill replaces the text of an input, a text area or an editable element.
func (l *Locator) Fill(text string) {
	l.page.t.Helper()
	var outcome struct{ Done bool }
	l.act("fill", `(steps, text) => {
		const {element, problem} = one(steps, true);
		if (problem) return {problem};
		if (element.readOnly) return {problem: 'the element is read-only'};
		if (element.nodeName === 'INPUT' && !/^(email|number|password|search|tel|text|url)$/.test(element.type)) {
			element.focus();
			element.value = text;
			element.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
			element.dispatchEvent(new Event('change', {bubbles: true}));
			return {Done: true};
		}
		if (element.nodeName === 'INPUT' || element.nodeName === 'TEXTAREA') {
			element.focus();
			element.select();
		} else if (element.isContentEditable) {
			element.focus();
			element.ownerDocument.getSelection().selectAllChildren(element);
		} else {
			return {problem: 'the element takes no text'};
		}
		return {};
	}`, &outcome, text)
	switch {
	case outcome.Done:
	case text == "":
		l.page.Press("Delete")
	default:
		l.page.do("fill "+l.String(), command(input.InsertText, input.InsertTextParams{Text: text}))
	}
}

// SelectOption chooses the option of a select element by its value.
func (l *Locator) SelectOption(value string) {
	l.page.t.Helper()
	l.act("select "+value+" in", `(steps, value) => {
		const {element, problem} = one(steps, true);
		if (problem) return {problem};
		const option = Array.from(element.options || []).find(option => option.value === value);
		if (!option || option.disabled) return {problem: 'there is no such option'};
		option.selected = true;
		element.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
		element.dispatchEvent(new Event('change', {bubbles: true}));
		return {};
	}`, nil, value)
}

// Check turns a check box or a radio button on.
func (l *Locator) Check() {
	l.page.t.Helper()
	l.setChecked(true)
}

// Uncheck turns a check box off.
func (l *Locator) Uncheck() {
	l.page.t.Helper()
	l.setChecked(false)
}

func (l *Locator) setChecked(want bool) {
	l.page.t.Helper()
	if l.state().Checked != want {
		l.Click()
	}
	l.ExpectChecked(want)
}

// InputFile is a file for SetInputFiles.
type InputFile struct {
	Name, MIMEType string
	Data           []byte
}

// SetInputFiles chooses files in a file input. The element may be hidden.
func (l *Locator) SetInputFiles(files ...InputFile) {
	l.page.t.Helper()
	list := [][3]string{}
	for _, file := range files {
		list = append(list, [3]string{file.Name, file.MIMEType, base64.StdEncoding.EncodeToString(file.Data)})
	}
	l.act("choose files in", `(steps, files) => {
		const {element, problem} = one(steps);
		if (problem) return {problem};
		if (element.type !== 'file') return {problem: 'not a file input'};
		const chosen = new DataTransfer();
		for (const [name, type, data] of files) {
			chosen.items.add(new File([Uint8Array.from(atob(data), c => c.charCodeAt(0))], name, {type}));
		}
		element.files = chosen.files;
		element.dispatchEvent(new Event('input', {bubbles: true, composed: true}));
		element.dispatchEvent(new Event('change', {bubbles: true}));
		return {};
	}`, nil, list)
}

// DragTo drags the element to the middle of another one, or of itself. Like a
// user, it drags what is at the middle of the element, which may be a child.
func (l *Locator) DragTo(target *Locator) {
	l.page.t.Helper()
	l.drag(target, nil)
}

// DragToAt drags the element to a distance from the top left corner of another
// one.
func (l *Locator) DragToAt(target *Locator, x, y float64) {
	l.page.t.Helper()
	l.drag(target, &Point{x, y})
}

func (l *Locator) drag(target *Locator, offset *Point) {
	p := l.page
	p.t.Helper()
	what := "drag " + l.String() + " to " + target.String()
	from := l.aim("drag", nil)

	// A headless browser does not finish a native drag with mouse events. So it
	// hands the data over when the drag starts, and gets drag events instead.
	dragged := make(chan *input.DragData, 1)
	p.mutex.Lock()
	p.dragged = dragged
	p.mutex.Unlock()
	p.do(what, command(input.SetInterceptDrags, input.SetInterceptDragsParams{Enabled: true}))
	defer func() {
		p.do(what, command(input.SetInterceptDrags, input.SetInterceptDragsParams{}))
	}()

	held := func(params *input.DispatchMouseEventParams) { params.Button, params.Buttons = input.MouseButtonLeft, 1 }
	p.do(what, mouse(chromedp.MouseMoved, from, chromedp.ButtonNone),
		mouse(chromedp.MousePressed, from, chromedp.ClickCount(1), held))
	// What the mouse pressed decides whether the browser starts a native drag.
	var native bool
	if err := p.call(`at => {
		let x = at.X, y = at.Y, hit = document.elementFromPoint(x, y);
		while (hit?.contentDocument) {
			const rect = hit.getBoundingClientRect();
			x -= rect.x + hit.clientLeft;
			y -= rect.y + hit.clientTop;
			hit = hit.contentDocument.elementFromPoint(x, y);
		}
		while (hit && !hit.draggable) hit = hit.parentElement;
		return !!hit;
	}`, &native, from); err != nil {
		p.t.Fatalf("%s: %v", what, err)
	}
	// Looking for the target now may scroll it into view.
	to := target.aim("drag to", offset)

	// The first moves only pass the distance that starts a drag.
	var data *input.DragData
	at := from
	for range 3 {
		at.X += 12
		p.do(what, mouse(chromedp.MouseMoved, at, held))
		if !native {
			break
		}
		select {
		case data = <-dragged:
		case <-time.After(time.Second):
		}
		if data != nil {
			break
		}
	}
	if data != nil {
		send := func(kind input.DispatchDragEventType, at Point) chromedp.Action[chromedp.Void] {
			return command(input.DispatchDragEvent, input.DispatchDragEventParams{Type: kind, X: at.X, Y: at.Y, Data: data})
		}
		p.do(what,
			send(input.DispatchDragEventTypeDragEnter, at),
			send(input.DispatchDragEventTypeDragOver, to),
			send(input.DispatchDragEventTypeDragOver, to),
			send(input.DispatchDragEventTypeDrop, to))
	} else {
		const moves = 5
		for i := 1.0; i <= moves; i++ {
			p.do(what, mouse(chromedp.MouseMoved,
				Point{at.X + (to.X-at.X)*i/moves, at.Y + (to.Y-at.Y)*i/moves}, held))
		}
		// The page would get no drop, and a test could pass without one.
		select {
		case <-dragged:
			p.t.Fatalf("%s: the browser started a native drag that was not expected", what)
		default:
		}
	}
	p.do(what, mouse(chromedp.MouseReleased, to, chromedp.ButtonLeft, chromedp.ClickCount(1)))
}

// --- reading elements --------------------------------------------------------------------------

// State is what an element looks like at one moment. Only Count is set unless
// exactly one element matches.
type State struct {
	Count                              int
	Visible, Enabled, Checked, Focused bool
	// Empty means that an input has no value, and anything else no text.
	Empty bool
	// Text has its white space collapsed.
	Text       string
	Value      string
	Attributes map[string]string
}

func (l *Locator) read() (State, error) {
	var state State
	err := l.script(`steps => {
		const found = resolve(steps);
		if (found.length !== 1) return {Count: found.length};
		const element = found[0], text = clean(elementText(element));
		const input = /^(INPUT|TEXTAREA)$/.test(element.nodeName);
		return {
			Count: 1,
			Visible: isVisible(element),
			Enabled: isEnabled(element),
			Checked: 'checked' in element ? element.checked : element.getAttribute('aria-checked') === 'true',
			Focused: element.ownerDocument.activeElement === element && element.ownerDocument.hasFocus(),
			Empty: input ? !element.value : !text,
			Text: text,
			Value: 'value' in element ? String(element.value) : '',
			Attributes: Object.fromEntries(Array.from(element.attributes, a => [a.name, a.value])),
		};
	}`, &state)
	return state, err
}

// state waits until exactly one element matches.
func (l *Locator) state() State {
	l.page.t.Helper()
	var state State
	l.page.poll(actionTimeout, "read "+l.String(), func() string {
		var err error
		if state, err = l.read(); err != nil {
			return err.Error()
		}
		if state.Count != 1 {
			return fmt.Sprintf("%d elements match", state.Count)
		}
		return ""
	})
	return state
}

// Count returns how many elements match now.
func (l *Locator) Count() int {
	l.page.t.Helper()
	state, err := l.read()
	if err != nil {
		l.page.t.Fatalf("count %s: %v", l, err)
	}
	return state.Count
}

// IsVisible reports whether the element is visible now.
func (l *Locator) IsVisible() bool {
	l.page.t.Helper()
	state, err := l.read()
	if err != nil {
		l.page.t.Fatalf("read %s: %v", l, err)
	}
	if state.Count > 1 {
		l.page.t.Fatalf("%s: %d elements match", l, state.Count)
	}
	return state.Visible
}

// Attribute returns an attribute and whether the element has it.
func (l *Locator) Attribute(name string) (string, bool) {
	l.page.t.Helper()
	value, ok := l.state().Attributes[name]
	return value, ok
}

// Text returns the text of the element with its white space collapsed.
func (l *Locator) Text() string {
	l.page.t.Helper()
	return l.state().Text
}

// InputValue returns the value of an input, a text area or a select element.
func (l *Locator) InputValue() string {
	l.page.t.Helper()
	return l.state().Value
}

// BoundingBox returns the position and the size of the element.
func (l *Locator) BoundingBox() Box {
	l.page.t.Helper()
	var result Box
	l.act("measure", `steps => {
		const {element, problem} = one(steps);
		if (problem) return {problem};
		const {x, y, width, height} = box(element);
		return {X: x, Y: y, Width: width, Height: height};
	}`, &result)
	return result
}

// Evaluate calls a JavaScript function with the element, followed by the
// arguments, and decodes what it returns into result, which may be nil.
func (l *Locator) Evaluate(function string, result any, arguments ...any) {
	l.page.t.Helper()
	l.state()
	l.evaluate("resolve(steps)[0]", function, result, arguments)
}

// EvaluateAll is like Evaluate, but passes an array of all matching elements.
func (l *Locator) EvaluateAll(function string, result any, arguments ...any) {
	l.page.t.Helper()
	l.evaluate("resolve(steps)", function, result, arguments)
}

func (l *Locator) evaluate(subject, function string, result any, arguments []any) {
	l.page.t.Helper()
	function = strings.TrimRight(function, "; \t\r\n")
	if err := l.script("(steps, ...rest) => ("+function+")("+subject+", ...rest)", result, arguments...); err != nil {
		l.page.t.Fatalf("evaluate %s on %s: %v", function, l, err)
	}
}

// --- expectations ----------------------------------------------------------------------------------

// Expect waits until the state of the elements satisfies the check, or ends the
// test. The other Expect methods are the common cases.
func (l *Locator) Expect(what string, check func(State) bool) {
	l.page.t.Helper()
	l.page.poll(l.timeout, "expect "+l.String()+" "+what, func() string {
		state, err := l.read()
		if err != nil {
			return err.Error()
		}
		if check(state) {
			return ""
		}
		return fmt.Sprintf("it is %+v", state)
	})
}

func (l *Locator) expectOne(what string, check func(State) bool) {
	l.page.t.Helper()
	l.Expect(what, func(state State) bool { return state.Count == 1 && check(state) })
}

// ExpectCount waits until the number of matching elements is n.
func (l *Locator) ExpectCount(n int) {
	l.page.t.Helper()
	l.Expect(fmt.Sprintf("to match %d elements", n), func(state State) bool { return state.Count == n })
}

// ExpectVisible waits until the element is visible.
func (l *Locator) ExpectVisible() {
	l.page.t.Helper()
	l.expectOne("to be visible", func(state State) bool { return state.Visible })
}

// ExpectHidden waits until the element is invisible or gone.
func (l *Locator) ExpectHidden() {
	l.page.t.Helper()
	l.Expect("to be hidden", func(state State) bool { return state.Count == 0 || state.Count == 1 && !state.Visible })
}

// ExpectEnabled waits until the element can be used.
func (l *Locator) ExpectEnabled() {
	l.page.t.Helper()
	l.expectOne("to be enabled", func(state State) bool { return state.Enabled })
}

// ExpectDisabled waits until the element cannot be used.
func (l *Locator) ExpectDisabled() {
	l.page.t.Helper()
	l.expectOne("to be disabled", func(state State) bool { return !state.Enabled })
}

// ExpectFocused waits until the element has the keyboard focus.
func (l *Locator) ExpectFocused() {
	l.page.t.Helper()
	l.expectOne("to be focused", func(state State) bool { return state.Focused })
}

// ExpectChecked waits until a check box is on or off.
func (l *Locator) ExpectChecked(want bool) {
	l.page.t.Helper()
	l.expectOne(fmt.Sprintf("to be checked: %v", want), func(state State) bool { return state.Checked == want })
}

// ExpectNotEmpty waits until the element has text, or an input a value.
func (l *Locator) ExpectNotEmpty() {
	l.page.t.Helper()
	l.expectOne("not to be empty", func(state State) bool { return !state.Empty })
}

// ExpectText waits until the whole text of the element is the given one. White
// space is collapsed on both sides.
func (l *Locator) ExpectText(want string) {
	l.page.t.Helper()
	want = strings.Join(strings.Fields(want), " ")
	l.expectOne(fmt.Sprintf("to have the text %q", want), func(state State) bool { return state.Text == want })
}

// ExpectTextContains waits until the text of the element contains the part.
func (l *Locator) ExpectTextContains(part string) {
	l.page.t.Helper()
	part = strings.Join(strings.Fields(part), " ")
	l.expectOne(fmt.Sprintf("to contain %q", part), func(state State) bool { return strings.Contains(state.Text, part) })
}

// ExpectValue waits until an input has the value.
func (l *Locator) ExpectValue(want string) {
	l.page.t.Helper()
	l.expectOne(fmt.Sprintf("to have the value %q", want), func(state State) bool { return state.Value == want })
}

// ExpectAttribute waits until an attribute has exactly the value.
func (l *Locator) ExpectAttribute(name, want string) {
	l.page.t.Helper()
	l.expectOne(fmt.Sprintf("to have %s=%q", name, want), func(state State) bool {
		value, ok := state.Attributes[name]
		return ok && value == want
	})
}

// ExpectAttributeMatches waits until a regular expression matches somewhere in
// an attribute.
func (l *Locator) ExpectAttributeMatches(name, expression string) {
	l.page.t.Helper()
	pattern := regexp.MustCompile(expression)
	l.expectOne(fmt.Sprintf("to have %s matching %q", name, expression), func(state State) bool {
		value, ok := state.Attributes[name]
		return ok && pattern.MatchString(value)
	})
}

// ExpectClass waits until the class attribute has exactly the value.
func (l *Locator) ExpectClass(want string) {
	l.page.t.Helper()
	l.expectOne(fmt.Sprintf("to have the class %q", want), func(state State) bool { return state.Attributes["class"] == want })
}

// ExpectNotClass waits until the class attribute has any other value.
func (l *Locator) ExpectNotClass(unwanted string) {
	l.page.t.Helper()
	l.expectOne(fmt.Sprintf("not to have the class %q", unwanted), func(state State) bool { return state.Attributes["class"] != unwanted })
}
