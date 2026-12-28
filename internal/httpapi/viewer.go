package httpapi

import (
	"fmt"
	"net/http"

	"mirageglass/internal/files"
)

// The version routes come first, so a path segment that starts with "v" is
// always read as a version.
func (s *Server) registerViewer() {
	s.Handle(http.MethodGet, "/v/{deck_id}", s.redirectToViewer)
	s.Handle(http.MethodGet, "/v/{deck_id}/v{version_no}", s.redirectToVersionViewer)
	s.Handle(http.MethodGet, "/v/{deck_id}/v{version_no}/{asset_path:path}", s.viewVersionAsset)
	s.Handle(http.MethodGet, "/v/{deck_id}/{asset_path:path}", s.viewAsset)
	s.Handle(http.MethodGet, "/thumbs/{deck_id}.png", s.viewThumb)
}

// The viewer root always ends with a slash, so relative asset paths work.
func (s *Server) redirectToViewer(w http.ResponseWriter, r *http.Request) error {
	writeRedirect(w, "/v/"+r.PathValue("deck_id")+"/")
	return nil
}

func (s *Server) redirectToVersionViewer(w http.ResponseWriter, r *http.Request) error {
	versionNo, err := pathInt(r, "version_no")
	if err != nil {
		return err
	}
	writeRedirect(w, versionRoot(r.PathValue("deck_id"), versionNo))
	return nil
}

func versionRoot(deckID string, versionNo int64) string {
	return fmt.Sprintf("/v/%s/v%d/", deckID, versionNo)
}

func (s *Server) viewVersionAsset(w http.ResponseWriter, r *http.Request) error {
	versionNo, err := pathInt(r, "version_no")
	if err != nil {
		return err
	}
	deckID := r.PathValue("deck_id")
	if _, err := s.readVersion(deckID, &versionNo); err != nil {
		return err
	}
	return s.serveVersion(w, r, deckID, versionNo, versionRoot(deckID, versionNo))
}

// activeVersion returns the version the shared links serve.
func (s *Server) activeVersion(deckID string) (int64, error) {
	deck, err := s.requireDeck(deckID)
	if err != nil {
		return 0, err
	}
	active := readyVersion(deck)
	if active == nil {
		return 0, fail(http.StatusNotFound, "not found")
	}
	return *active, nil
}

func (s *Server) viewAsset(w http.ResponseWriter, r *http.Request) error {
	deckID := r.PathValue("deck_id")
	active, err := s.activeVersion(deckID)
	if err != nil {
		return err
	}
	return s.serveVersion(w, r, deckID, active, "/v/"+deckID+"/")
}

// serveVersion sends a file of a version. The root of a version without a root
// index.html redirects to the first screen of its manifest.
func (s *Server) serveVersion(w http.ResponseWriter, r *http.Request, deckID string, versionNo int64, rootURL string) error {
	assetPath := r.PathValue("asset_path")
	if target, ok := files.ResolveAsset(s.settings, deckID, versionNo, assetPath); ok {
		return serveFile(w, r, target, "")
	}
	if assetPath == "" {
		version, err := s.store.GetVersion(deckID, versionNo)
		if err != nil {
			return err
		}
		if version != nil && version.ScreensJSON != nil {
			screens, err := screensOf(version, "")
			if err != nil {
				return err
			}
			writeRedirect(w, rootURL+viewerPath(screens[0].Entry))
			return nil
		}
	}
	return fail(http.StatusNotFound, "not found")
}

func (s *Server) viewThumb(w http.ResponseWriter, r *http.Request) error {
	deckID := r.PathValue("deck_id")
	active, err := s.activeVersion(deckID)
	if err != nil {
		return err
	}
	return serveFile(w, r, files.VersionThumbPath(s.settings, deckID, active), "image/png")
}
