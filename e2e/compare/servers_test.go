// Package compare runs the Python server and the Go executable side by side.
// It needs python3 with the packages of requirements.txt, and goes away
// together with the Python server.
package compare

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mirageglass/e2e/upgrade"
	"mirageglass/internal/testkit"
)

const python = "python3"

// binDir holds the executable that all tests share.
var binDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mirageglass-compare-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

var (
	buildOnce sync.Once
	built     string
)

func executable(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() { built = testkit.Install(t, testkit.Build(t), binDir) })
	if built == "" {
		t.Fatal("the executable was not built")
	}
	return built
}

// server is a running server of either kind.
type server struct {
	*testkit.Client
	name    string
	storage string
	stop    func()
}

// settings are the variables both servers get. Neither can take screenshots, so
// that the result does not depend on the browsers of the computer.
func settings(storage string, extra map[string]string) map[string]string {
	values := map[string]string{
		"MIRAGEGLASS_STORAGE": storage,
		"MIRAGEGLASS_TOKEN":   testkit.Token,
	}
	maps.Copy(values, extra)
	return values
}

func startGo(t *testing.T, storage string, extra map[string]string) *server {
	t.Helper()
	installed := executable(t)
	environ := settings(storage, extra)
	// Not a browser: every capture fails at once.
	environ["MIRAGEGLASS_BROWSER"] = installed
	process := testkit.StartExecutable(t, installed, environ)
	return &server{process.Client, "Go", storage, func() {
		process.HTTP.CloseIdleConnections()
		if err := process.Interrupt(t); err != nil && runtime.GOOS != "windows" {
			t.Errorf("the executable did not stop cleanly: %v\n%s", err, process.Output())
		}
	}}
}

// startPython runs the server of the repository.
func startPython(t *testing.T, storage string, extra map[string]string) *server {
	t.Helper()
	// An empty package in front of an installed Playwright: the import fails,
	// which the server reports as a missing screenshot.
	modules := t.TempDir()
	if err := os.Mkdir(filepath.Join(modules, "playwright"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modules, "playwright", "__init__.py"), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	return startPythonIn(t, testkit.ProjectRoot(t), modules, settings(storage, extra))
}

func startPythonIn(t *testing.T, root, modules string, environ map[string]string) *server {
	t.Helper()
	port := strconv.Itoa(testkit.FreePort(t))
	command := pythonCommand(t, root, "-m", "uvicorn", "server.main:app", "--host", "127.0.0.1", "--port", port)
	command.Env = append(command.Env, "PYTHONPATH="+modules)
	for name, value := range environ {
		command.Env = append(command.Env, name+"="+value)
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		command.Wait()
		close(ended)
	}()
	client := testkit.NewClient(t, "http://127.0.0.1:"+port)
	stop := sync.OnceFunc(func() {
		client.HTTP.CloseIdleConnections()
		if runtime.GOOS == "windows" || command.Process.Signal(os.Interrupt) != nil {
			command.Process.Kill()
		}
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			command.Process.Kill()
			<-ended
		}
	})
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("output of the Python server:\n%s", tail(output.String()))
		}
	})
	for deadline := time.Now().Add(40 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if response, err := http.Get(client.URL + "/healthz"); err == nil {
			response.Body.Close()
			return &server{client, "Python", environ["MIRAGEGLASS_STORAGE"], stop}
		}
		select {
		case <-ended:
			t.Fatalf("the Python server ended early:\n%s", output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the Python server did not start listening")
		}
	}
}

// pythonCommand fails the test without Python: a skipped comparison would look
// like a passed one.
func pythonCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	path, err := exec.LookPath(python)
	if err != nil {
		t.Fatalf("this comparison needs %s with the packages of requirements.txt: %v", python, err)
	}
	command := exec.Command(path, args...)
	command.Dir = dir
	for _, entry := range os.Environ() {
		if name := strings.ToUpper(entry); !strings.HasPrefix(name, "MIRAGEGLASS_") && !strings.HasPrefix(name, "PYTHONPATH=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, "PYTHONDONTWRITEBYTECODE=1")
	return command
}

func tail(text string) string {
	const limit = 4000
	if len(text) > limit {
		return "..." + text[len(text)-limit:]
	}
	return text
}

// pinnedFastAPI reports whether the installed FastAPI is the one that
// requirements.txt asks for.
func pinnedFastAPI(t *testing.T) bool {
	t.Helper()
	root := testkit.ProjectRoot(t)
	requirements, err := os.ReadFile(filepath.Join(root, "requirements.txt"))
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^fastapi==(\S+)`).FindSubmatch(requirements)
	if pin == nil {
		t.Fatal("requirements.txt does not pin fastapi")
	}
	command := pythonCommand(t, root, filepath.Join("e2e", "compare", "versions.py"), "fastapi", "starlette", "pydantic")
	output, err := command.Output()
	if err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			t.Fatalf("the packages of requirements.txt are missing: %s", failed.Stderr)
		}
		t.Fatal(err)
	}
	installed := strings.Fields(string(output))
	t.Logf("fastapi, starlette, pydantic: %v; requirements.txt asks for fastapi %s", installed, pin[1])
	return installed[0] == string(pin[1])
}

// --- stored data -------------------------------------------------------------------

// database opens the database next to a running server.
func (s *server) database(t *testing.T) *sql.DB {
	t.Helper()
	address := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(filepath.Join(s.storage, "mirageglass.db"))}
	database, err := sql.Open("sqlite", address.String()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

// deckID finds a deck by its name. A rejected upload does not tell the ID.
func (s *server) deckID(t *testing.T, name string) string {
	t.Helper()
	database := s.database(t)
	defer database.Close()
	var id string
	if err := database.QueryRow("SELECT id FROM decks WHERE name = ?", name).Scan(&id); err != nil {
		t.Fatalf("%s: deck %q: %v", s.name, name, err)
	}
	return id
}

// addThumbnail stores a picture for a version as a finished capture does.
func (s *server) addThumbnail(t *testing.T, deckID string, version int) {
	t.Helper()
	path := filepath.Join(s.storage, "decks", deckID, "versions", strconv.Itoa(version), "thumb.png")
	if !testkit.FakeCapture("", path, nil) {
		t.Fatalf("could not write %s", path)
	}
	database := s.database(t)
	defer database.Close()
	if _, err := database.Exec(
		"UPDATE deck_versions SET has_thumb = 1 WHERE deck_id = ? AND version_no = ?", deckID, version,
	); err != nil {
		t.Fatal(err)
	}
}

// snapshot reads everything a server says about its decks, by path. The deck
// IDs include decks that are not ready, which no listing shows.
func (s *server) snapshot(t *testing.T, deckIDs ...string) map[string]upgrade.Answer {
	t.Helper()
	answers := map[string]upgrade.Answer{}
	get := func(path string) map[string]any {
		answer := upgrade.Get(t, s.Client, path)
		answers[path] = answer
		if body, ok := answer.Body.(map[string]any); ok && answer.Status == http.StatusOK {
			return body
		}
		return nil
	}
	items := func(body map[string]any, field string) []string {
		var values []string
		list, _ := body["items"].([]any)
		for _, item := range list {
			values = append(values, fmt.Sprint(item.(map[string]any)[field]))
		}
		return values
	}
	get("/api/v1/library")
	get("/api/v1/decks")
	for _, id := range deckIDs {
		deck, viewer := "/api/v1/decks/"+id, "/v/"+id
		get(deck)
		get(deck + "/files")
		get(deck + "/download")
		get(viewer)
		get(viewer + "/")
		get("/thumbs/" + id + ".png")
		for _, key := range items(get(deck+"/screens"), "key") {
			get(deck + "/screens/" + key + "/versions")
		}
		for _, version := range items(get(deck+"/versions"), "version") {
			get(deck + "/screens?version=" + version)
			get(deck + "/download?version=" + version)
			get(viewer + "/v" + version + "/")
			for _, file := range items(get(deck+"/files?version="+version), "path") {
				get(viewer + "/v" + version + "/" + (&url.URL{Path: file}).EscapedPath())
			}
		}
	}
	return answers
}
