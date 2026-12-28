// Package files validates uploads and manages the deck folders in storage.
//
// Uploads are checked and extracted inside storage/tmp. Only what passes moves
// to storage/decks/{id}/versions/{n}, so a failed upload leaves nothing there.
package files

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"mirageglass/internal/config"
)

// Entry is one stored source file. Path uses forward slashes.
type Entry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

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

// IsFile reports whether the path is a regular file.
func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// HashFile returns the SHA-256 of a file in hexadecimal, or false if there is
// no such file.
func HashFile(path string) (string, bool, error) {
	if !IsFile(path) {
		return "", false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(digest.Sum(nil)), true, nil
}

// inside resolves symbolic links and reports whether the result is still below
// root, which must be resolved already.
func inside(root, path string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	relative, err := filepath.Rel(root, resolved)
	return resolved, err == nil && filepath.IsLocal(relative)
}

// sourceRoot returns the resolved source folder of a version, or false if it is
// missing.
func sourceRoot(settings *config.Settings, deckID string, versionNo int64) (string, bool) {
	root, err := filepath.EvalSymlinks(VersionSrcDir(settings, deckID, versionNo))
	return root, err == nil && isDir(root)
}

// ResolveAsset returns the stored file for a viewer path, or false if there is
// none inside the version's source folder.
func ResolveAsset(settings *config.Settings, deckID string, versionNo int64, relPath string) (string, bool) {
	root, ok := sourceRoot(settings, deckID, versionNo)
	if !ok {
		return "", false
	}
	if relPath == "" {
		relPath = "index.html"
	}
	// On Windows this also refuses drive letters, streams and device names.
	local := filepath.FromSlash(relPath)
	if !filepath.IsLocal(local) {
		return "", false
	}
	target, ok := inside(root, filepath.Join(root, local))
	if ok && isDir(target) {
		target, ok = inside(root, filepath.Join(target, "index.html"))
	}
	if !ok || !IsFile(target) {
		return "", false
	}
	return target, true
}

// ListVersionFiles returns the source files of a version in path order, or
// false if its source folder is missing.
func ListVersionFiles(settings *config.Settings, deckID string, versionNo int64) ([]Entry, bool) {
	root, ok := sourceRoot(settings, deckID, versionNo)
	if !ok {
		return nil, false
	}
	entries := []Entry{}
	err := filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() {
			return err
		}
		resolved, ok := inside(root, path)
		if !ok {
			return nil
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entries = append(entries, Entry{Path: filepath.ToSlash(relative), Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, false
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return entries, true
}

// BuildVersionArchive writes the source of a version to a ZIP file. It returns
// false if the source folder is missing.
func BuildVersionArchive(settings *config.Settings, deckID string, versionNo int64, outPath string) (bool, error) {
	entries, ok := ListVersionFiles(settings, deckID, versionNo)
	if !ok {
		return false, nil
	}
	out, err := os.Create(outPath)
	if err != nil {
		return false, err
	}
	defer out.Close()
	archive := zip.NewWriter(out)
	root := VersionSrcDir(settings, deckID, versionNo)
	for _, entry := range entries {
		if err := addToArchive(archive, root, entry.Path); err != nil {
			return false, err
		}
	}
	if err := archive.Close(); err != nil {
		return false, err
	}
	return true, out.Close()
}

func addToArchive(archive *zip.Writer, root, name string) error {
	source, err := os.Open(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return err
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	header.Name, header.Method = name, zip.Deflate
	target, err := archive.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	return err
}

// Publish moves a validated folder to its final location.
func Publish(tmpDir, finalDir string) error {
	if err := os.MkdirAll(filepath.Dir(finalDir), 0o777); err != nil {
		return err
	}
	if err := os.RemoveAll(finalDir); err != nil {
		return err
	}
	return move(tmpDir, finalDir)
}

// move renames a folder. It copies when a rename is impossible, for example
// because the folders are on different volumes.
//
// After an error the source is complete and the target is gone. A complete copy
// is a success even if the source cannot be removed: part of the source may be
// gone by then, so the copy must stay.
func move(source, target string) error {
	renameErr := os.Rename(source, target)
	if renameErr == nil {
		return nil
	}
	if err := os.CopyFS(target, os.DirFS(source)); err != nil {
		return errors.Join(renameErr, err, os.RemoveAll(target))
	}
	if err := os.RemoveAll(source); err != nil {
		log.Printf("Copied %s to %s but could not remove the old folder: %v", source, target, err)
	}
	return nil
}

func RemoveVersion(settings *config.Settings, deckID string, versionNo int64) error {
	return os.RemoveAll(VersionDir(settings, deckID, versionNo))
}

func RemoveDeck(settings *config.Settings, deckID string) error {
	return os.RemoveAll(DeckDir(settings, deckID))
}

// MigrateLegacyLayout moves decks/{id}/src from before versions existed to
// decks/{id}/versions/1. It runs at every start and returns how many it moved.
// A deck that already has a versions folder is left alone.
func MigrateLegacyLayout(settings *config.Settings) (int, error) {
	decks, err := os.ReadDir(settings.DecksDir())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, deck := range decks {
		source := filepath.Join(DeckDir(settings, deck.Name()), "src")
		versions := VersionsDir(settings, deck.Name())
		if _, err := os.Stat(versions); err == nil || !isDir(source) {
			continue
		}
		if err := os.MkdirAll(VersionDir(settings, deck.Name(), 1), 0o777); err != nil {
			return moved, err
		}
		if err := move(source, VersionSrcDir(settings, deck.Name(), 1)); err != nil {
			// The source is complete. Without the empty folders the next start
			// can try again.
			return moved, errors.Join(err, os.RemoveAll(versions))
		}
		thumb := filepath.Join(DeckDir(settings, deck.Name()), "thumb.png")
		if IsFile(thumb) {
			if err := os.Rename(thumb, VersionThumbPath(settings, deck.Name(), 1)); err != nil {
				return moved, err
			}
		}
		moved++
	}
	return moved, nil
}
