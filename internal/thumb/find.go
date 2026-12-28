package thumb

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"mirageglass/internal/config"
)

// FindBrowser returns the browser used for captures, or false if none is
// installed. MIRAGEGLASS_BROWSER comes first, then an installed Chrome,
// Chromium or Edge, then the newest Chromium that Playwright downloaded.
func FindBrowser(settings *config.Settings) (string, bool) {
	return (&machine{
		windows: runtime.GOOS == "windows",
		getenv:  settings.Getenv,
		caches:  cacheFolders(),
		look:    exec.LookPath,
		list: func(dir string) []string {
			entries, _ := os.ReadDir(dir)
			names := []string{}
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			return names
		},
	}).find(settings.Browser, settings.BaseDir)
}

// cacheFolders returns the folders for cached data of the current user: the one
// that the environment names, then the usual one of the account, because a
// service or a test runner may start without the HOME of the account.
func cacheFolders() []string {
	folders := []string{}
	if folder, err := os.UserCacheDir(); err == nil {
		folders = append(folders, folder)
	}
	if account, err := user.Current(); err == nil && account.HomeDir != "" {
		usual := filepath.Join(account.HomeDir, ".cache")
		if runtime.GOOS == "windows" {
			usual = filepath.Join(account.HomeDir, "AppData", "Local")
		}
		folders = append(folders, usual)
	}
	return folders
}

// machine is what the search needs to know about the computer.
type machine struct {
	windows bool
	getenv  func(name string) string
	// caches are the folders that can hold the downloads of Playwright.
	caches []string
	// look finds an executable by its path, or by its name in PATH.
	look func(name string) (string, error)
	// list returns the names in a folder.
	list func(dir string) []string
}

func (m *machine) find(configured, baseDir string) (string, bool) {
	if configured != "" {
		if strings.ContainsAny(configured, `/\`) && !filepath.IsAbs(configured) {
			configured = filepath.Join(baseDir, configured)
		}
		if path, err := m.look(configured); err == nil {
			return path, true
		}
	}
	for _, candidate := range m.installed() {
		if path, err := m.look(candidate); err == nil {
			return path, true
		}
	}
	for _, cache := range m.caches {
		if path, ok := m.downloaded(cache); ok {
			return path, true
		}
	}
	return "", false
}

// installed lists the usual places of Chrome, Chromium and Edge.
func (m *machine) installed() []string {
	if !m.windows {
		return []string{
			"google-chrome", "google-chrome-stable", "/opt/google/chrome/chrome",
			"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable",
			"chromium", "chromium-browser", "/usr/bin/chromium", "/usr/bin/chromium-browser",
			"/snap/bin/chromium", "/usr/lib/chromium/chromium", "/usr/lib64/chromium-browser/chromium-browser",
			"microsoft-edge", "microsoft-edge-stable", "/opt/microsoft/msedge/msedge",
			"/usr/bin/microsoft-edge", "/usr/bin/microsoft-edge-stable",
		}
	}
	candidates := []string{}
	for _, browser := range []struct{ path, name string }{
		{`Google\Chrome\Application\chrome.exe`, "chrome.exe"},
		{`Chromium\Application\chrome.exe`, "chromium.exe"},
		{`Microsoft\Edge\Application\msedge.exe`, "msedge.exe"},
	} {
		for _, variable := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
			if root := m.getenv(variable); root != "" {
				candidates = append(candidates, root+`\`+browser.path)
			}
		}
		candidates = append(candidates, browser.name)
	}
	return candidates
}

// downloaded returns the browser with the highest build number in Playwright's
// folder. Of the same build, the headless shell comes first.
func (m *machine) downloaded(cache string) (string, bool) {
	separator := "/"
	if m.windows {
		separator = `\`
	}
	root := cache + separator + "ms-playwright"
	best, found := -1, ""
	for _, kind := range []struct {
		prefix string
		paths  []string
	}{
		{"chromium_headless_shell-", m.pick(
			[]string{"chrome-headless-shell-linux64/chrome-headless-shell", "chrome-linux/headless_shell"},
			[]string{`chrome-headless-shell-win64\chrome-headless-shell.exe`, `chrome-win\headless_shell.exe`},
		)},
		{"chromium-", m.pick(
			[]string{"chrome-linux64/chrome", "chrome-linux/chrome"},
			[]string{`chrome-win64\chrome.exe`, `chrome-win\chrome.exe`},
		)},
	} {
		for _, name := range m.list(root) {
			number, ok := strings.CutPrefix(name, kind.prefix)
			if !ok {
				continue
			}
			build, err := strconv.Atoi(number)
			if err != nil || build <= best {
				continue
			}
			for _, path := range kind.paths {
				if executable, err := m.look(root + separator + name + separator + path); err == nil {
					best, found = build, executable
					break
				}
			}
		}
	}
	return found, found != ""
}

func (m *machine) pick(linux, windows []string) []string {
	if m.windows {
		return windows
	}
	return linux
}
