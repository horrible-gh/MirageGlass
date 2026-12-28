package thumb

import (
	"bytes"
	"fmt"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"mirageglass/internal/config"
)

func load(t *testing.T, environ map[string]string) *config.Settings {
	t.Helper()
	list := []string{}
	for name, value := range environ {
		list = append(list, name+"="+value)
	}
	settings, err := config.Load(config.Options{BaseDir: t.TempDir(), Environ: list})
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

// installed returns settings for tests that need a real browser.
func installed(t *testing.T, environ map[string]string) *config.Settings {
	t.Helper()
	settings := load(t, environ)
	browser, ok := FindBrowser(settings)
	if !ok {
		t.Skip("Chrome, Chromium or Edge is not installed")
	}
	t.Logf("browser: %s", browser)
	return settings
}

func writeDeck(t *testing.T, html string) string {
	t.Helper()
	// The characters must survive the way into the address.
	dir := filepath.Join(t.TempDir(), "deck \u00e9 #1 100%")
	if err := os.Mkdir(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.html")
	if err := os.WriteFile(path, []byte(html), 0o666); err != nil {
		t.Fatal(err)
	}
	return path
}

func expectMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists: %v", path, err)
	}
}

// deck marks the corners of the first screen. The square in the middle turns
// yellow when the page was scrolled to its end, and the one beside it turns
// cyan when an image arrived that the server delays.
const deck = `<!doctype html>
<html><head><meta charset="utf-8"><style>
html, body { margin: 0; }
#top { position: relative; width: 1280px; height: 800px; background: #2040c0; }
#top div { position: absolute; width: 20px; height: 20px; }
#rest { height: 2400px; background: #00a040; }
</style></head><body>
<div id="top">
<div style="left:0;top:0;background:#c00000"></div>
<div style="right:0;top:0;background:#c06000"></div>
<div style="left:0;bottom:0;background:#606000"></div>
<div style="right:0;bottom:0;background:#6000c0"></div>
<div id="lazy" style="left:600px;top:360px;width:80px;height:80px;background:#000000"></div>
<div id="late" style="left:200px;top:360px;width:80px;height:80px;background:#000000"></div>
</div>
<div id="rest"></div>
<img src="%s/late.svg" onload="document.getElementById('late').style.background = '#00ffff'">
<script>
addEventListener("scroll", () => {
  if (scrollY + innerHeight >= document.body.scrollHeight - 1) {
    document.getElementById("lazy").style.background = "#ffd000";
  }
});
alert("A dialog must not stop the capture.");
</script>
</body></html>`

func TestCaptureShowsTheFirstScreen(t *testing.T) {
	settings := installed(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
	}))
	defer server.Close()

	// The folder of the picture does not exist yet.
	target := filepath.Join(t.TempDir(), "thumbs", "v1.png")
	if !Capture(writeDeck(t, fmt.Sprintf(deck, server.URL)), target, settings) {
		t.Fatal("the capture failed")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	picture, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := picture.Bounds().Size(); size.X != 1280 || size.Y != 800 {
		t.Fatalf("size %v", size)
	}
	for _, pixel := range []struct {
		name string
		x, y int
		want color.RGBA
	}{
		{"top left", 0, 0, color.RGBA{0xc0, 0, 0, 0xff}},
		{"top right", 1279, 0, color.RGBA{0xc0, 0x60, 0, 0xff}},
		{"bottom left", 0, 799, color.RGBA{0x60, 0x60, 0, 0xff}},
		{"bottom right", 1279, 799, color.RGBA{0x60, 0, 0xc0, 0xff}},
		{"no scroll bar", 1279, 400, color.RGBA{0x20, 0x40, 0xc0, 0xff}},
		{"scrolled to the end", 640, 400, color.RGBA{0xff, 0xd0, 0, 0xff}},
		{"late image", 240, 400, color.RGBA{0, 0xff, 0xff, 0xff}},
	} {
		if got := color.RGBAModel.Convert(picture.At(pixel.x, pixel.y)); got != pixel.want {
			t.Errorf("%s: %v, want %v", pixel.name, got, pixel.want)
		}
	}
}

func TestCaptureTimeLimit(t *testing.T) {
	settings := installed(t, map[string]string{"MIRAGEGLASS_CAPTURE_TIMEOUT_MS": "1000"})
	// The profile of the browser is created here, which identifies its processes.
	profiles := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, profiles)
	}
	requested := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		select {
		case requested <- struct{}{}:
		default:
		}
		<-release
	}))
	defer server.Close()
	defer close(release)

	target := filepath.Join(t.TempDir(), "v1.png")
	start := time.Now()
	if Capture(writeDeck(t, `<!doctype html><img src="`+server.URL+`/never">`), target, settings) {
		t.Error("the capture succeeded")
	}
	elapsed := time.Since(start)
	select {
	case <-requested:
	default:
		t.Error("the page was never opened")
	}
	if elapsed < time.Second || elapsed > 20*time.Second {
		t.Errorf("the capture ended after %v", elapsed)
	}
	expectMissing(t, target)
	if left := processes(t, profiles); len(left) > 0 {
		t.Errorf("processes left: %q", left)
	}
}

func TestCaptureWithBrokenBrowser(t *testing.T) {
	target := filepath.Join(t.TempDir(), "v1.png")
	if capture(filepath.Join(t.TempDir(), "missing"), true, writeDeck(t, "<p>"), target, load(t, nil)) {
		t.Error("the capture succeeded")
	}
	expectMissing(t, target)
}

// processes returns the command lines that contain the text.
func processes(t *testing.T, text string) []string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Log("left-over processes are only looked for on Linux")
		return nil
	}
	files, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil || len(files) == 0 {
		t.Fatalf("no process list: %v", err)
	}
	found := []string{}
	for _, file := range files {
		// A process can end while the list is read.
		if line, err := os.ReadFile(file); err == nil && bytes.Contains(line, []byte(text)) {
			found = append(found, string(line))
		}
	}
	return found
}

func TestFileURL(t *testing.T) {
	if runtime.GOOS == "windows" {
		for path, want := range map[string]string{
			`C:\decks\a b#1\index.html`: "file:///C:/decks/a%20b%231/index.html",
			`\\server\share\index.html`: "file://server/share/index.html",
		} {
			if got, err := fileURL(path); err != nil || got != want {
				t.Errorf("%s: %s %v", path, got, err)
			}
		}
		return
	}
	got, err := fileURL("/decks/a b#1 100%/\u00e9?.html")
	if want := "file:///decks/a%20b%231%20100%25/%C3%A9%3F.html"; err != nil || got != want {
		t.Errorf("%s %v, want %s", got, err, want)
	}
}
