package files

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"mirageglass/internal/config"
)

const (
	maxScreens = 64

	utf8NameFlag     = 0x800
	unicodePathField = 0x7075
	bzip2Method      = 12
	symlinkType      = 0xA

	corruptedZip = "Not a zip file, or the archive is corrupted."
)

// NoIndex is the rejection of an archive without an entry page.
const NoIndex = "No index.html at the zip root."

// RejectedError is an upload the client has to correct.
type RejectedError struct{ Message string }

func (e *RejectedError) Error() string { return e.Message }

func reject(format string, args ...any) error {
	return &RejectedError{fmt.Sprintf(format, args...)}
}

// Screen is one entry of a screens.json manifest.
type Screen struct {
	Key   string `json:"key"`
	Tag   string `json:"tag"`
	Entry string `json:"entry"`
}

func openZip(zipPath string) (*zip.ReadCloser, error) {
	archive, err := zip.OpenReader(zipPath)
	switch {
	case err == nil:
	case errors.Is(err, zip.ErrInsecurePath) && archive != nil:
		// Every name is checked below.
	case errors.Is(err, zip.ErrFormat), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return nil, reject(corruptedZip)
	default:
		return nil, err
	}
	archive.RegisterDecompressor(bzip2Method, func(source io.Reader) io.ReadCloser {
		return io.NopCloser(bzip2.NewReader(source))
	})
	return archive, nil
}

// entryName decodes the name of an entry the way Python's zipfile does: UTF-8
// when marked, cp437 otherwise, unless a Unicode Path field gives the name. A
// name ends at its first NUL.
func entryName(file *zip.File) (string, error) {
	name := file.Name
	if file.Flags&utf8NameFlag == 0 {
		decoded, err := charmap.CodePage437.NewDecoder().String(name)
		if err != nil {
			return "", err
		}
		name = decoded
	}
	for extra := file.Extra; len(extra) >= 4; {
		kind, size := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		extra = extra[4:]
		if size > len(extra) {
			break
		}
		// The field holds a version, the CRC of the plain name and the name.
		if field := extra[:size]; kind == unicodePathField && size > 5 && field[0] == 1 &&
			binary.LittleEndian.Uint32(field[1:]) == crc32.ChecksumIEEE([]byte(file.Name)) {
			name = string(field[5:])
		}
		extra = extra[size:]
	}
	if !utf8.ValidString(name) {
		return "", reject(corruptedZip)
	}
	name, _, _ = strings.Cut(name, "\x00")
	return name, nil
}

var (
	driveRE         = regexp.MustCompile(`\A[A-Za-z]:`)
	windowsDeviceRE = regexp.MustCompile(`(?i)\A(?:CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|(?:COM|LPT)[0-9¹²³]) *(?:\.|\z)`)
	windowsIllegal  = strings.NewReplacer(":", "_", "<", "_", ">", "_", "|", "_", `"`, "_", "?", "_", "*", "_")
)

// localPath turns the name of an entry into a slash-separated path below the
// folder it is extracted to, or returns false if the name could leave it. A
// backslash separates folders like a slash, whichever system runs the server.
// The path of an entry such as "./" is empty.
func localPath(name string, windows bool) (string, bool) {
	name = strings.ReplaceAll(name, `\`, "/")
	if strings.HasPrefix(name, "/") || (windows && driveRE.MatchString(name)) {
		return "", false
	}
	var parts []string
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", false
		}
		if windows {
			// Windows ignores trailing dots and spaces, and it opens a device
			// for a reserved name in any folder.
			part = strings.TrimRight(windowsIllegal.Replace(part), " .")
			if windowsDeviceRE.MatchString(part) {
				return "", false
			}
		}
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "/"), true
}

// archiveEntry is an entry whose name has been checked.
type archiveEntry struct {
	file *zip.File
	// original is the name for messages, name has forward slashes only, and
	// path is where the entry is extracted.
	original, name, path string
	isDir                bool
}

func checkEntry(file *zip.File) (archiveEntry, error) {
	original, err := entryName(file)
	if err != nil {
		return archiveEntry{}, err
	}
	name := strings.ReplaceAll(original, `\`, "/")
	path, ok := localPath(original, runtime.GOOS == "windows")
	isDir := strings.HasSuffix(name, "/")
	if !ok || (path == "" && !isDir) {
		return archiveEntry{}, reject("Disallowed path in the zip: %s", original)
	}
	if file.ExternalAttrs>>28 == symlinkType {
		return archiveEntry{}, reject("Symbolic links are not allowed: %s", original)
	}
	return archiveEntry{file, original, name, path, isDir}, nil
}

// InspectZip checks an archive before extraction. It returns the screens of its
// manifest, or nil for an archive with a single index.html.
func InspectZip(zipPath string, settings *config.Settings) ([]Screen, error) {
	info, err := os.Stat(zipPath)
	if err != nil {
		return nil, err
	}
	if info.Size() > settings.MaxZipBytes {
		return nil, reject("Zip size limit exceeded.")
	}
	archive, err := openZip(zipPath)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	if int64(len(archive.File)) > settings.MaxEntries {
		return nil, reject("Too many entries in the zip.")
	}

	var total uint64
	var manifest *zip.File
	names := map[string]bool{}
	for _, file := range archive.File {
		entry, err := checkEntry(file)
		if err != nil {
			return nil, err
		}
		if entry.isDir {
			continue
		}
		if file.UncompressedSize64 > uint64(max(0, settings.MaxEntryBytes)) {
			return nil, reject("Single file size limit exceeded: %s", entry.original)
		}
		total += file.UncompressedSize64
		if total > uint64(max(0, settings.MaxTotalBytes)) {
			return nil, reject("Total extracted size limit exceeded.")
		}
		names[entry.name] = true
		if entry.name == "screens.json" {
			manifest = file
		}
	}

	if manifest == nil {
		if !names["index.html"] {
			return nil, reject(NoIndex)
		}
		return nil, nil
	}
	var raw bytes.Buffer
	if err := unpack(manifest, &raw); err != nil {
		return nil, err
	}
	screens, err := parseManifest(raw.Bytes())
	if err != nil {
		return nil, err
	}
	for _, screen := range screens {
		if !names[screen.Entry] {
			return nil, reject("screens.json entry not found in the zip: %s", screen.Entry)
		}
	}
	return screens, nil
}

// unpack writes the content of an entry. The limits were checked against the
// size in the header, so content beyond that size is refused.
func unpack(file *zip.File, target io.Writer) error {
	content, err := file.Open()
	if err != nil {
		return err
	}
	defer content.Close()
	// archive/zip reports ErrFormat once the content passes the header's size.
	_, err = io.Copy(target, content)
	if errors.Is(err, zip.ErrFormat) {
		return reject(corruptedZip)
	}
	return err
}

// ExtractZip extracts an archive that InspectZip accepted. The names are checked
// once more, and os.Root keeps every write inside dest.
func ExtractZip(zipPath, dest string) error {
	archive, err := openZip(zipPath)
	if err != nil {
		return err
	}
	defer archive.Close()
	if err := os.MkdirAll(dest, 0o777); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, file := range archive.File {
		entry, err := checkEntry(file)
		if err != nil {
			return err
		}
		if err := extractEntry(root, entry); err != nil {
			return err
		}
	}
	return nil
}

func extractEntry(root *os.Root, entry archiveEntry) error {
	if entry.path == "" {
		return nil
	}
	path := filepath.FromSlash(entry.path)
	if entry.isDir {
		return root.MkdirAll(path, 0o777)
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := root.MkdirAll(dir, 0o777); err != nil {
			return err
		}
	}
	target, err := root.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(unpack(entry.file, target), target.Close())
}

var screenKeyRE = regexp.MustCompile(`\A[a-z0-9][a-z0-9_-]{0,63}\z`)

func parseManifest(raw []byte) ([]Screen, error) {
	if !utf8.Valid(raw) {
		return nil, reject("screens.json must be UTF-8.")
	}
	// Generic values, because struct fields would also match other letter cases.
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, reject("screens.json is not valid JSON: %v", err)
	}
	object, _ := data.(map[string]any)
	items, ok := object["screens"].([]any)
	if !ok {
		return nil, reject("screens.json must be an object with a 'screens' array.")
	}
	if len(items) == 0 {
		return nil, reject("screens.json must declare at least one screen.")
	}
	if len(items) > maxScreens {
		return nil, reject("Too many screens declared in screens.json.")
	}

	seen := map[string]bool{}
	screens := make([]Screen, 0, len(items))
	for _, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, reject("Each screens.json entry must be an object.")
		}
		key, ok := fields["key"].(string)
		if !ok || !screenKeyRE.MatchString(key) {
			return nil, reject("Invalid screen key: %s", quoted(fields["key"]))
		}
		if seen[key] {
			return nil, reject("Duplicate screen key: %s", key)
		}
		seen[key] = true
		tag, _ := fields["tag"].(string)
		if tag = strings.TrimSpace(tag); tag == "" {
			return nil, reject("Screen '%s' is missing a tag.", key)
		}
		entry, _ := fields["entry"].(string)
		entry = strings.ReplaceAll(entry, `\`, "/")
		if entry == "" || strings.HasPrefix(entry, "/") || slices.Contains(strings.Split(entry, "/"), "..") {
			return nil, reject("Screen '%s' has an invalid entry path.", key)
		}
		screens = append(screens, Screen{Key: key, Tag: tag, Entry: entry})
	}
	return screens, nil
}

// quoted shows a manifest value in the notation of the existing messages.
func quoted(value any) string {
	switch value := value.(type) {
	case nil:
		return "None"
	case string:
		return "'" + value + "'"
	}
	return fmt.Sprint(value)
}
