package httpapi

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"mirageglass/internal/config"
)

// apiPages holds the OpenAPI document and the pages that display it. The pages
// load their viewer from a public CDN.
//
//go:embed openapi.json docs.html docs-oauth2-redirect.html redoc.html
var apiPages embed.FS

// registerHelp adds the guide for automation clients and the OpenAPI document
// with its pages. None of them needs a token: reading the instructions must not
// require one.
func (s *Server) registerHelp() {
	help := compactJSON(strings.Replace(helpDocument, "{version}", config.Version, 1))
	s.Handle(http.MethodGet, "/api/v1/help", serveBytes("application/json", help))

	spec := bytes.Replace(compactJSON(apiPage("openapi.json")),
		[]byte(`"version":"0.1.0"`), []byte(`"version":"`+config.Version+`"`), 1)
	for pattern, handler := range map[string]HandlerFunc{
		"/openapi.json":         serveBytes("application/json", spec),
		"/docs":                 serveBytes("text/html; charset=utf-8", []byte(apiPage("docs.html"))),
		"/docs/oauth2-redirect": serveBytes("text/html; charset=utf-8", []byte(apiPage("docs-oauth2-redirect.html"))),
		"/redoc":                serveBytes("text/html; charset=utf-8", []byte(apiPage("redoc.html"))),
	} {
		s.handle([]string{http.MethodGet, http.MethodHead}, pattern, handler)
	}
}

func serveBytes(contentType string, data []byte) HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		// A failed write means the client has gone.
		w.Write(data)
		return nil
	}
}

// apiPage returns an embedded file. The build guarantees that it exists.
func apiPage(name string) string {
	data, err := apiPages.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// compactJSON removes the layout of a document that is part of the program.
func compactJSON(document string) []byte {
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(document)); err != nil {
		panic(err)
	}
	return compact.Bytes()
}

// helpDocument is the response of /api/v1/help: how to authenticate, the
// recommended order of calls, every endpoint, examples and common mistakes. It
// is a promise to its readers, so a change to a route belongs here as well.
const helpDocument = `{
	"service": "MirageGlass",
	"version": "{version}",
	"summary": "One deck keeps a stable link across many versions. Each upload adds a version to a deck; the viewer, thumbnail and downloads follow the deck's active version. The entry point is a single index.html at the zip root.",
	"auth": {
		"scheme": "Bearer",
		"header": "Authorization: Bearer <MIRAGEGLASS_TOKEN>",
		"required_for": [
			"POST /api/v1/decks",
			"POST /api/v1/decks/{deck_id}/versions",
			"POST /api/v1/decks/{deck_id}/versions/{version_no}/activate",
			"DELETE /api/v1/decks/{deck_id}",
			"POST /api/v1/groups",
			"PATCH /api/v1/groups/{group_id}",
			"DELETE /api/v1/groups/{group_id}",
			"POST /api/v1/groups/{group_id}/move",
			"PATCH /api/v1/decks/{deck_id}",
			"POST /api/v1/decks/{deck_id}/move",
			"POST /api/v1/decks/move",
			"PUT /api/v1/decks/{deck_id}/favorite",
			"PUT /api/v1/decks/favorites",
			"POST /api/v1/decks/{deck_id}/visit",
			"PATCH /api/v1/decks/{deck_id}/versions/{version_no}"
		],
		"note": "Every management write accepts the configured Bearer token. The first-party browser may instead use a same-origin HttpOnly console session when enabled. Read operations, including library, versions, downloads and file manifests, need no auth."
	},
	"workflow": [
		"1) POST /api/v1/decks to register a zip as a new deck = version 1 (multipart: file, name, idempotency_key)",
		"2) POST /api/v1/decks/{id}/versions to add a new version to the same deck (multipart: file, idempotency_key); the shared /v/{id}/ link keeps working and starts serving the new version",
		"3) GET /api/v1/decks/{id}/download?version=n to retrieve a version's source zip before editing it",
		"4) GET /api/v1/decks/{id}/versions to list every version and see which one is active",
		"5) GET /v/{id}/v{n}/ to render a specific ready version without changing the active shared link",
		"6) POST /api/v1/decks/{id}/versions/{n}/activate to roll the active version back to an earlier one",
		"7) GET /api/v1/library, create groups with an optional parent_id or move an intact group subtree, then POST /api/v1/decks/move to organize several decks atomically. Use group_id=null to remove deck membership.",
		"8) PUT a favorite value, POST a visit, or PATCH a version note to share those changes between the console and API agents. Notes may also be supplied with the original multipart upload."
	],
	"library_model": {
		"groups": "A flat array of real group records with stable IDs, parent_id (null at the top level), sibling-local sort_order, and directly owned ordered decks. Follow parent_id to build the tree or a full path; there is no fixed depth limit. Each deck occurs once. Existing group IDs, links and memberships survive the hierarchy migration.",
		"group_names": "Names are trimmed, 1..120 characters, and compared exactly (case-sensitive). Creating, renaming or moving into an identical sibling name is rejected with 409 duplicate_group_name, including at the top level. The same name under different parents is allowed. Pre-existing duplicate siblings are preserved; they may be reordered or renamed to their unchanged name, but no new conflict can be introduced.",
		"group_move": "POST /groups/{id}/move accepts {index:integer,parent_id?:string|null}. Omit parent_id to reorder within the current parent; explicit null moves to the top level. The index addresses destination siblings after removing the moving group, clamped to 0..N. Subgroups and deck memberships retain their IDs and links. Self/descendant moves return 409 group_cycle, missing parents return 404, and a failed mutation changes nothing.",
		"group_delete": "Only an empty group may be deleted. Any direct deck (including processing or failed decks) or child group causes 409 group_not_empty. Move those records first; deletion never ungroups or deletes decks and never deletes children.",
		"group_scope": "Each group's decks list is direct membership only. The console defaults to that scope and offers an explicit Include subgroups option; API clients can follow parent_id and combine those direct lists without duplicate memberships.",
		"ungrouped": "A separate section for decks with group_id=null, not a group record.",
		"favorite": "A shared server-owned boolean on each deck. PUT sets a value rather than toggling it, making retries safe.",
		"last_viewed_at": "A shared UTC timestamp or null. Only POST .../visit records a visit; ordinary GETs do not change it. Sort descending for recents.",
		"note": "Plain-text version metadata, up to 4000 characters. Editing it never changes immutable version files or the active pointer.",
		"bulk_move": "deck_ids is an ordered list of 1..1000 unique IDs. Validate every ID and target before writing; either the whole move commits or nothing changes. index is zero-based in the target AFTER removing selected IDs and clamps to the target end. Retrying the same payload preserves the resulting order if no concurrent write intervenes. There is no revision precondition; refresh and reconcile concurrent changes before retrying a write whose outcome is uncertain."
	},
	"endpoints": [
		{
			"method": "POST",
			"path": "/api/v1/decks",
			"auth": true,
			"description": "Register a zip as a new deck (its version 1). multipart/form-data.",
			"form_fields": {
				"file": "The zip file. It must contain index.html at its root.",
				"name": "Display name of the deck. Send it as UTF-8.",
				"idempotency_key": "Replaying the same key returns the existing deck with 200 instead of creating a new one.",
				"note": "Optional version-1 note, up to 4000 characters. Defaults to an empty string. An idempotent replay does not replace the saved note."
			},
			"status_codes": {
				"201": "Newly registered",
				"200": "Replay of the same idempotency_key - existing deck returned",
				"400": "Input error or zip rejected (no index.html, size/entry limits exceeded, ...)",
				"401": "Token mismatch",
				"500": "Processing failure"
			}
		},
		{
			"method": "POST",
			"path": "/api/v1/decks/{deck_id}/versions",
			"auth": true,
			"description": "Add a new version to an existing deck. multipart/form-data (file, idempotency_key, optional note). The deck name is not changed and any name field is ignored. 201 when a new version is created, 200 on a replay of the same idempotency_key, 404 if the deck does not exist. A rejected upload (400/500) leaves the active version untouched."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}/versions",
			"auth": false,
			"description": "List every version of a deck in ascending order, with active_version, latest_version and per-version status/has_thumb/is_active/note. 404 if the deck does not exist."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}/screens",
			"auth": false,
			"description": "List the screens of a version (default: active) as key/tag/viewer_path. A version with no screens.json manifest reports a single implicit screen. Add ?version=n for a specific version. 404 missing, 409 not ready."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}/screens/{screen_key}/versions",
			"auth": false,
			"description": "A single screen's own change history, derived from the deck's version chain and relabeled 1..N - so two screens in the same deck can report different counts. Each entry includes the note of its backing deck_version. 404 if the screen never appears in a ready version."
		},
		{
			"method": "POST",
			"path": "/api/v1/decks/{deck_id}/versions/{version_no}/activate",
			"auth": true,
			"description": "Roll the deck's active version back to an earlier, ready version. 200 on success, 404 if the deck or version is missing, 409 if that version is not ready. History is preserved."
		},
		{
			"method": "GET",
			"path": "/api/v1/library",
			"auth": false,
			"description": "Read a flat groups array with parent_id, sibling-local sort_order and directly owned decks, plus a separate ungrouped section. Each deck includes group_id, sort_order, favorite, last_viewed_at, version counts and screen_count. Follow parent_id to build the tree or explicitly include descendants; decks are never copied into ancestor groups."
		},
		{
			"method": "POST",
			"path": "/api/v1/groups",
			"auth": true,
			"description": "Create a group at the front of its sibling order. JSON: {name:string,parent_id?:string|null}; omitted/null parent means top level. Returns the new group with a stable id and parent_id (201). Names are trimmed, 1..120 characters. Exact sibling-name collisions return 409 duplicate_group_name, a missing parent returns 404, and invalid input returns 422."
		},
		{
			"method": "PATCH",
			"path": "/api/v1/groups/{group_id}",
			"auth": true,
			"description": "Rename one group. JSON: {name:string}. Identity, parent, members and order stay unchanged. Returns the group (200); 404 missing, 409 duplicate_group_name for a new exact sibling-name conflict, 422 invalid name. An unchanged-name request remains valid for preserved legacy duplicates."
		},
		{
			"method": "DELETE",
			"path": "/api/v1/groups/{group_id}",
			"auth": true,
			"description": "Delete an empty group only. A direct deck of any status or a child group blocks deletion with 409 group_not_empty. Move those records first. No deck, membership, child group or version is deleted or moved. 204 success, 404 missing."
		},
		{
			"method": "POST",
			"path": "/api/v1/groups/{group_id}/move",
			"auth": true,
			"description": "Reorder a group or move its intact subtree. JSON: {index:integer,parent_id?:string|null}. Omitted parent preserves its current parent; explicit null moves to top level. Index addresses destination siblings without the moving group, clamped to 0..N. Returns the moved group (200); 404 missing group/parent, 409 group_cycle for self/descendant moves, 409 duplicate_group_name for an exact sibling-name conflict. Validation and both sibling orders change in one transaction."
		},
		{
			"method": "PATCH",
			"path": "/api/v1/decks/{deck_id}",
			"auth": true,
			"description": "Rename a deck. JSON: {name:string}. Stable links, versions, membership and order stay unchanged. Returns the deck (200); 404 missing, 422 invalid name."
		},
		{
			"method": "POST",
			"path": "/api/v1/decks/{deck_id}/move",
			"auth": true,
			"description": "Move or reorder one deck atomically. JSON: {group_id:string|null,index:integer}. Use null for ungrouped. Index addresses target siblings without the moving deck and is clamped to 0..N. Returns the deck (200). The existing single-deck API remains supported."
		},
		{
			"method": "POST",
			"path": "/api/v1/decks/move",
			"auth": true,
			"description": "Move or reorder an entire selection in one transaction. JSON: {deck_ids:[string,...],group_id:string|null,index:nonnegative integer}. Caller order is preserved; index addresses the target after removing selected IDs. Returns the complete library (200). 404 missing deck/group, 422 empty/duplicate selection or invalid input. A failure changes nothing."
		},
		{
			"method": "PUT",
			"path": "/api/v1/decks/{deck_id}/favorite",
			"auth": true,
			"description": "Set a shared favorite value. JSON: {favorite:boolean}. Returns the updated deck (200); 404 missing, 422 invalid value. Repeating the request is safe."
		},
		{
			"method": "PUT",
			"path": "/api/v1/decks/favorites",
			"auth": true,
			"description": "Set favorites for 1..1000 unique decks atomically. JSON: {deck_ids:[string,...],favorite:boolean}. Returns the complete library (200); 404 missing deck, 422 invalid selection/value. Useful for importing browser pins without clearing favorites on other decks."
		},
		{
			"method": "POST",
			"path": "/api/v1/decks/{deck_id}/visit",
			"auth": true,
			"description": "Record an explicit visit and return the updated deck with last_viewed_at (UTC). A repeated request records the newer visit time. GET requests never record visits. 200 success, 404 missing."
		},
		{
			"method": "PATCH",
			"path": "/api/v1/decks/{deck_id}/versions/{version_no}",
			"auth": true,
			"description": "Update a version note. JSON: {note:string}, up to 4000 characters; empty string clears it. Returns the version entry (200). Does not modify stored content, content hashes, URLs or active_version. 404 missing deck/version, 422 invalid note."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks",
			"auth": false,
			"description": "List of registered decks, newest first, shaped as {\"items\": [...]}."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}",
			"auth": false,
			"description": "A single deck, including its active version, latest_version, group_id, sort_order, favorite and last_viewed_at. 404 if it does not exist."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}/download",
			"auth": false,
			"description": "Download the active deck source as a re-registerable zip. Add ?version=n to download a specific version (read only). Filename is {id}.zip for the active version and {id}_v{n}.zip for a named one. Returns 404 if missing and 409 if not ready."
		},
		{
			"method": "GET",
			"path": "/api/v1/decks/{deck_id}/files",
			"auth": false,
			"description": "List source-relative file paths and sizes for the active version. Add ?version=n for a specific version (read only). Returns 404 if missing and 409 if not ready."
		},
		{
			"method": "DELETE",
			"path": "/api/v1/decks/{deck_id}",
			"auth": true,
			"description": "Delete a deck and all of its versions. 204 on success."
		},
		{
			"method": "GET",
			"path": "/v/{deck_id}/",
			"auth": false,
			"description": "Deck viewer (static serving) of the active version. Without the trailing slash you get a 307 redirect."
		},
		{
			"method": "GET",
			"path": "/v/{deck_id}/v{version_no}/",
			"auth": false,
			"description": "Read-only viewer for a specific ready version. Without the trailing slash you get a 307 redirect. Returns 404 if the deck or version is missing and 409 if the version is not ready."
		},
		{
			"method": "GET",
			"path": "/thumbs/{deck_id}.png",
			"auth": false,
			"description": "Thumbnail PNG of the active version. 404 for decks whose active capture is missing."
		},
		{
			"method": "GET",
			"path": "/api/v1/help",
			"auth": false,
			"description": "This document."
		},
		{
			"method": "GET",
			"path": "/healthz",
			"auth": false,
			"description": "Health check. {\"ok\": true}."
		}
	],
	"examples": {
		"create_deck_python": "import requests\nr = requests.post(\n    'http://127.0.0.1:8100/api/v1/decks',\n    headers={'Authorization': f'Bearer {token}'},\n    files={'file': ('deck.zip', open('deck.zip', 'rb'), 'application/zip')},\n    data={'name': 'Main landing deck', 'idempotency_key': 'build-2026-07-22-01'},\n)\ndeck_id = r.json()['id']",
		"add_version_python": "import requests\nr = requests.post(\n    f'http://127.0.0.1:8100/api/v1/decks/{deck_id}/versions',\n    headers={'Authorization': f'Bearer {token}'},\n    files={'file': ('deck-v2.zip', open('deck-v2.zip', 'rb'), 'application/zip')},\n    data={'idempotency_key': 'build-2026-07-22-02'},\n)\n# same viewer_url, r.json()['version'] is now 2",
		"viewer_url": "http://127.0.0.1:8100/v/{deck_id}/",
		"thumb_url": "http://127.0.0.1:8100/thumbs/{deck_id}.png"
	},
	"gotchas": [
		"/v/{id} without the trailing slash is answered with a 307 redirect. Relative paths inside the deck can break, so call /v/{id}/ from the start.",
		"Multipart fields must be sent as UTF-8, and index.html must be at the zip root. If the console code page is not UTF-8 (cp932, cp949, ...), curl.exe -F with a non-ASCII name stores mojibake or '?'.",
		"A failed thumbnail capture still leaves the registration successful (ready). Check the thumb field to see whether one exists.",
		"A registration that ended as failed is retried from scratch under the same idempotency_key: the leftovers are cleaned up first.",
		"A downloaded zip is rebuilt from the stored source rather than copied byte-for-byte from the upload. Re-registering it through POST /api/v1/decks creates a new deck id and viewer URL; use POST .../versions to keep the same link.",
		"The deck name does not change when you upload a new version. name is a deck attribute; a version upload sends file, idempotency_key and an optional note, and any name field is ignored.",
		"/v/{id}/ and /thumbs/{id}.png always serve the deck's active version, so the shared links stay stable. Use the separate /v/{id}/v{n}/ path to view a specific ready version without changing the active pointer.",
		"A failed version upload leaves the active version untouched: the shared link keeps serving whatever was ready before.",
		"?version=n is read only. It works on /download and /files; the only way to change the active version is POST .../versions/{n}/activate.",
		"A zip with a root screens.json registers multiple screens instead of a single index.html; each entry needs key/tag/entry and the entry file must exist in the zip. Without screens.json, a deck behaves exactly as before (one implicit screen).",
		"Ungrouped is not a group ID. Send JSON null to remove group membership; group names are not unique identifiers.",
		"Groups use parent_id=null at the top level, while ungrouped decks use group_id=null. Omitting parent_id in a group move only reorders current siblings; send null explicitly to move a nested group to the top level.",
		"Deleting a nonempty group now returns 409 group_not_empty. Move its decks and child groups explicitly before deleting the empty group; deletion never changes deck membership.",
		"Use one bulk move for a selection instead of independent moves: validation and ordering updates commit together. The insertion index is measured after the selected decks have been removed from the target.",
		"Favorites and recency are now shared server metadata. A browser may import its old local pins once, but API writes and later console changes use the same durable values."
	]
}`
