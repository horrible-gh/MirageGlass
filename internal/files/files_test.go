package files

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mirageglass/internal/config"
)

func newSettings(t *testing.T) *config.Settings {
	t.Helper()
	settings, err := config.Load(config.Options{BaseDir: t.TempDir(), Environ: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return settings
}

type item struct {
	header  zip.FileHeader
	content string
}

func named(name, content string) item { return item{zip.FileHeader{Name: name}, content} }

// pack writes the entries in the given order with their headers as they are.
func pack(t *testing.T, items ...item) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, item := range items {
		target, err := archive.CreateHeader(&item.header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(target, item.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
		t.Fatal(err)
	}
	return path
}

// upload inspects and extracts an archive like a registration does. It returns
// the extracted files by path.
func upload(t *testing.T, settings *config.Settings, archive []byte) (map[string]string, []Screen, error) {
	t.Helper()
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "upload.zip"), string(archive))
	screens, err := InspectZip(path, settings)
	if err != nil {
		return nil, nil, err
	}
	dest := filepath.Join(dir, "src")
	if err := ExtractZip(path, dest); err != nil {
		return nil, screens, err
	}
	extracted := map[string]string{}
	err = filepath.WalkDir(dest, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		relative, _ := filepath.Rel(dest, path)
		extracted[filepath.ToSlash(relative)] = string(content)
		return err
	})
	return extracted, screens, err
}

func expectRejected(t *testing.T, what string, err error, message string) {
	t.Helper()
	var rejected *RejectedError
	if !errors.As(err, &rejected) || !strings.Contains(rejected.Message, message) {
		t.Errorf("%s: error %v, want a rejection with %q", what, err, message)
	}
}

func TestZipRejections(t *testing.T) {
	symlink := zip.FileHeader{Name: "link"}
	symlink.SetMode(os.ModeSymlink | 0o777)
	index := named("index.html", "home")
	settings := newSettings(t)
	for name, test := range map[string]struct {
		archive []byte
		message string
	}{
		"not a zip":           {[]byte("plain text"), corruptedZip},
		"empty file":          {nil, corruptedZip},
		"no index":            {pack(t, named("sub/index.html", "")), NoIndex},
		"parent folder":       {pack(t, index, named("../evil", "")), "Disallowed path in the zip: ../evil"},
		"inner parent folder": {pack(t, index, named("a/../../evil", "")), "Disallowed path"},
		"absolute path":       {pack(t, index, named("/evil", "")), "Disallowed path"},
		"backslash parent":    {pack(t, index, named(`a\..\..\evil`, "")), `Disallowed path in the zip: a\..\..\evil`},
		"backslash absolute":  {pack(t, index, named(`\evil`, "")), "Disallowed path"},
		"network path":        {pack(t, index, named(`\\server\share\evil`, "")), "Disallowed path"},
		"symbolic link":       {pack(t, index, item{symlink, "/etc/passwd"}), "Symbolic links are not allowed: link"},
	} {
		_, _, err := upload(t, settings, test.archive)
		expectRejected(t, name, err, test.message)
	}
}

func TestZipLimits(t *testing.T) {
	archive := pack(t, named("index.html", "12345"), named("a.txt", "12345"))
	for name, test := range map[string]struct {
		change  func(settings *config.Settings)
		message string
	}{
		"archive size": {func(s *config.Settings) { s.MaxZipBytes = int64(len(archive)) - 1 }, "Zip size limit exceeded."},
		"entries":      {func(s *config.Settings) { s.MaxEntries = 1 }, "Too many entries in the zip."},
		"single file":  {func(s *config.Settings) { s.MaxEntryBytes = 4 }, "Single file size limit exceeded: index.html"},
		"total size":   {func(s *config.Settings) { s.MaxTotalBytes = 9 }, "Total extracted size limit exceeded."},
	} {
		settings := newSettings(t)
		test.change(settings)
		_, _, err := upload(t, settings, archive)
		expectRejected(t, name, err, test.message)
	}
	settings := newSettings(t)
	settings.MaxZipBytes, settings.MaxEntries = int64(len(archive)), 2
	settings.MaxEntryBytes, settings.MaxTotalBytes = 5, 10
	if _, _, err := upload(t, settings, archive); err != nil {
		t.Errorf("an archive at every limit: %v", err)
	}
}

func TestContentBeyondTheSizeInTheHeaderIsRefused(t *testing.T) {
	const declared = 10
	content := strings.Repeat("0", 1<<20)
	for name, method := range map[string]uint16{"deflated": zip.Deflate, "stored": zip.Store} {
		archive := pack(t, named("index.html", "home"),
			item{zip.FileHeader{Name: "bomb.txt", Method: method}, content})
		// The central directory follows the data; its entry for the bomb is the
		// last one, with the size at offset 24.
		entry := bytes.LastIndex(archive, []byte("PK\x01\x02"))
		binary.LittleEndian.PutUint32(archive[entry+24:], declared)

		settings := newSettings(t)
		settings.MaxEntryBytes, settings.MaxTotalBytes = 100, 100
		dir := t.TempDir()
		path := write(t, filepath.Join(dir, "upload.zip"), string(archive))
		if _, err := InspectZip(path, settings); err != nil {
			t.Fatalf("%s: the header alone must pass: %v", name, err)
		}
		dest := filepath.Join(dir, "src")
		expectRejected(t, name, ExtractZip(path, dest), corruptedZip)
		if info, err := os.Stat(filepath.Join(dest, "bomb.txt")); err == nil && info.Size() > declared {
			t.Errorf("%s: %d bytes were written", name, info.Size())
		}
	}
}

func TestBackslashesSeparateFolders(t *testing.T) {
	got, screens, err := upload(t, newSettings(t), pack(t,
		named("screens.json", `{"screens":[{"key":"a","tag":" A ","entry":"a\\index.html"}]}`),
		named(`a\index.html`, "page"), named(`a\img\`, ""), named(`a\img\x.svg`, "image")))
	want := map[string]string{"a/index.html": "page", "a/img/x.svg": "image"}
	delete(got, "screens.json")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v, %v", got, err)
	}
	if !reflect.DeepEqual(screens, []Screen{{"a", "A", "a/index.html"}}) {
		t.Errorf("screens %v", screens)
	}
}

func TestEntryNamesAreDecodedLikePython(t *testing.T) {
	// "\ud55c" in cp949 and in UTF-8.
	const cp949, hangul = "\xc7\xd1", "\ud55c"
	unicodePath := func(plain, name string) []byte {
		field := []byte{1}
		field = binary.LittleEndian.AppendUint32(field, crc32.ChecksumIEEE([]byte(plain)))
		field = append(field, name...)
		extra := binary.LittleEndian.AppendUint16(nil, unicodePathField)
		return append(binary.LittleEndian.AppendUint16(extra, uint16(len(field))), field...)
	}
	for name, test := range map[string]struct {
		header zip.FileHeader
		want   string
	}{
		"marked as UTF-8":     {zip.FileHeader{Name: hangul + ".txt"}, hangul + ".txt"},
		"cp949 bytes":         {zip.FileHeader{Name: cp949 + ".txt", NonUTF8: true}, "\u255f\u2564.txt"},
		"unmarked UTF-8":      {zip.FileHeader{Name: hangul + ".txt", NonUTF8: true}, "\u03c6\u00f2\u00a3.txt"},
		"Unicode Path field":  {zip.FileHeader{Name: cp949, NonUTF8: true, Extra: unicodePath(cp949, hangul)}, hangul},
		"outdated path field": {zip.FileHeader{Name: cp949, NonUTF8: true, Extra: unicodePath("old", hangul)}, "\u255f\u2564"},
		"NUL ends the name":   {zip.FileHeader{Name: "a.txt\x00.exe"}, "a.txt"},
	} {
		got, _, err := upload(t, newSettings(t), pack(t, named("index.html", "home"), item{test.header, "x"}))
		if err != nil || got[test.want] != "x" || len(got) != 2 {
			t.Errorf("%s: %q, %v, want %q", name, got, err, test.want)
		}
	}
	hidden := zip.FileHeader{Name: "good", NonUTF8: true, Extra: unicodePath("good", "../evil")}
	_, _, err := upload(t, newSettings(t), pack(t, named("index.html", ""), item{hidden, "x"}))
	expectRejected(t, "parent folder in the Unicode Path field", err, "Disallowed path")
}

func TestLocalPathOnWindows(t *testing.T) {
	for _, name := range []string{
		"C:/evil", `C:\evil`, "c:evil", "CON", "a/nul", "a/NUL.txt", "aux .html", "com1", "LPT\u00b9.txt", "conin$",
		"/evil", `\\?\C:\evil`, "../evil", `..\evil`,
	} {
		if path, ok := localPath(name, true); ok {
			t.Errorf("%q became %q", name, path)
		}
	}
	for name, want := range map[string]string{
		"a/b.html": "a/b.html", `a\b.html`: "a/b.html", "./a//b.": "a/b", "a?b/c:d": "a_b/c_d",
		"console.js": "console.js", "com10.txt": "com10.txt", "a/.. /b": "a/b",
	} {
		if path, ok := localPath(name, true); !ok || path != want {
			t.Errorf("%q became %q, %v, want %q", name, path, ok, want)
		}
	}
	if path, ok := localPath("aux/C:/a?.txt", false); !ok || path != "aux/C:/a?.txt" {
		t.Errorf("another system: %q, %v", path, ok)
	}
}

func TestManifestRejections(t *testing.T) {
	const entry = `{"key":"a","tag":"A","entry":"a.html"}`
	for text, message := range map[string]string{
		`{`:                           "screens.json is not valid JSON: ",
		"\xff":                        "screens.json must be UTF-8.",
		`[]`:                          "screens.json must be an object with a 'screens' array.",
		`{"Screens":[` + entry + `]}`: "screens.json must be an object with a 'screens' array.",
		`{"screens":[]}`:              "screens.json must declare at least one screen.",
		`{"screens":["a"]}`:           "Each screens.json entry must be an object.",
		`{"screens":[{"key":"A"}]}`:   "Invalid screen key: 'A'",
		`{"screens":[{}]}`:            "Invalid screen key: None",
		`{"screens":[{"key":"a"}]}`:   "Screen 'a' is missing a tag.",
		`{"screens":[` + entry + `,` + entry + `]}`:                   "Duplicate screen key: a",
		`{"screens":[{"key":"a","tag":"A","entry":"/a"}]}`:            "Screen 'a' has an invalid entry path.",
		`{"screens":[{"key":"a","tag":"A","entry":"b/../a"}]}`:        "Screen 'a' has an invalid entry path.",
		`{"screens":[{"key":"a","tag":"A","entry":"missing.html"}]}`:  "screens.json entry not found in the zip: missing.html",
		`{"screens":[` + strings.Repeat(entry+",", 64) + entry + `]}`: "Too many screens declared in screens.json.",
	} {
		_, _, err := upload(t, newSettings(t), pack(t, named("screens.json", text), named("a.html", "")))
		expectRejected(t, text, err, message)
	}
}

func TestResolveAssetStaysInTheSourceFolder(t *testing.T) {
	settings := newSettings(t)
	source := VersionSrcDir(settings, "deck", 1)
	write(t, filepath.Join(source, "index.html"), "home")
	write(t, filepath.Join(source, "sub", "index.html"), "sub")
	write(t, filepath.Join(source, "empty", "a.txt"), "a")
	write(t, VersionThumbPath(settings, "deck", 1), "png")
	if err := os.Symlink(VersionThumbPath(settings, "deck", 1), filepath.Join(source, "link.png")); err != nil {
		t.Logf("without a symbolic link: %v", err)
	}
	for path, want := range map[string]string{
		"": "home", "index.html": "home", "sub": "sub", "sub/": "sub", "sub/../index.html": "home", "empty/a.txt": "a",
	} {
		target, ok := ResolveAsset(settings, "deck", 1, path)
		content, err := os.ReadFile(target)
		if !ok || err != nil || string(content) != want {
			t.Errorf("%q: %q, %v", path, content, err)
		}
	}
	for _, path := range []string{"missing", "empty", "../thumb.png", "sub/../../thumb.png", "/index.html", "link.png", "a\x00b"} {
		if target, ok := ResolveAsset(settings, "deck", 1, path); ok {
			t.Errorf("%q resolved to %s", path, target)
		}
	}
	if _, ok := ResolveAsset(settings, "deck", 2, ""); ok {
		t.Error("a missing version has files")
	}
}

func TestPublishReplacesTheFinalFolder(t *testing.T) {
	settings := newSettings(t)
	temporary := filepath.Join(settings.TmpDir(), "work")
	write(t, filepath.Join(temporary, "src", "index.html"), "new")
	write(t, filepath.Join(VersionSrcDir(settings, "deck", 1), "old.html"), "old")
	if err := Publish(temporary, VersionDir(settings, "deck", 1)); err != nil {
		t.Fatal(err)
	}
	entries, ok := ListVersionFiles(settings, "deck", 1)
	if !ok || !reflect.DeepEqual(entries, []Entry{{"index.html", 3}}) {
		t.Errorf("%v, %v", entries, ok)
	}
	if _, err := os.Stat(temporary); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary folder is still there: %v", err)
	}
}

func TestLegacyFoldersBecomeVersion1Once(t *testing.T) {
	settings := newSettings(t)
	legacy := DeckDir(settings, "legacy")
	write(t, filepath.Join(legacy, "src", "a", "index.html"), "old")
	write(t, filepath.Join(legacy, "thumb.png"), "png")
	write(t, filepath.Join(DeckDir(settings, "plain"), "src", "index.html"), "no thumbnail")
	write(t, filepath.Join(VersionSrcDir(settings, "current", 2), "index.html"), "v2")
	write(t, filepath.Join(DeckDir(settings, "current"), "src", "index.html"), "left alone")
	write(t, filepath.Join(settings.DecksDir(), "note.txt"), "not a deck")

	for _, want := range []int{2, 0} {
		if moved, err := MigrateLegacyLayout(settings); moved != want || err != nil {
			t.Fatalf("moved %d, %v, want %d", moved, err, want)
		}
	}
	for path, want := range map[string]string{
		filepath.Join(VersionSrcDir(settings, "legacy", 1), "a", "index.html"): "old",
		VersionThumbPath(settings, "legacy", 1):                                "png",
		filepath.Join(VersionSrcDir(settings, "plain", 1), "index.html"):       "no thumbnail",
		filepath.Join(VersionSrcDir(settings, "current", 2), "index.html"):     "v2",
		filepath.Join(DeckDir(settings, "current"), "src", "index.html"):       "left alone",
	} {
		if content, err := os.ReadFile(path); err != nil || string(content) != want {
			t.Errorf("%s: %q, %v", path, content, err)
		}
	}
	if _, err := os.Stat(filepath.Join(legacy, "src")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old folder is still there: %v", err)
	}
}

// blockRemoval keeps the file and its folder from being moved or removed until
// the returned function runs. The rest of the folder tree can still be removed.
func blockRemoval(t *testing.T, path string) func() {
	t.Helper()
	// An open file does this on Windows, a read-only folder elsewhere.
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Dir(path)
	if err := os.Chmod(folder, 0o555); err != nil {
		t.Fatal(err)
	}
	release := func() {
		file.Close()
		os.Chmod(folder, 0o777)
	}
	t.Cleanup(release)
	return release
}

func TestLegacyCopySurvivesWhenTheOldFolderCannotBeRemoved(t *testing.T) {
	settings := newSettings(t)
	source := filepath.Join(DeckDir(settings, "legacy"), "src")
	write(t, filepath.Join(source, "a", "page.html"), "page")
	write(t, filepath.Join(source, "index.html"), "home")
	write(t, filepath.Join(DeckDir(settings, "legacy"), "thumb.png"), "png")
	release := blockRemoval(t, filepath.Join(source, "index.html"))

	check := func(want int) {
		t.Helper()
		if moved, err := MigrateLegacyLayout(settings); moved != want || err != nil {
			t.Fatalf("moved %d, %v, want %d", moved, err, want)
		}
		entries, ok := ListVersionFiles(settings, "legacy", 1)
		if !ok || !reflect.DeepEqual(entries, []Entry{{"a/page.html", 4}, {"index.html", 4}}) {
			t.Errorf("version 1 has %v, %v", entries, ok)
		}
		if !IsFile(VersionThumbPath(settings, "legacy", 1)) {
			t.Error("version 1 has no thumbnail")
		}
	}
	check(1)
	if !IsFile(filepath.Join(source, "index.html")) {
		t.Skip("this user can remove the old folder anyway")
	}
	if IsFile(filepath.Join(source, "a", "page.html")) {
		t.Error("the old folder is complete, so this does not test a partial removal")
	}
	// The next start must not take what is left for the deck.
	release()
	check(0)
}

func TestFailedLegacyCopyKeepsTheOldFolder(t *testing.T) {
	settings := newSettings(t)
	source := filepath.Join(DeckDir(settings, "legacy"), "src")
	write(t, filepath.Join(source, "a.html"), "a")
	secret := write(t, filepath.Join(source, "index.html"), "home")
	release := blockRemoval(t, secret)
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}
	if file, err := os.Open(secret); err == nil {
		file.Close()
		t.Skip("this user can read the file anyway")
	}

	if moved, err := MigrateLegacyLayout(settings); moved != 0 || err == nil {
		t.Fatalf("moved %d, %v", moved, err)
	}
	if !IsFile(filepath.Join(source, "a.html")) || !IsFile(secret) {
		t.Error("the old folder lost files")
	}
	if _, err := os.Stat(VersionsDir(settings, "legacy")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the incomplete copy is still there: %v", err)
	}

	release()
	if err := os.Chmod(secret, 0o666); err != nil {
		t.Fatal(err)
	}
	if moved, err := MigrateLegacyLayout(settings); moved != 1 || err != nil {
		t.Fatalf("moved %d, %v", moved, err)
	}
	if entries, ok := ListVersionFiles(settings, "legacy", 1); !ok || len(entries) != 2 {
		t.Errorf("version 1 has %v, %v", entries, ok)
	}
}
