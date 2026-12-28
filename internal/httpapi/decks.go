package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"unicode"
	"unicode/utf8"

	"mirageglass/internal/config"
	"mirageglass/internal/files"
	"mirageglass/internal/store"
)

const (
	noteMaxLength = 4000

	formMaxParts     = 1000
	formMaxFieldSize = 1 << 20
)

func (s *Server) registerDecks() {
	const version = "/api/v1/decks/{deck_id}/versions/{version_no}"
	s.Handle(http.MethodPost, "/api/v1/decks", s.Managed(s.createDeck))
	s.Handle(http.MethodPost, "/api/v1/decks/{deck_id}/versions", s.Managed(s.addVersion))
	s.Handle(http.MethodPatch, version, s.ManagedJSON(s.updateVersionNote))
	s.Handle(http.MethodPost, version+"/activate", s.Managed(s.activateVersion))
	s.Handle(http.MethodGet, "/api/v1/decks", s.listDecks)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}", s.getDeck)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}/versions", s.listVersions)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}/screens", s.listScreens)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}/screens/{screen_key}/versions", s.listScreenVersions)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}/download", s.downloadDeck)
	s.Handle(http.MethodGet, "/api/v1/decks/{deck_id}/files", s.listDeckFiles)
	s.Handle(http.MethodDelete, "/api/v1/decks/{deck_id}", s.Managed(s.deleteDeck))
}

// --- lookups -----------------------------------------------------------------

func (s *Server) requireDeck(deckID string) (*store.Deck, error) {
	deck, err := s.store.GetDeck(deckID)
	if err == nil && deck == nil {
		err = fail(http.StatusNotFound, "not found")
	}
	return deck, err
}

func (s *Server) requireVersion(deckID string, versionNo int64) (*store.Version, error) {
	version, err := s.store.GetVersion(deckID, versionNo)
	switch {
	case err != nil:
		return nil, err
	case version == nil:
		return nil, fail(http.StatusNotFound, "version not found")
	case version.Status != store.StatusReady:
		return nil, fail(http.StatusConflict, "version is not ready")
	}
	return version, nil
}

// readVersion picks the ready version a read targets; nil means the active one.
func (s *Server) readVersion(deckID string, requested *int64) (int64, error) {
	deck, err := s.requireDeck(deckID)
	if err != nil {
		return 0, err
	}
	if requested == nil {
		if active := readyVersion(deck); active != nil {
			return *active, nil
		}
		return 0, fail(http.StatusConflict, "deck is not ready")
	}
	version, err := s.requireVersion(deckID, *requested)
	if err != nil {
		return 0, err
	}
	return version.VersionNo, nil
}

// readyVersion returns the active version, or nil if the deck has no ready one.
func readyVersion(deck *store.Deck) *int64 {
	if deck.ActiveStatus == nil || *deck.ActiveStatus != store.StatusReady {
		return nil
	}
	return deck.ActiveVersion
}

func (s *Server) writeDeck(w http.ResponseWriter, status int, deckID string) error {
	deck, err := s.requireDeck(deckID)
	if err != nil {
		return err
	}
	return writeJSON(w, status, deck.ToPublic())
}

// --- upload form ---------------------------------------------------------------

// uploadForm is a multipart upload whose archive is already on disk.
type uploadForm struct {
	// dir is a folder in storage/tmp that belongs to this request.
	dir string
	// isFile tells file parts from text parts. The last part of a name wins.
	isFile map[string]bool
	text   map[string]string
}

func (f *uploadForm) archive() string { return filepath.Join(f.dir, "upload.zip") }

// readUpload stores the archive in a temporary folder, never in memory. The
// caller removes the folder with discard.
func (s *Server) readUpload(r *http.Request) (*uploadForm, error) {
	if err := os.MkdirAll(s.settings.TmpDir(), 0o777); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(s.settings.TmpDir(), "upload_*")
	if err != nil {
		return nil, err
	}
	form := &uploadForm{dir: dir, isFile: map[string]bool{}, text: map[string]string{}}
	if err := form.read(r, s.settings.MaxZipBytes); err != nil {
		form.discard()
		return nil, err
	}
	return form, nil
}

func (f *uploadForm) discard() {
	if err := os.RemoveAll(f.dir); err != nil {
		log.Printf("Could not remove %s: %v", f.dir, err)
	}
}

func (f *uploadForm) read(r *http.Request, maxZipBytes int64) error {
	mediaType, parameters, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "multipart/form-data" {
		// Such a request has no file and fails validation. A URL-encoded one may
		// still have the other fields.
		if r.ParseForm() == nil {
			for name, values := range r.PostForm {
				f.isFile[name], f.text[name] = false, values[len(values)-1]
			}
		}
		return nil
	}
	if parameters["boundary"] == "" {
		return fail(http.StatusBadRequest, "Missing boundary in multipart.")
	}
	reader := multipart.NewReader(r.Body, parameters["boundary"])
	fileCount, textCount := 0, 0
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return invalidMultipart(err)
		}
		_, disposition, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name, named := disposition["name"]
		if !named {
			return fail(http.StatusBadRequest, `The Content-Disposition header field "name" must be provided.`)
		}
		_, isFile := disposition["filename"]
		if isFile {
			if fileCount++; fileCount > formMaxParts {
				return fail(http.StatusBadRequest,
					fmt.Sprintf("Too many files. Maximum number of files is %d.", formMaxParts))
			}
			err = f.readFile(name, part, maxZipBytes)
		} else {
			if textCount++; textCount > formMaxParts {
				return fail(http.StatusBadRequest,
					fmt.Sprintf("Too many fields. Maximum number of fields is %d.", formMaxParts))
			}
			err = f.readText(name, part)
		}
		if err != nil {
			return err
		}
		f.isFile[name] = isFile
	}
}

// readFile keeps one byte more than the limit, which is enough for the archive
// check to refuse the file, and reads past the rest.
func (f *uploadForm) readFile(name string, part io.Reader, maxZipBytes int64) error {
	if name == "file" {
		target, err := os.Create(f.archive())
		if err != nil {
			return err
		}
		_, err = io.Copy(target, io.LimitReader(part, max(0, maxZipBytes)+1))
		if err := errors.Join(err, target.Close()); err != nil {
			return invalidMultipart(err)
		}
	}
	if _, err := io.Copy(io.Discard, part); err != nil {
		return invalidMultipart(err)
	}
	return nil
}

func (f *uploadForm) readText(name string, part io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(part, formMaxFieldSize+1))
	if err != nil {
		return invalidMultipart(err)
	}
	if len(data) > formMaxFieldSize {
		return fail(http.StatusBadRequest,
			fmt.Sprintf("Part exceeded maximum size of %dKB.", formMaxFieldSize/1024))
	}
	f.text[name] = decodeText(data)
	return nil
}

// decodeText falls back to Latin-1 for bytes that are not UTF-8.
func decodeText(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var text strings.Builder
	for _, char := range data {
		text.WriteRune(rune(char))
	}
	return text.String()
}

// invalidMultipart blames the client unless the disk failed.
func invalidMultipart(err error) error {
	var disk *fs.PathError
	if errors.As(err, &disk) {
		return err
	}
	return fail(http.StatusBadRequest, "Invalid multipart data.")
}

// validate reports the required fields that are missing and those of the wrong
// kind. An empty text field counts as missing.
func (f *uploadForm) validate(textFields ...string) error {
	var issues []validationIssue
	report := func(name, kind, message string, input any) {
		issue := validationIssue{
			Type: kind, Location: []any{"body", name}, Message: message, Input: input,
		}
		if kind == "value_error" {
			issue.Context = map[string]any{"error": map[string]any{}}
		}
		issues = append(issues, issue)
	}
	if isFile, present := f.isFile["file"]; !isFile {
		if !present || f.text["file"] == "" {
			report("file", "missing", "Field required", nil)
		} else {
			report("file", "value_error", "Value error, Expected UploadFile, received: <class 'str'>", f.text["file"])
		}
	}
	for _, name := range textFields {
		if f.isFile[name] {
			report(name, "string_type", "Input should be a valid string", nil)
		} else if f.text[name] == "" && name != "note" {
			report(name, "missing", "Field required", nil)
		}
	}
	if len(issues) > 0 {
		return invalid(issues...)
	}
	return nil
}

func checkNote(note string) error {
	disallowed := func(char rune) bool {
		return unicode.IsControl(char) && char != '\t' && char != '\n' && char != '\r'
	}
	if utf8.RuneCountInString(note) > noteMaxLength || strings.ContainsFunc(note, disallowed) {
		return failCode(http.StatusUnprocessableEntity, "invalid_note",
			"A note can contain up to 4000 characters and no control characters except whitespace.")
	}
	return nil
}

// --- writes ----------------------------------------------------------------------

// versionFiles removes stored files for the store. As before, a file that
// cannot be removed does not keep a deck from being deleted or replaced.
type versionFiles struct{ settings *config.Settings }

func (v versionFiles) RemoveVersion(deckID string, versionNo int64) {
	if err := files.RemoveVersion(v.settings, deckID, versionNo); err != nil {
		log.Printf("Could not remove the files of %s v%d: %v", deckID, versionNo, err)
	}
}

func (v versionFiles) RemoveDeck(deckID string) {
	if err := files.RemoveDeck(v.settings, deckID); err != nil {
		log.Printf("Could not remove the files of %s: %v", deckID, err)
	}
}

// keyHolder returns the version for which this upload is a repetition, or nil.
// A failed version does not count, because its key can be used again.
func (s *Server) keyHolder(key string) (*store.Version, error) {
	version, err := s.store.GetVersionByIdempotencyKey(key)
	if err != nil || version == nil || version.Status == store.StatusFailed {
		return nil, err
	}
	return version, nil
}

func (s *Server) createDeck(w http.ResponseWriter, r *http.Request) error {
	form, err := s.readUpload(r)
	if err != nil {
		return err
	}
	defer form.discard()
	if err := form.validate("name", "idempotency_key", "note"); err != nil {
		return err
	}
	key, note := form.text["idempotency_key"], form.text["note"]
	holder, err := s.keyHolder(key)
	if err != nil {
		return err
	}
	deckID := store.NewDeckID()
	if holder == nil {
		if err := checkNote(note); err != nil {
			return err
		}
		// Looks at the key again: another request may have taken it meanwhile.
		holder, err = s.store.ClaimDeck(deckID, form.text["name"], key, note, versionFiles{s.settings})
		if err != nil {
			return err
		}
	}
	if holder != nil {
		return s.writeDeck(w, http.StatusOK, holder.DeckID)
	}
	if err := s.processUpload(form, deckID, 1); err != nil {
		return err
	}
	return s.writeDeck(w, http.StatusCreated, deckID)
}

func (s *Server) addVersion(w http.ResponseWriter, r *http.Request) error {
	form, err := s.readUpload(r)
	if err != nil {
		return err
	}
	defer form.discard()
	if err := form.validate("idempotency_key", "note"); err != nil {
		return err
	}
	deckID := r.PathValue("deck_id")
	if _, err := s.requireDeck(deckID); err != nil {
		return err
	}
	key, note := form.text["idempotency_key"], form.text["note"]
	holder, err := s.keyHolder(key)
	if err != nil {
		return err
	}
	var versionNo int64
	if holder == nil {
		if err := checkNote(note); err != nil {
			return err
		}
		versionNo, holder, err = s.store.ClaimVersion(deckID, key, note, versionFiles{s.settings})
		if err != nil {
			return err
		}
	}
	if holder != nil {
		return s.writeDeck(w, http.StatusOK, holder.DeckID)
	}
	if err := s.processUpload(form, deckID, versionNo); err != nil {
		return err
	}
	return s.writeDeck(w, http.StatusCreated, deckID)
}

// processUpload turns the upload into the claimed version and activates it. On
// any failure the version becomes failed and the active version stays as it is:
// a failed upload must never disturb what the shared link serves.
func (s *Server) processUpload(form *uploadForm, deckID string, versionNo int64) error {
	err := s.publishUpload(form, deckID, versionNo)
	if err == nil {
		return nil
	}
	remover := versionFiles{s.settings}
	remover.RemoveVersion(deckID, versionNo)
	reason := err.Error()
	statusErr := s.store.SetVersionStatus(deckID, versionNo, store.StatusFailed, &reason)
	var missing *store.NotFoundError
	if errors.As(statusErr, &missing) {
		// The deck was deleted during the upload.
		remover.RemoveDeck(deckID)
	} else if statusErr != nil {
		log.Printf("Could not mark %s v%d as failed: %v", deckID, versionNo, statusErr)
	}
	var rejected *files.RejectedError
	if errors.As(err, &rejected) {
		return fail(http.StatusBadRequest, rejected.Message)
	}
	log.Printf("Upload processing failed: %s v%d: %v", deckID, versionNo, err)
	return fail(http.StatusInternalServerError, "Failed to process the upload.")
}

func (s *Server) publishUpload(form *uploadForm, deckID string, versionNo int64) (err error) {
	// A version must not stay in processing, where it would hold its key forever.
	defer func() {
		if reason := recover(); reason != nil {
			log.Printf("Upload processing panicked: %v\n%s", reason, debug.Stack())
			err = fmt.Errorf("%v", reason)
		}
	}()

	// 1) Validate and extract in the temporary folder.
	screens, err := files.InspectZip(form.archive(), s.settings)
	if err != nil {
		return err
	}
	source := filepath.Join(form.dir, "src")
	if err := files.ExtractZip(form.archive(), source); err != nil {
		return err
	}
	if err := os.Remove(form.archive()); err != nil {
		return err
	}
	entry := "index.html"
	var screensJSON *string
	if screens != nil {
		entry = screens[0].Entry
		data, err := encodeJSON(screens)
		if err != nil {
			return err
		}
		text := string(data)
		screensJSON = &text
	}
	page := filepath.Join(source, filepath.FromSlash(entry))
	if !files.IsFile(page) {
		return &files.RejectedError{Message: files.NoIndex}
	}

	// 2) A failed capture does not block the registration.
	hasThumb := s.capture(page, filepath.Join(form.dir, "thumb.png"), s.settings)

	// 3) Move to the final location, then mark as ready and activate.
	if err := files.Publish(form.dir, files.VersionDir(s.settings, deckID, versionNo)); err != nil {
		return err
	}
	return s.store.FinishVersion(deckID, versionNo, hasThumb, screensJSON)
}

func (s *Server) updateVersionNote(w http.ResponseWriter, r *http.Request, body *JSONBody) error {
	versionNo, err := pathInt(r, "version_no")
	var invalidPath *validationError
	if errors.As(err, &invalidPath) {
		// Problems of the path and of the body are reported together.
		body.issues = append(invalidPath.issues, body.issues...)
	}
	note := body.String("note", noteMaxLength)
	if err := body.Err(); err != nil {
		return err
	}
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	if err := checkNote(note); err != nil {
		return err
	}
	version, err := s.store.SetVersionNote(deck.ID, versionNo, note)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toPublicVersion(version, deck.ActiveVersion))
}

// activateVersion only moves the active pointer, so the history stays intact.
func (s *Server) activateVersion(w http.ResponseWriter, r *http.Request) error {
	versionNo, err := pathInt(r, "version_no")
	if err != nil {
		return err
	}
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	if _, err := s.requireVersion(deck.ID, versionNo); err != nil {
		return err
	}
	if err := s.store.SetActive(deck.ID, versionNo); err != nil {
		return err
	}
	return s.writeDeck(w, http.StatusOK, deck.ID)
}

func (s *Server) deleteDeck(w http.ResponseWriter, r *http.Request) error {
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	if err := s.store.DeleteDeck(deck.ID, versionFiles{s.settings}); err != nil {
		return err
	}
	return writeNoContent(w)
}

// --- reads -----------------------------------------------------------------------

type publicVersion struct {
	Version   int64  `json:"version"`
	Status    string `json:"status"`
	HasThumb  bool   `json:"has_thumb"`
	IsActive  bool   `json:"is_active"`
	CreatedAt string `json:"created_at"`
	Note      string `json:"note"`
}

func toPublicVersion(version *store.Version, active *int64) publicVersion {
	return publicVersion{
		Version:   version.VersionNo,
		Status:    version.Status,
		HasThumb:  version.HasThumb,
		IsActive:  active != nil && *active == version.VersionNo,
		CreatedAt: version.CreatedAt,
		Note:      version.Note,
	}
}

func (s *Server) listDecks(w http.ResponseWriter, _ *http.Request) error {
	decks, err := s.store.ListReady()
	if err != nil {
		return err
	}
	items := make([]store.PublicDeck, 0, len(decks))
	for _, deck := range decks {
		items = append(items, deck.ToPublic())
	}
	return writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getDeck(w http.ResponseWriter, r *http.Request) error {
	return s.writeDeck(w, http.StatusOK, r.PathValue("deck_id"))
}

func (s *Server) listVersions(w http.ResponseWriter, r *http.Request) error {
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	versions, err := s.store.ListVersions(deck.ID)
	if err != nil {
		return err
	}
	items := make([]publicVersion, 0, len(versions))
	for _, version := range versions {
		items = append(items, toPublicVersion(version, deck.ActiveVersion))
	}
	return writeJSON(w, http.StatusOK, struct {
		DeckID        string          `json:"deck_id"`
		ActiveVersion *int64          `json:"active_version"`
		LatestVersion *int64          `json:"latest_version"`
		Items         []publicVersion `json:"items"`
	}{deck.ID, deck.ActiveVersion, deck.LatestVersion, items})
}

// screensOf returns the screens of a version. Without a manifest it has a single
// one, named after the deck.
func screensOf(version *store.Version, deckName string) ([]files.Screen, error) {
	if version.ScreensJSON == nil || *version.ScreensJSON == "" {
		return []files.Screen{{Key: "main", Tag: deckName, Entry: "index.html"}}, nil
	}
	var screens []files.Screen
	err := json.Unmarshal([]byte(*version.ScreensJSON), &screens)
	if err == nil && len(screens) == 0 {
		err = errors.New("no screens")
	}
	if err != nil {
		return nil, fmt.Errorf("screens of %s v%d: %w", version.DeckID, version.VersionNo, err)
	}
	return screens, nil
}

// viewerPath returns the address of a screen below the viewer root.
func viewerPath(entry string) string {
	if entry == "index.html" || strings.HasSuffix(entry, "/index.html") {
		return strings.TrimSuffix(entry, "index.html")
	}
	return entry
}

func (s *Server) listScreens(w http.ResponseWriter, r *http.Request) error {
	requested, err := queryInt(r, "version")
	if err != nil {
		return err
	}
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	target, err := s.readVersion(deck.ID, requested)
	if err != nil {
		return err
	}
	version, err := s.requireVersion(deck.ID, target)
	if err != nil {
		return err
	}
	screens, err := screensOf(version, deck.Name)
	if err != nil {
		return err
	}
	type item struct {
		Key        string `json:"key"`
		Tag        string `json:"tag"`
		ViewerPath string `json:"viewer_path"`
	}
	items := make([]item, 0, len(screens))
	for _, screen := range screens {
		items = append(items, item{screen.Key, screen.Tag, viewerPath(screen.Entry)})
	}
	return writeJSON(w, http.StatusOK, struct {
		DeckID  string `json:"deck_id"`
		Version int64  `json:"version"`
		Items   []item `json:"items"`
	}{deck.ID, target, items})
}

type screenChange struct {
	Version     int64  `json:"version"`
	DeckVersion int64  `json:"deck_version"`
	CreatedAt   string `json:"created_at"`
	Note        string `json:"note"`
	IsActive    bool   `json:"is_active"`
}

// listScreenVersions derives a screen's own history from the deck versions. Only
// versions that changed the content of the screen count, numbered from 1.
func (s *Server) listScreenVersions(w http.ResponseWriter, r *http.Request) error {
	deck, err := s.requireDeck(r.PathValue("deck_id"))
	if err != nil {
		return err
	}
	screenKey := r.PathValue("screen_key")
	versions, err := s.store.ListVersions(deck.ID)
	if err != nil {
		return err
	}
	var changes []screenChange
	lastDigest := ""
	for _, version := range versions {
		if version.Status != store.StatusReady {
			continue
		}
		digest, err := s.screenDigest(version, deck.Name, screenKey)
		if err != nil {
			return err
		}
		if digest == "" || digest == lastDigest {
			continue
		}
		lastDigest = digest
		changes = append(changes, screenChange{
			Version: int64(len(changes) + 1), DeckVersion: version.VersionNo,
			CreatedAt: version.CreatedAt, Note: version.Note,
		})
	}
	if len(changes) == 0 {
		return fail(http.StatusNotFound, "screen not found")
	}

	// The active deck version may leave this screen unchanged. The screen then
	// still shows its latest change up to that version.
	var active *int64
	for index := len(changes) - 1; index >= 0 && deck.ActiveVersion != nil; index-- {
		if changes[index].DeckVersion <= *deck.ActiveVersion {
			changes[index].IsActive = true
			active = &changes[index].Version
			break
		}
	}
	return writeJSON(w, http.StatusOK, struct {
		DeckID        string         `json:"deck_id"`
		ScreenKey     string         `json:"screen_key"`
		ActiveVersion *int64         `json:"active_version"`
		LatestVersion int64          `json:"latest_version"`
		Items         []screenChange `json:"items"`
	}{deck.ID, screenKey, active, int64(len(changes)), changes})
}

// screenDigest returns "" when the version does not have the screen or its file.
func (s *Server) screenDigest(version *store.Version, deckName, screenKey string) (string, error) {
	screens, err := screensOf(version, deckName)
	if err != nil {
		return "", err
	}
	for _, screen := range screens {
		if screen.Key == screenKey {
			source := files.VersionSrcDir(s.settings, version.DeckID, version.VersionNo)
			digest, _, err := files.HashFile(filepath.Join(source, filepath.FromSlash(screen.Entry)))
			return digest, err
		}
	}
	return "", nil
}

func (s *Server) downloadDeck(w http.ResponseWriter, r *http.Request) error {
	requested, err := queryInt(r, "version")
	if err != nil {
		return err
	}
	deckID := r.PathValue("deck_id")
	target, err := s.readVersion(deckID, requested)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.settings.TmpDir(), 0o777); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(s.settings.TmpDir(), fmt.Sprintf("download_v%d_*.zip", target))
	if err != nil {
		return err
	}
	temporary.Close()
	defer os.Remove(temporary.Name())
	built, err := files.BuildVersionArchive(s.settings, deckID, target, temporary.Name())
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || (err == nil && !built) {
		return fail(http.StatusNotFound, "source files not found")
	}
	if err != nil {
		return err
	}
	filename := deckID + ".zip"
	if requested != nil {
		filename = fmt.Sprintf("%s_v%d.zip", deckID, target)
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	return serveFile(w, r, temporary.Name(), "application/zip")
}

func (s *Server) listDeckFiles(w http.ResponseWriter, r *http.Request) error {
	requested, err := queryInt(r, "version")
	if err != nil {
		return err
	}
	deckID := r.PathValue("deck_id")
	target, err := s.readVersion(deckID, requested)
	if err != nil {
		return err
	}
	items, ok := files.ListVersionFiles(s.settings, deckID, target)
	if !ok {
		return fail(http.StatusNotFound, "source files not found")
	}
	return writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
