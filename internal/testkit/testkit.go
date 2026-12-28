// Package testkit starts MirageGlass for tests, inside the test process or as a
// built executable, always in a temporary folder.
package testkit

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mirageglass/internal/config"
	"mirageglass/internal/httpapi"
	"mirageglass/internal/store"
)

// Token is the operation token of servers started by Start.
const Token = "test-token-0009"

// onePixelPNG is what the stand-in for thumbnail capture writes.
const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAACklEQVR4nGMAAQAABQABDQottAAAAABJRU5ErkJggg=="

// ProjectRoot returns the repository folder.
func ProjectRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the working directory")
		}
		dir = parent
	}
}

// Assets returns the files the executable embeds, read from the repository.
func Assets(t testing.TB) fs.FS {
	t.Helper()
	return os.DirFS(ProjectRoot(t))
}

// FreePort returns a TCP port that was free a moment ago.
func FreePort(t testing.TB) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// MakeZip builds an archive with one entry per name, in name order.
func MakeZip(t testing.TB, entries map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, entries[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// FakeCapture stands in for the browser and always succeeds.
func FakeCapture(_, pngPath string, _ *config.Settings) bool {
	data, err := base64.StdEncoding.DecodeString(onePixelPNG)
	if err != nil || os.MkdirAll(filepath.Dir(pngPath), 0o777) != nil {
		return false
	}
	return os.WriteFile(pngPath, data, 0o666) == nil
}

// Auth returns the Authorization header for Token.
func Auth() map[string]string { return map[string]string{"Authorization": "Bearer " + Token} }

// --- HTTP ------------------------------------------------------------------

// Client sends requests to one server. It keeps cookies and does not follow
// redirects.
type Client struct {
	URL  string
	HTTP *http.Client
}

// NewClient returns a client with an empty cookie jar.
func NewClient(t testing.TB, url string) *Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{URL: url, HTTP: &http.Client{
		Jar:       jar,
		Timeout:   30 * time.Second,
		Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Response is a response with its body already read.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into target.
func (r *Response) JSON(t testing.TB, target any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, target); err != nil {
		t.Fatalf("invalid JSON %q: %v", r.Body, err)
	}
}

// Do sends a request. A []byte or string body is sent as it is; any other
// non-nil body is sent as JSON.
func (c *Client) Do(t testing.TB, method, path string, headers map[string]string, body any) *Response {
	t.Helper()
	var reader io.Reader
	contentType := ""
	switch value := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(value)
	case string:
		reader = strings.NewReader(value)
	default:
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		reader, contentType = bytes.NewReader(data), "application/json"
	}
	request, err := http.NewRequest(method, c.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return &Response{Status: response.StatusCode, Header: response.Header, Body: data}
}

// Get sends a GET request without extra headers.
func (c *Client) Get(t testing.TB, path string) *Response {
	t.Helper()
	return c.Do(t, http.MethodGet, path, nil, nil)
}

// Upload posts an archive as the "file" field together with the other fields.
func (c *Client) Upload(t testing.TB, path string, headers map[string]string, archive []byte, fields map[string]string) *Response {
	t.Helper()
	var buffer bytes.Buffer
	form := multipart.NewWriter(&buffer)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	file, err := form.CreateFormFile("file", "deck.zip")
	if err != nil {
		t.Fatal(err)
	}
	file.Write(archive)
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	merged := map[string]string{"Content-Type": form.FormDataContentType()}
	maps.Copy(merged, headers)
	return c.Do(t, http.MethodPost, path, merged, buffer.Bytes())
}

// --- server in the test process -----------------------------------------------

// Options adjusts Start. The zero value is a server with Token, FakeCapture and
// an empty folder.
type Options struct {
	// Dir is the base folder; empty means a new temporary folder.
	Dir string
	// Environ adds MIRAGEGLASS_* variables. The real environment is not used.
	Environ map[string]string
	Capture httpapi.CaptureFunc
	Now     func() time.Time
	// Routes registers additional routes before the server starts.
	Routes func(server *httpapi.Server)
}

// Instance is a running server.
type Instance struct {
	*Client
	Dir      string
	Settings *config.Settings
	Server   *httpapi.Server
	Store    *store.Store

	stop func()
}

// Start runs a server until the test ends or Stop is called.
func Start(t testing.TB, options Options) *Instance {
	t.Helper()
	dir := options.Dir
	if dir == "" {
		dir = t.TempDir()
	}
	environ := map[string]string{config.TokenKey: Token}
	maps.Copy(environ, options.Environ)
	settings, err := config.Load(config.Options{BaseDir: dir, Environ: pairs(environ)})
	if err != nil {
		t.Fatal(err)
	}
	capture := options.Capture
	if capture == nil {
		capture = FakeCapture
	}
	server, err := httpapi.New(httpapi.Options{
		Settings: settings, Assets: Assets(t), Capture: capture, Now: options.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if options.Routes != nil {
		options.Routes(server)
	}
	listener := httptest.NewServer(server)
	client := NewClient(t, listener.URL)
	instance := &Instance{
		Client: client, Dir: dir, Settings: settings, Server: server, Store: server.Store(),
		stop: sync.OnceFunc(func() {
			client.HTTP.CloseIdleConnections()
			listener.Close()
			if err := server.Close(); err != nil {
				t.Error(err)
			}
		}),
	}
	t.Cleanup(instance.Stop)
	return instance
}

// Stop shuts the server down so that its folder can be opened again.
func (i *Instance) Stop() { i.stop() }

func pairs(environ map[string]string) []string {
	list := []string{}
	for name, value := range environ {
		list = append(list, name+"="+value)
	}
	return list
}

// --- built executable ----------------------------------------------------------

// Build compiles the executable without cgo into a new folder and returns its
// path. The environment entries, such as "GOOS=windows", are added to the
// build.
func Build(t testing.TB, environ ...string) string {
	t.Helper()
	name := "mirageglass"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	output := filepath.Join(t.TempDir(), name)
	command := exec.Command("go", "build", "-buildvcs=false", "-o", output, ".")
	command.Dir = ProjectRoot(t)
	command.Env = append(append(os.Environ(), "CGO_ENABLED=0"), environ...)
	if text, err := command.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, text)
	}
	return output
}

// Install copies a built executable into a folder and returns its new path.
func Install(t testing.TB, executable, dir string) string {
	t.Helper()
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(dir, filepath.Base(executable))
	if err := os.WriteFile(installed, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return installed
}

// Command prepares an installed executable. It runs in another folder than the
// executable, and MIRAGEGLASS_* variables come only from environ.
func Command(t testing.TB, installed string, environ map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	command := exec.Command(installed, args...)
	command.Dir = t.TempDir()
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "MIRAGEGLASS_") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, pairs(environ)...)
	return command
}

// Process is a running executable.
type Process struct {
	*Client
	WorkingDir string

	command *exec.Cmd
	output  *lockedBuffer
	done    chan error
	stopped bool
}

type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return b.buffer.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return b.buffer.String()
}

// StartExecutable runs an installed executable on a free port and waits until
// it listens.
func StartExecutable(t testing.TB, installed string, environ map[string]string) *Process {
	t.Helper()
	command := Command(t, installed, environ, "--port", "0")
	process := &Process{
		WorkingDir: command.Dir, command: command,
		output: &lockedBuffer{}, done: make(chan error, 1),
	}
	command.Stdout, command.Stderr = process.output, process.output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { process.done <- command.Wait() }()
	t.Cleanup(func() {
		if !process.stopped {
			command.Process.Kill()
			<-process.done
		}
	})
	deadline := time.After(30 * time.Second)
	for {
		if _, rest, ok := strings.Cut(process.Output(), "Listening on "); ok {
			if address, _, complete := strings.Cut(rest, "\n"); complete {
				process.Client = NewClient(t, strings.TrimSpace(address))
				return process
			}
		}
		select {
		case err := <-process.done:
			process.stopped = true
			t.Fatalf("the executable ended early: %v\n%s", err, process.Output())
		case <-deadline:
			t.Fatalf("the executable did not start listening:\n%s", process.Output())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Output returns everything printed so far.
func (p *Process) Output() string { return p.output.String() }

// Interrupt asks the process to stop and returns its exit error. Windows cannot
// signal a single process, so the process is killed there.
func (p *Process) Interrupt(t testing.TB) error {
	t.Helper()
	if runtime.GOOS == "windows" {
		p.command.Process.Kill()
	} else if err := p.command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-p.done:
		p.stopped = true
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the executable did not stop")
		return nil
	}
}
