package httpapi_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"mirageglass/internal/httpapi"
	"mirageglass/internal/store"
	"mirageglass/internal/testkit"
)

func reply(text string) httpapi.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		_, err := io.WriteString(w, text)
		return err
	}
}

// probe adds a protected route and routes at addresses the cache policy covers.
func probe(server *httpapi.Server) {
	server.Handle("POST", "/probe/write", server.Managed(reply("written")))
	server.Handle("GET", "/api/v1/probe", reply("{}"))
	server.Handle("GET", "/v/{deck_id}/v{version_no}/{asset_path:path}",
		func(w http.ResponseWriter, r *http.Request) error {
			if r.PathValue("version_no") == "99" {
				return &store.NotFoundError{Entity: "version"}
			}
			return reply(r.PathValue("deck_id")+"|"+r.PathValue("version_no")+"|"+r.PathValue("asset_path"))(w, r)
		})
	server.Handle("GET", "/v/{deck_id}/{asset_path:path}", reply("active"))
	server.Handle("GET", "/probe/error", func(http.ResponseWriter, *http.Request) error {
		return errors.New("secret cause")
	})
	server.Handle("GET", "/probe/panic", func(http.ResponseWriter, *http.Request) error { panic("secret cause") })
	server.Handle("GET", "/probe/conflict", func(http.ResponseWriter, *http.Request) error {
		return &store.ConflictError{Code: "group_cycle", Message: "No."}
	})
}

func expectStatus(t *testing.T, response *testkit.Response, want int) {
	t.Helper()
	if response.Status != want {
		t.Fatalf("status %d, want %d: %s", response.Status, want, response.Body)
	}
}

func expectBody(t *testing.T, response *testkit.Response, status int, want string) {
	t.Helper()
	expectStatus(t, response, status)
	if string(response.Body) != want {
		t.Fatalf("body %s, want %s", response.Body, want)
	}
}

func TestHealthz(t *testing.T) {
	app := testkit.Start(t, testkit.Options{})
	response := app.Get(t, "/healthz")
	expectBody(t, response, 200, `{"ok":true}`)
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content type %q", got)
	}
}

func TestShellAndAPIAreNotCached(t *testing.T) {
	app := testkit.Start(t, testkit.Options{Routes: probe})
	expectNoStore := func(path string) *testkit.Response {
		t.Helper()
		response := app.Get(t, path)
		expectStatus(t, response, 200)
		if got := response.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q", path, got)
		}
		return response
	}
	shell := expectNoStore("/")
	if got := shell.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("shell content type %q", got)
	}
	assets := regexp.MustCompile(`(?:src|href)="(/static/[^"]+)"`).FindAllSubmatch(shell.Body, -1)
	if len(assets) == 0 {
		t.Fatal("the console references no static files")
	}
	for _, asset := range assets {
		path := string(asset[1])
		response := expectNoStore(path)
		want := "text/css; charset=utf-8"
		if strings.HasSuffix(path, ".js") {
			want = "text/javascript; charset=utf-8"
		}
		if got := response.Header.Get("Content-Type"); got != want || len(response.Body) == 0 {
			t.Errorf("%s: content type %q, %d bytes", path, got, len(response.Body))
		}
	}
	expectNoStore("/api/v1/probe")
	if missing := app.Get(t, "/api/v1/nothing"); missing.Status != 404 || missing.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("missing API path: %d, %q", missing.Status, missing.Header.Get("Cache-Control"))
	}
	if got := app.Get(t, "/healthz").Header.Get("Cache-Control"); got != "" {
		t.Errorf("/healthz: Cache-Control %q", got)
	}
}

func TestOnlySuccessfulVersionedViewerReadsAreImmutable(t *testing.T) {
	app := testkit.Start(t, testkit.Options{Routes: probe})
	const immutable = "public, max-age=31536000, immutable"
	for _, item := range []struct {
		method, path string
		status       int
		policy       string
	}{
		{"GET", "/v/deck/v1/", 200, immutable},
		{"GET", "/v/deck/v12/static/site.css", 200, immutable},
		{"GET", "/v/deck/v99/", 404, "no-store"},
		{"GET", "/v/deck/v01/", 200, "no-store"},
		{"GET", "/v/deck/", 200, "no-store"},
		{"HEAD", "/v/deck/v1/", 405, "no-store"},
	} {
		response := app.Do(t, item.method, item.path, nil, nil)
		if got := response.Header.Get("Cache-Control"); response.Status != item.status || got != item.policy {
			t.Errorf("%s %s: %d, %q", item.method, item.path, response.Status, got)
		}
	}
	expectBody(t, app.Get(t, "/v/deck/v3/a/%ED%99%94%20b.html"), 200, "deck|3|a/\ud654 b.html")
}

func TestStaticFiles(t *testing.T) {
	app := testkit.Start(t, testkit.Options{})
	expectBody(t, app.Get(t, "/static/missing.js"), 404, `{"detail":"Not Found"}`)
	expectStatus(t, app.Get(t, "/static/"), 404)
	expectStatus(t, app.Get(t, "/static/locales"), 404)
	expectStatus(t, app.Get(t, "/static/%2e%2e/server/config.py"), 404)
	expectStatus(t, app.Get(t, "/static/index.html"), 200)
	expectStatus(t, app.Do(t, "HEAD", "/static/app.css", nil, nil), 200)
	expectStatus(t, app.Do(t, "POST", "/static/app.css", nil, nil), 405)
}

func TestErrorResponses(t *testing.T) {
	app := testkit.Start(t, testkit.Options{Routes: probe})
	expectBody(t, app.Get(t, "/nothing"), 404, `{"detail":"Not Found"}`)
	wrongMethod := app.Do(t, "DELETE", "/healthz", nil, nil)
	expectBody(t, wrongMethod, 405, `{"detail":"Method Not Allowed"}`)
	if got := wrongMethod.Header.Get("Allow"); got != "GET" {
		t.Errorf("Allow %q", got)
	}
	slash := app.Get(t, "/healthz/?a=1")
	expectStatus(t, slash, 307)
	if got := slash.Header.Get("Location"); got != app.URL+"/healthz?a=1" {
		t.Errorf("Location %q", got)
	}
	expectBody(t, app.Get(t, "/probe/conflict"), 409, `{"detail":{"code":"group_cycle","message":"No."}}`)
	expectBody(t, app.Get(t, "/v/deck/v99/"), 404, `{"detail":{"code":"not_found","message":"version not found"}}`)
	expectBody(t, app.Get(t, "/probe/error"), 500, "Internal Server Error")
	expectBody(t, app.Get(t, "/probe/panic"), 500, "Internal Server Error")
}

const unauthorized = `{"detail":{"code":"unauthorized","message":"Write authorization is required."}}`

func TestConsoleSessionAuthMatrixExpiryAndRenewal(t *testing.T) {
	now := time.Now()
	app := testkit.Start(t, testkit.Options{Routes: probe, Now: func() time.Time { return now }})
	write := func(headers map[string]string) *testkit.Response {
		t.Helper()
		return app.Do(t, "POST", "/probe/write", headers, nil)
	}
	allowed := func(what string, headers map[string]string) {
		t.Helper()
		if response := write(headers); response.Status != 200 {
			t.Errorf("%s: %d %s", what, response.Status, response.Body)
		}
	}
	denied := func(what string, headers map[string]string) {
		t.Helper()
		if response := write(headers); response.Status != 401 || string(response.Body) != unauthorized {
			t.Errorf("%s: %d %s", what, response.Status, response.Body)
		}
	}
	same := map[string]string{"Origin": app.URL}

	denied("no credential", nil)
	denied("no session", same)
	allowed("operation token", testkit.Auth())
	denied("wrong token", map[string]string{"Authorization": "Bearer nope"})
	denied("token without its scheme", map[string]string{"Authorization": testkit.Token})

	shell := app.Get(t, "/")
	cookie := shell.Header.Get("Set-Cookie")
	for _, part := range []string{"mirageglass_console=", "HttpOnly", "SameSite=strict", "Max-Age=3600", "Path=/"} {
		if !strings.Contains(cookie, part) {
			t.Errorf("cookie %q lacks %q", cookie, part)
		}
	}
	if strings.Contains(cookie, "Secure") || strings.Contains(cookie, testkit.Token) ||
		strings.Contains(string(shell.Body), testkit.Token) {
		t.Error("unexpected cookie or shell content")
	}

	allowed("same origin", same)
	allowed("same referer", map[string]string{"Referer": app.URL + "/#library"})
	allowed("fetch metadata", map[string]string{"Sec-Fetch-Site": "same-origin"})
	denied("no metadata", nil)
	denied("other origin", map[string]string{"Origin": "https://evil.example"})
	denied("other referer", map[string]string{"Referer": "https://evil.example/" + app.URL})
	denied("cross-site metadata", map[string]string{"Sec-Fetch-Site": "cross-site"})
	denied("other origin with the right referer",
		map[string]string{"Origin": "https://evil.example", "Referer": app.URL + "/"})

	name, value, _ := strings.Cut(strings.SplitN(cookie, ";", 2)[0], "=")
	other := testkit.NewClient(t, app.URL)
	forged := other.Do(t, "POST", "/probe/write",
		map[string]string{"Origin": app.URL, "Cookie": name + "=" + value[:len(value)-2] + "AA"}, nil)
	expectStatus(t, forged, 401)

	if again := app.Get(t, "/").Header.Get("Set-Cookie"); again != "" {
		t.Errorf("a fresh session was renewed: %q", again)
	}
	now = now.Add(1801 * time.Second)
	if renewed := app.Get(t, "/").Header.Get("Set-Cookie"); renewed == "" || renewed == cookie {
		t.Errorf("an old session was not renewed: %q", renewed)
	}
	now = now.Add(3601 * time.Second)
	denied("expired session", same)
	allowed("operation token after the expiry", testkit.Auth())
}

func TestSessionsBehindALocalHTTPSProxy(t *testing.T) {
	app := testkit.Start(t, testkit.Options{Routes: probe})
	shell := app.Do(t, "GET", "/", map[string]string{"X-Forwarded-Proto": "https"}, nil)
	cookie := shell.Header.Get("Set-Cookie")
	if !strings.HasSuffix(cookie, "; Secure") {
		t.Fatalf("cookie %q", cookie)
	}
	// The jar withholds a Secure cookie on http, so pass it on by hand.
	headers := map[string]string{
		"Cookie":            strings.SplitN(cookie, ";", 2)[0],
		"X-Forwarded-Proto": "https",
		"Origin":            "https" + strings.TrimPrefix(app.URL, "http"),
	}
	expectStatus(t, app.Do(t, "POST", "/probe/write", headers, nil), 200)
	delete(headers, "X-Forwarded-Proto")
	expectStatus(t, app.Do(t, "POST", "/probe/write", headers, nil), 401)
}

func TestSessionsBehindARemoteHTTPSProxy(t *testing.T) {
	for name, item := range map[string]struct {
		environ map[string]string
		secure  bool
	}{
		"listed address":  {map[string]string{"FORWARDED_ALLOW_IPS": "127.0.0.1, 10.0.0.9"}, true},
		"listed network":  {map[string]string{"FORWARDED_ALLOW_IPS": "10.0.0.0/24"}, true},
		"every peer":      {map[string]string{"FORWARDED_ALLOW_IPS": "*"}, true},
		"another address": {map[string]string{"FORWARDED_ALLOW_IPS": "10.0.0.8"}, false},
		"not configured":  {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			app := testkit.Start(t, testkit.Options{Routes: probe, Environ: item.environ})
			// The proxy connects from another machine and ends TLS there.
			send := func(method, path string, headers map[string]string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(method, "http://deck.example"+path, nil)
				request.RemoteAddr = "10.0.0.9:40000"
				request.Header.Set("X-Forwarded-Proto", "https")
				for name, value := range headers {
					request.Header.Set(name, value)
				}
				recorder := httptest.NewRecorder()
				app.Server.ServeHTTP(recorder, request)
				return recorder
			}

			cookie := send("GET", "/", nil).Header().Get("Set-Cookie")
			if !strings.HasPrefix(cookie, "mirageglass_console=") || strings.HasSuffix(cookie, "; Secure") != item.secure {
				t.Errorf("cookie %q", cookie)
			}
			status, location := 401, "http://deck.example/healthz"
			if item.secure {
				status, location = 200, "https://deck.example/healthz"
			}
			write := send("POST", "/probe/write", map[string]string{
				"Cookie": strings.SplitN(cookie, ";", 2)[0], "Origin": "https://deck.example",
			})
			if write.Code != status {
				t.Errorf("console write: %d, want %d", write.Code, status)
			}
			if got := send("GET", "/healthz/", nil).Header().Get("Location"); got != location {
				t.Errorf("redirected to %q, want %q", got, location)
			}
		})
	}
}

func TestConsoleWriteDisabledKeepsReadsAndOperationToken(t *testing.T) {
	app := testkit.Start(t, testkit.Options{Routes: probe})
	same := map[string]string{"Origin": app.URL}
	app.Get(t, "/")
	expectStatus(t, app.Do(t, "POST", "/probe/write", same, nil), 200)

	app.Settings.ConsoleWriteEnabled = false
	expectBody(t, app.Do(t, "POST", "/probe/write", same, nil), 401, unauthorized)
	expectStatus(t, app.Get(t, "/api/v1/probe"), 200)
	expectStatus(t, app.Do(t, "POST", "/probe/write", testkit.Auth(), nil), 200)
	if cookie := app.Get(t, "/").Header.Get("Set-Cookie"); !strings.Contains(cookie, "Max-Age=0") {
		t.Errorf("the session cookie was not removed: %q", cookie)
	}
}

func TestShutdownFinishesRequestsInProgress(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app := testkit.Start(t, testkit.Options{Routes: func(server *httpapi.Server) {
		server.Handle("GET", "/probe/slow", func(w http.ResponseWriter, r *http.Request) error {
			close(entered)
			<-release
			return reply("finished")(w, r)
		})
	}})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- app.Server.Serve(ctx, listener) }()

	answers := make(chan string, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String() + "/probe/slow")
		if err != nil {
			answers <- err.Error()
			return
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		answers <- string(body)
	}()
	<-entered
	stop()
	select {
	case err := <-served:
		t.Fatalf("the server stopped during a request: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if got := <-answers; got != "finished" {
		t.Errorf("answer %q", got)
	}
	if err := <-served; err != nil {
		t.Error(err)
	}
}
