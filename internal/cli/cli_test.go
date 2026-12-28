package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"mirageglass/internal/config"
	"mirageglass/internal/testkit"
)

// run executes the arguments with a context that has already ended, so that
// serving stops right after a successful start.
func run(t *testing.T, dir string, environ []string, args ...string) (output, problem string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout bytes.Buffer
	app := &App{
		BaseDir: dir, Environ: append([]string{}, environ...), Assets: testkit.Assets(t),
		Stdout: &stdout, Stderr: io.Discard,
	}
	if err := app.Run(ctx, args); err != nil {
		problem = describe(err)
	}
	return stdout.String(), problem
}

func savedToken(t *testing.T, dir string) string {
	t.Helper()
	settings, err := config.Load(config.Options{BaseDir: dir, Environ: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	return settings.UploadToken
}

func TestFirstStartCreatesTokenAndStorage(t *testing.T) {
	dir := t.TempDir()
	port := strconv.Itoa(testkit.FreePort(t))
	envFile := filepath.Join(dir, ".env")

	output, problem := run(t, dir, nil, "--port", port)
	want := "MirageGlass 0.1.0\nToken created (" + envFile + ")\n" +
		"Thumbnails: off (Chrome, Chromium or Edge not found)\nListening on http://127.0.0.1:" + port + "\n"
	if !strings.Contains(output, "Thumbnails: off") {
		// A browser may be installed; its path is not known here.
		before, rest, _ := strings.Cut(output, "Thumbnails: on (")
		_, after, _ := strings.Cut(rest, "\n")
		output = before + "Thumbnails: off (Chrome, Chromium or Edge not found)\n" + after
	}
	if problem != "" || output != want {
		t.Fatalf("error %q, output:\n%s\nwant:\n%s", problem, output, want)
	}
	token := savedToken(t, dir)
	if token == "" || strings.Contains(output, token) {
		t.Fatal("the token was not saved or was printed")
	}
	if _, err := os.Stat(filepath.Join(dir, "storage", "mirageglass.db")); err != nil {
		t.Error(err)
	}

	// An installation from before may have left the file readable by everyone.
	if err := os.Chmod(envFile, 0o644); err != nil {
		t.Fatal(err)
	}
	output, problem = run(t, dir, nil, "--port="+port)
	if problem != "" || strings.Contains(output, "Token") || savedToken(t, dir) != token {
		t.Errorf("second start: error %q, output:\n%s", problem, output)
	}
	if info, err := os.Stat(envFile); err != nil {
		t.Error(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("second start left .env with mode %o", info.Mode().Perm())
	}
}

func TestDoubleClickIsToldFromAScript(t *testing.T) {
	for _, item := range []struct {
		what        string
		interactive bool
		processes   int
		parent      string
		want        bool
	}{
		{"double click", true, 1, "explorer.exe", true},
		{"double click, other spelling", true, 1, "Explorer.EXE", true},
		{"script with a new console", true, 1, "python.exe", false},
		{"start command", true, 1, "cmd.exe", false},
		{"parent already gone", true, 1, "", false},
		{"terminal", true, 2, "powershell.exe", false},
		{"batch file opened by a double click", true, 2, "cmd.exe", false},
		{"redirected input", false, 0, "", false},
	} {
		if got := doubleClicked(item.interactive, item.processes, item.parent); got != item.want {
			t.Errorf("%s: %v", item.what, got)
		}
	}
}

func TestTokenCommands(t *testing.T) {
	dir := t.TempDir()
	if output, problem := run(t, dir, nil, "token"); output != "" || !strings.Contains(problem, "mirageglass token --new") {
		t.Errorf("token without one: %q, %q", output, problem)
	}
	envFile := filepath.Join(dir, ".env")
	if err := os.WriteFile(envFile, []byte("# mine\nMIRAGEGLASS_TOKEN=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, problem := run(t, dir, nil, "token"); output != "old\n" || problem != "" {
		t.Errorf("token: %q, %q", output, problem)
	}
	replaced := "Token replaced (" + envFile + "). Restart to apply.\n"
	if output, problem := run(t, dir, nil, "token", "--new"); output != replaced || problem != "" {
		t.Errorf("token --new: %q, %q", output, problem)
	}
	fresh := savedToken(t, dir)
	if fresh == "" || fresh == "old" {
		t.Error("the token was not replaced")
	}
	if text, _ := os.ReadFile(envFile); string(text) != "# mine\nMIRAGEGLASS_TOKEN="+fresh+"\n" {
		t.Error("other lines of .env changed")
	}

	environ := []string{"MIRAGEGLASS_TOKEN=exported"}
	output, problem := run(t, dir, environ, "token", "--new")
	if problem != "" || !strings.HasPrefix(output, replaced) || !strings.Contains(output, "MIRAGEGLASS_TOKEN environment variable") {
		t.Errorf("token --new with a variable: %q, %q", output, problem)
	}
	if strings.Contains(output, "exported") || strings.Contains(output, savedToken(t, dir)) {
		t.Error("a token was printed")
	}
	if output, _ := run(t, dir, environ, "token"); output != "exported\n" {
		t.Errorf("token with a variable: %q", output)
	}
}

func TestSetPort(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	if output, problem := run(t, dir, nil, "set", "port", "8200"); output != "Saved ("+envFile+"). Restart to apply.\n" || problem != "" {
		t.Errorf("set port: %q, %q", output, problem)
	}
	if text, _ := os.ReadFile(envFile); string(text) != "MIRAGEGLASS_PORT=8200\n" {
		t.Errorf(".env = %q", text)
	}
	for _, args := range [][]string{{"set", "port", "0"}, {"set", "port", "65536"}, {"set", "port", "x"}, {"set", "port"}, {"set", "host", "x"}} {
		if output, problem := run(t, dir, nil, args...); output != "" || problem == "" {
			t.Errorf("%v: %q, %q", args, output, problem)
		}
	}
}

func TestInvalidArgumentsChangeNothing(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"--port", "x"}, {"--port"}, {"--host="}, {"--unknown"}, {"serve"}, {"token", "--old"}} {
		if output, problem := run(t, dir, nil, args...); output != "" || problem == "" {
			t.Errorf("%v: %q, %q", args, output, problem)
		}
	}
	if output, problem := run(t, dir, nil, "--version"); output != "MirageGlass "+config.Version+"\n" || problem != "" {
		t.Errorf("--version: %q, %q", output, problem)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("files were created: %v", entries)
	}
}

func TestPortInUse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	other := port + 100
	if other > 65535 {
		other = port - 100
	}
	dir := t.TempDir()
	first := "port " + strconv.Itoa(port) + " is already in use.\nChange it with: "

	_, problem := run(t, dir, nil, "--port", strconv.Itoa(port))
	if problem != first+"mirageglass --port "+strconv.Itoa(other) {
		t.Errorf("option: %q", problem)
	}
	_, problem = run(t, dir, []string{"MIRAGEGLASS_PORT=" + strconv.Itoa(port)})
	if problem != first+"MIRAGEGLASS_PORT="+strconv.Itoa(other) {
		t.Errorf("variable: %q", problem)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a failed start created files: %v", entries)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MIRAGEGLASS_PORT="+strconv.Itoa(port)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, problem = run(t, dir, nil); problem != first+"mirageglass set port "+strconv.Itoa(other) {
		t.Errorf(".env: %q", problem)
	}
}

func TestUnwritableFolders(t *testing.T) {
	dir := t.TempDir()
	// A file in place of the storage folder fails for every user, root included.
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, problem := run(t, dir, []string{"MIRAGEGLASS_TOKEN=x", "MIRAGEGLASS_STORAGE=" + blocked}, "--port", "0")
	if !strings.HasPrefix(problem, "cannot write to "+blocked+" (") || !strings.Contains(problem, "MIRAGEGLASS_STORAGE") {
		t.Errorf("storage: %q", problem)
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("folder permissions do not stop this user")
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(readOnly, 0o700)
	for name, environ := range map[string][]string{"token": nil, "storage": {"MIRAGEGLASS_TOKEN=x"}} {
		output, problem := run(t, readOnly, environ, "--port", "0")
		if output != "" || !strings.HasPrefix(problem, "cannot write to "+readOnly+" (permission denied).\n") {
			t.Errorf("%s: %q, %q", name, output, problem)
		}
	}
}

func TestExecutableRunsAloneInAnEmptyFolder(t *testing.T) {
	dir := t.TempDir()
	installed := testkit.Install(t, testkit.Build(t), dir)
	process := testkit.StartExecutable(t, installed, nil)

	for path, kind := range map[string]string{
		"/healthz": "application/json", "/": "text/html; charset=utf-8", "/static/app.css": "text/css; charset=utf-8",
	} {
		response := process.Get(t, path)
		if response.Status != http.StatusOK || response.Header.Get("Content-Type") != kind || len(response.Body) == 0 {
			t.Errorf("%s: %d %q", path, response.Status, response.Header.Get("Content-Type"))
		}
	}
	for _, name := range []string{".env", filepath.Join("storage", "mirageglass.db")} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Error(err)
		}
	}
	if entries, _ := os.ReadDir(process.WorkingDir); len(entries) != 0 {
		t.Errorf("the working directory was used: %v", entries)
	}

	token, err := testkit.Command(t, installed, nil, "token").Output()
	if err != nil || strings.TrimSpace(string(token)) != savedToken(t, dir) {
		t.Errorf("token command: %v", err)
	}
	if strings.Contains(process.Output(), strings.TrimSpace(string(token))) {
		t.Error("the server printed its token")
	}

	started := time.Now()
	if err := process.Interrupt(t); err != nil && runtime.GOOS != "windows" {
		t.Errorf("exit after the signal: %v\n%s", err, process.Output())
	}
	if waited := time.Since(started); waited > 5*time.Second {
		t.Errorf("stopping took %s", waited)
	}

	// A process without a console of its own must not wait for Enter.
	failed := testkit.Command(t, installed, nil, "--port", "x")
	text, err := failed.CombinedOutput()
	if err == nil || !strings.HasPrefix(string(text), "error: ") || strings.Contains(string(text), "Press Enter") {
		t.Errorf("invalid option: %v, %q", err, text)
	}
}

func TestCrossBuildForWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("builds every dependency for another system")
	}
	testkit.Build(t, "GOOS=windows", "GOARCH=amd64")
	// Some tests of this package only compile for Windows.
	command := exec.Command("go", "test", "-c", "-o", filepath.Join(t.TempDir(), "cli.test.exe"), ".")
	command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64")
	if text, err := command.CombinedOutput(); err != nil {
		t.Errorf("go test -c: %v\n%s", err, text)
	}
}
