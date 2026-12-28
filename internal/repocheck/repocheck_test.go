// Package repocheck holds rules for the documentation and the sources. It has
// tests only.
package repocheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

const root = "../.."

func read(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// --- README -------------------------------------------------------------------

// Mangled deck names were a client-side problem (the console code page), so the
// fix is in the documentation. These tests keep it there.

func TestReadmePrimaryExampleIsRequestsBased(t *testing.T) {
	if !strings.Contains(read(t, "README.md"), "requests.post(") {
		t.Error("the requests example is missing")
	}
}

func TestReadmeCurlExampleUsesAnASCIIName(t *testing.T) {
	readme := read(t, "README.md")
	if !strings.Contains(readme, `-F "name=landing-draft"`) {
		t.Error("the curl example is missing")
	}
	for _, line := range strings.Split(readme, "\n") {
		if !strings.Contains(line, `-F "name=`) {
			continue
		}
		if strings.ContainsFunc(line, func(char rune) bool { return char >= utf8.RuneSelf }) {
			t.Errorf("non-ASCII curl example: %s", line)
		}
	}
}

func TestReadmeStatements(t *testing.T) {
	readme := read(t, "README.md")
	for _, want := range []string{
		// Encoding of multipart fields.
		"UTF-8", "cp932",
		// Which setting wins.
		"Variables already set in the environment take precedence over `.env`",
		// Where to read about the API.
		"## Looking up the usage guide", "/api/v1/help",
		// First start and upgrade.
		"mirageglass token", "## Upgrading from the Python server", "### Going back",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md lacks %q", want)
		}
	}
	for _, gone := range []string{"sqloader", "load_dotenv", "pip install", "server.main:app"} {
		if strings.Contains(readme, gone) {
			t.Errorf("README.md still mentions %q", gone)
		}
	}
}

// --- language -----------------------------------------------------------------

// The console uses Korean labels from web/locales. Everything else stays in
// English so that contributors and automation clients can read it.

// hangul covers syllables, compatibility jamo and conjoining jamo.
var hangul = regexp.MustCompile(`[\x{AC00}-\x{D7A3}\x{3130}-\x{318F}\x{1100}-\x{11FF}]`)

var (
	suffixes = []string{
		".go", ".mod", ".py", ".md", ".html", ".css", ".js", ".json", ".sql",
		".txt", ".yml", ".yaml", ".example",
	}
	ignoredFolders = []string{"storage", ".venv", ".git", "__pycache__", "node_modules"}
	// Documents that the workflow tool puts into the root folder.
	workflowDocument = regexp.MustCompile(`^[A-Z]{1,3}\d{4}\.md$`)
)

// textSources returns the files to check, as paths with forward slashes.
func textSources(t *testing.T) []string {
	t.Helper()
	found := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if slices.Contains(ignoredFolders, name) {
				return filepath.SkipDir
			}
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		locale := strings.HasPrefix(relative, "web/locales/") && strings.Count(relative, "/") == 2 &&
			(filepath.Ext(name) == ".js" || filepath.Ext(name) == ".json")
		switch {
		case !entry.Type().IsRegular(), locale, name == ".env":
		case relative == name && workflowDocument.MatchString(name):
		case name == ".gitignore" || slices.Contains(suffixes, filepath.Ext(name)):
			found = append(found, relative)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestNoHangulInSources(t *testing.T) {
	for _, name := range textSources(t) {
		text := read(t, name)
		if !utf8.ValidString(text) {
			continue
		}
		for number, line := range strings.Split(text, "\n") {
			if hangul.MatchString(line) {
				t.Errorf("%s:%d: %s", name, number+1, strings.TrimSpace(line))
			}
		}
	}
}

// A filter that matches nothing must not pass for a clean tree.
func TestTheScanReachesTheSources(t *testing.T) {
	names := textSources(t)
	for _, want := range []string{"README.md", "main.go", "web/index.html", ".github/workflows/tests.yml"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is not checked", want)
		}
	}
	if !hangul.MatchString("\uac00") || hangul.MatchString("English") {
		t.Error("the pattern does not tell Hangul apart")
	}
}
