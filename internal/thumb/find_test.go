package thumb

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// computer describes a machine by the executables on it. A key without a
// separator is a name in PATH and maps to its full path.
func computer(windows bool, executables map[string]string) *machine {
	separator, cache := "/", "/home/user/.cache"
	if windows {
		separator, cache = `\`, `C:\Users\user\AppData\Local`
	}
	return &machine{
		windows: windows,
		caches:  []string{cache, `/home/account/.cache`},
		getenv: func(name string) string {
			return map[string]string{
				"ProgramFiles":      `C:\Program Files`,
				"ProgramFiles(x86)": `C:\Program Files (x86)`,
				"LOCALAPPDATA":      `C:\Users\user\AppData\Local`,
			}[name]
		},
		look: func(name string) (string, error) {
			if path, ok := executables[name]; ok {
				return path, nil
			}
			return "", errors.New("not found")
		},
		list: func(dir string) []string {
			names := []string{}
			for path := range executables {
				if rest, ok := strings.CutPrefix(path, dir+separator); ok {
					name, _, _ := strings.Cut(rest, separator)
					names = append(names, name)
				}
			}
			slices.Sort(names)
			return names
		},
	}
}

func paths(list ...string) map[string]string {
	executables := map[string]string{}
	for _, path := range list {
		executables[path] = path
	}
	return executables
}

func TestBrowserSearchOrder(t *testing.T) {
	const (
		linuxPlaywright   = "/home/user/.cache/ms-playwright/chromium-1200/chrome-linux64/chrome"
		windowsPlaywright = `C:\Users\user\AppData\Local\ms-playwright\chromium-1200\chrome-win64\chrome.exe`
	)
	baseDir := t.TempDir()
	configured := filepath.Join(baseDir, "tools", "browser")
	for _, system := range []struct {
		name    string
		windows bool
		// order lists executables from the first choice to the last.
		order []string
	}{
		{"linux", false, []string{
			configured, "/opt/google/chrome/chrome", "/usr/bin/chromium", "/snap/bin/chromium",
			"/opt/microsoft/msedge/msedge", linuxPlaywright,
		}},
		{"windows", true, []string{
			configured,
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			`C:\Users\user\AppData\Local\Google\Chrome\Application\chrome.exe`,
			`C:\Users\user\AppData\Local\Chromium\Application\chrome.exe`,
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			windowsPlaywright,
		}},
	} {
		t.Run(system.name, func(t *testing.T) {
			for first, want := range system.order {
				found, ok := computer(system.windows, paths(system.order[first:]...)).find("tools/browser", baseDir)
				if !ok || found != want {
					t.Errorf("found %q %v, want %q", found, ok, want)
				}
			}
		})
	}
}

func TestBrowserIsFoundInPath(t *testing.T) {
	for _, test := range []struct {
		name, configured string
		windows          bool
	}{
		{"google-chrome", "", false},
		{"chromium", "", false},
		{"microsoft-edge", "", false},
		{"chrome.exe", "", true},
		{"msedge.exe", "", true},
		{"my-browser", "my-browser", false},
	} {
		found, ok := computer(test.windows, map[string]string{test.name: "/found"}).find(test.configured, "/base")
		if !ok || found != "/found" {
			t.Errorf("%s: found %q %v", test.name, found, ok)
		}
	}
}

func TestNewestPlaywrightBuildIsUsed(t *testing.T) {
	const root = "/home/user/.cache/ms-playwright/"
	for _, test := range []struct {
		want   string
		others []string
	}{
		// The numbers are compared as numbers.
		{"chromium-1255/chrome-linux64/chrome", []string{"chromium-999/chrome-linux/chrome"}},
		// A folder without a browser does not count.
		{"chromium-999/chrome-linux/chrome", []string{"chromium-1255/INSTALLATION_COMPLETE", "firefox-2000/firefox/firefox"}},
		{"chromium-1255/chrome-linux64/chrome",
			[]string{"chromium_headless_shell-1200/chrome-headless-shell-linux64/chrome-headless-shell"}},
		{"chromium_headless_shell-1255/chrome-headless-shell-linux64/chrome-headless-shell",
			[]string{"chromium-1255/chrome-linux64/chrome"}},
	} {
		list := []string{root + test.want}
		for _, other := range test.others {
			list = append(list, root+other)
		}
		if found, ok := computer(false, paths(list...)).find("", "/base"); !ok || found != root+test.want {
			t.Errorf("found %q %v, want %q", found, ok, test.want)
		}
	}
}

func TestPlaywrightFolderOfTheAccountIsTheLastResort(t *testing.T) {
	const (
		first = "/home/user/.cache/ms-playwright/chromium-1/chrome-linux64/chrome"
		last  = "/home/account/.cache/ms-playwright/chromium-2/chrome-linux64/chrome"
	)
	if found, _ := computer(false, paths(first, last)).find("", "/base"); found != first {
		t.Errorf("found %q", found)
	}
	if found, _ := computer(false, paths(last)).find("", "/base"); found != last {
		t.Errorf("found %q", found)
	}
}

func TestNoBrowser(t *testing.T) {
	for _, windows := range []bool{false, true} {
		if found, ok := computer(windows, nil).find("missing", "/base"); ok || found != "" {
			t.Errorf("windows %v: found %q", windows, found)
		}
	}
	target := filepath.Join(t.TempDir(), "thumb.png")
	if capture("", false, "index.html", target, load(t, nil)) {
		t.Error("a capture without a browser succeeded")
	}
	expectMissing(t, target)
}
