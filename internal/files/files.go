// Package files validates uploads and manages the deck folders in storage.
//
// Uploads are checked and extracted inside storage/tmp. Only what passes moves
// to storage/decks/{id}/versions/{n}, so a failed upload leaves nothing there.
package files

import (
	"errors"
	"path/filepath"
	"strconv"

	// Decodes ZIP names that are not marked as UTF-8.
	_ "golang.org/x/text/encoding/charmap"

	"mirageglass/internal/config"
)

var errNotImplemented = errors.New("not implemented")

// RejectedError is an upload the client has to correct.
type RejectedError struct{ Message string }

func (e *RejectedError) Error() string { return e.Message }

// Screen is one entry of a screens.json manifest.
type Screen struct {
	Key   string `json:"key"`
	Tag   string `json:"tag"`
	Entry string `json:"entry"`
}

// Entry is one stored source file. Path uses forward slashes.
type Entry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// InspectZip checks an archive before extraction. It returns the screens of its
// manifest, or nil for an archive with a single index.html.
func InspectZip(zipPath string, settings *config.Settings) ([]Screen, error) {
	return nil, errNotImplemented
}

// ExtractZip extracts an archive that InspectZip accepted.
func ExtractZip(zipPath, dest string) error { return errNotImplemented }

func DeckDir(settings *config.Settings, deckID string) string {
	return filepath.Join(settings.DecksDir(), deckID)
}

func VersionsDir(settings *config.Settings, deckID string) string {
	return filepath.Join(DeckDir(settings, deckID), "versions")
}

func VersionDir(settings *config.Settings, deckID string, versionNo int64) string {
	return filepath.Join(VersionsDir(settings, deckID), strconv.FormatInt(versionNo, 10))
}

func VersionSrcDir(settings *config.Settings, deckID string, versionNo int64) string {
	return filepath.Join(VersionDir(settings, deckID, versionNo), "src")
}

func VersionThumbPath(settings *config.Settings, deckID string, versionNo int64) string {
	return filepath.Join(VersionDir(settings, deckID, versionNo), "thumb.png")
}

// HashFile returns the SHA-256 of a file in hexadecimal, or false if there is
// no such file.
func HashFile(path string) (string, bool, error) { return "", false, errNotImplemented }

// ResolveAsset returns the stored file for a viewer path, or false if there is
// none inside the version's source folder.
func ResolveAsset(settings *config.Settings, deckID string, versionNo int64, relPath string) (string, bool) {
	return "", false
}

// ListVersionFiles returns the source files of a version in path order, or
// false if its source folder is missing.
func ListVersionFiles(settings *config.Settings, deckID string, versionNo int64) ([]Entry, bool) {
	return nil, false
}

// BuildVersionArchive writes the source of a version to a new ZIP file. It
// returns false if the source folder is missing.
func BuildVersionArchive(settings *config.Settings, deckID string, versionNo int64, outPath string) (bool, error) {
	return false, errNotImplemented
}

// Publish moves a validated folder to its final location.
func Publish(tmpDir, finalDir string) error { return errNotImplemented }

func RemoveVersion(settings *config.Settings, deckID string, versionNo int64) error {
	return errNotImplemented
}

func RemoveDeck(settings *config.Settings, deckID string) error { return errNotImplemented }

// MigrateLegacyLayout moves decks/{id}/src from before versions existed to
// decks/{id}/versions/1. It runs at every start and returns how many it moved.
func MigrateLegacyLayout(settings *config.Settings) (int, error) { return 0, nil }
