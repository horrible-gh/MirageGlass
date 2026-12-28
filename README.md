# MirageGlass

MirageGlass is a self-hosted viewer and version manager for HTML presentation decks. Each upload is a ZIP archive with a single `index.html` at its root. A deck keeps one stable viewer URL while new uploads build its version history.

![MirageGlass dashboard](assets/images/MirageGlass.png)

## What it provides

- Registration and version uploads through a token-protected API
- Stable active-viewer links and version-specific viewer links
- Downloadable deck archives and file manifests
- Automatic thumbnails, with registration remaining available if capture fails
- A browser dashboard for browsing versions and comparing two versions side by side
- Optional multi-screen decks (a `screens.json` manifest groups several screens under one deck) with a per-screen or deck-wide version timeline
- Idempotency keys for safe registration and upload retries
- A hierarchical group library with collapsible navigation, search, card/list views, range selection, and atomic bulk moves
- Server-owned favorites, recent visits, and version notes shared by the console and API clients

## Quick start

MirageGlass is a single executable for Linux (amd64) and Windows (amd64). It needs no Python, Node, or separate web files.

1. Download `mirageglass` (Linux) or `mirageglass.exe` (Windows) from the GitHub Releases page of this repository and put it in a folder of its own.
2. Run it.

```bash
chmod +x mirageglass
./mirageglass
```

```powershell
.\mirageglass.exe
```

3. Open <http://127.0.0.1:8100/>.

On the first start MirageGlass creates `.env` and `storage/` next to the executable, whichever directory you start it from. `.env` holds a newly generated operation token; `storage/` holds the database and the decks. Moving the folder moves both.

Automation needs the token. Print it with:

```bash
./mirageglass token
```

On Windows the commands are the same with `.\mirageglass.exe`.

| Command | Effect |
| --- | --- |
| `mirageglass` | Start the server |
| `mirageglass --host 0.0.0.0 --port 8200` | Start on another address or port, for this run |
| `mirageglass token` | Print the current token |
| `mirageglass token --new` | Replace the token saved in `.env`; restart to apply |
| `mirageglass set port 8200` | Save the port in `.env`; restart to apply |
| `mirageglass --version` | Print the version |

Stop the server with Ctrl+C or `SIGTERM`; requests in progress are finished first.

Each release also has `SHA256SUMS` to verify the download (`sha256sum -c SHA256SUMS --ignore-missing`) and `THIRD_PARTY_NOTICES` with the licenses of the software inside the executable.

### Thumbnails

Thumbnails are captured with a browser already installed on the machine: Chrome, Chromium, or Edge, or else a Chromium that Playwright downloaded earlier. Set `MIRAGEGLASS_BROWSER` to use a particular one. The start-up log says whether thumbnails are on. Without a browser, registration still succeeds and the card shows a gray icon.

## Configuration

Nothing has to be configured. Every setting is a `MIRAGEGLASS_*` environment variable or a line in the `.env` file next to the executable ([.env.example](.env.example) shows the format).

Variables already set in the environment take precedence over `.env`, and `--host` and `--port` take precedence over both. An empty `MIRAGEGLASS_TOKEN` variable does not replace a token saved in `.env`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `MIRAGEGLASS_TOKEN` | generated | Operation token for writes |
| `MIRAGEGLASS_HOST` | `127.0.0.1` | Listening address |
| `MIRAGEGLASS_PORT` | `8100` | Listening port |
| `MIRAGEGLASS_STORAGE` | `storage` | Storage folder; a relative path starts at the executable's folder |
| `MIRAGEGLASS_MAX_ZIP_BYTES` | `209715200` | Largest accepted archive |
| `MIRAGEGLASS_MAX_ENTRIES` | `5000` | Most entries in an archive |
| `MIRAGEGLASS_MAX_TOTAL_BYTES` | `524288000` | Largest extracted total |
| `MIRAGEGLASS_MAX_ENTRY_BYTES` | `104857600` | Largest extracted file |
| `MIRAGEGLASS_CAPTURE_WIDTH` | `1280` | Thumbnail capture width |
| `MIRAGEGLASS_CAPTURE_HEIGHT` | `800` | Thumbnail capture height |
| `MIRAGEGLASS_CAPTURE_TIMEOUT_MS` | `20000` | Thumbnail capture time limit |
| `MIRAGEGLASS_BROWSER` | found automatically | Browser used for thumbnails |
| `MIRAGEGLASS_CONSOLE_WRITE` | `true` | Allow writes from the browser console |
| `MIRAGEGLASS_CONSOLE_SESSION_TTL_SECONDS` | `3600` | Console session lifetime (at least 60) |
| `FORWARDED_ALLOW_IPS` | `127.0.0.1,::1` | Proxies whose `X-Forwarded-Proto` is trusted |

## Upgrading from the Python server

The executable uses the same `storage/`, database, and `.env` as the Python server. Decks, versions, groups, order, favorites, recent visits, notes, thumbnails, and shared links are kept.

1. Stop the server.
2. Back up `storage/` and `.env` to a place outside the installation folder. If `MIRAGEGLASS_STORAGE` points elsewhere, back up that folder.
3. Put the executable in the folder that holds `storage/` and `.env` (the project folder of the Python installation).
4. Run it, then open the console and one of your existing viewer links.

Check these before step 4:

- Options you passed to `uvicorn` are not read from anywhere. Pass `--host` and `--port` to `mirageglass`, or set `MIRAGEGLASS_HOST` and `MIRAGEGLASS_PORT`. Replace `--forwarded-allow-ips` with `FORWARDED_ALLOW_IPS`.
- A relative `MIRAGEGLASS_STORAGE` now starts at the executable's folder, not at the working directory.
- A service definition has to start the executable instead of the Python command. Variables it exports still apply.
- The existing token is kept. `.env` becomes readable by its owner only, so run MirageGlass as the account that owns it.
- Reload console pages that were left open.

### Going back

The executable adds no database migration to an up-to-date installation, so the Python server can use the same `storage/` again. This repository no longer contains it: use your previous installation, or check out commit `2ac58fd`, the last one before the executable. Stop `mirageglass` and start the Python server the way you started it before, in the same folder. Keep the old program files and their environment until you no longer need this. Restore the backup only if data is damaged: it does not contain anything uploaded after it was taken.

## Looking up the usage guide

```text
GET /api/v1/help
```

This unauthenticated endpoint returns the available endpoints, recommended workflow, and common gotchas as JSON. Use `/docs` for the OpenAPI schema and `/api/v1/help` for task-oriented instructions.

## Registering a deck

Multipart fields **must be sent as UTF-8**. For automation, use `requests` so behavior does not depend on the console code page.

```python
import requests

token = "..."  # the value printed by: mirageglass token

r = requests.post(
    "http://127.0.0.1:8100/api/v1/decks",
    headers={"Authorization": f"Bearer {token}"},
    files={"file": ("deck.zip", open("deck.zip", "rb"), "application/zip")},
    data={"name": "Main landing deck", "idempotency_key": "build-2026-07-22-01"},
)
r.raise_for_status()
print(r.status_code, r.json()["id"])
```

A new registration returns `201`. Reusing the same `idempotency_key` returns the existing deck with `200` instead of creating a duplicate. If the earlier attempt ended with `failed`, MirageGlass cleans up its leftovers and processes the upload again under the same key.

For manual checks with curl, keep the name ASCII-only unless the console is confirmed to use UTF-8:

```bash
export MIRAGEGLASS_TOKEN="$(./mirageglass token)"
curl -X POST http://127.0.0.1:8100/api/v1/decks \
  -H "Authorization: Bearer $MIRAGEGLASS_TOKEN" \
  -F "file=@deck.zip" \
  -F "name=landing-draft" \
  -F "idempotency_key=build-2026-07-22-01"
```

Common response codes are `201` for a new deck, `200` for an idempotent replay, `400` for invalid input or a rejected archive, `401` for a missing or invalid token, `404` for a missing resource, and `500` for a processing failure.

## Editing and versioning a deck

Download a ready version, edit the extracted files, rebuild the ZIP with `index.html` at its root, and upload it as a new version of the same deck. Downloads and file manifests are read operations and do not require authentication.

```bash
curl -o deck.zip "http://127.0.0.1:8100/api/v1/decks/$DECK_ID/download?version=1"
curl "http://127.0.0.1:8100/api/v1/decks/$DECK_ID/files?version=1"
curl -X POST "http://127.0.0.1:8100/api/v1/decks/$DECK_ID/versions" \
  -H "Authorization: Bearer $MIRAGEGLASS_TOKEN" \
  -F "file=@deck.zip" \
  -F "idempotency_key=build-2026-07-22-02"
```

The downloaded archive is rebuilt from `storage/decks/{id}/versions/{n}/src`; it is not a byte-for-byte copy of the original upload. Its layout is ready for immediate re-upload. Version-specific content is available at `/v/{id}/v{n}/`, while the stable active link continues to point at the selected deck version.

## Multi-screen decks

A zip may declare more than one screen by including a `screens.json` manifest at its root instead of relying on a single `index.html`:

```json
{
  "screens": [
    {"key": "overview", "tag": "Overview", "entry": "overview/index.html"},
    {"key": "settings", "tag": "Settings", "entry": "settings/index.html"}
  ]
}
```

Each screen needs a unique `key` (used by the API), a display `tag` chosen by whoever registers the deck, and an `entry` file that must exist in the zip. A zip without `screens.json` keeps working exactly as before: one implicit screen named after the deck. `GET /api/v1/decks/{id}/screens` lists a version's screens, and `GET /api/v1/decks/{id}/screens/{key}/versions` returns that one screen's own change history, so two screens in the same deck can show different version counts even though every upload still versions the whole deck together. The console's rail shows a screen tree once a deck reports more than one screen, with a Deck/Screen switch choosing whether the version panel follows the deck's shared timeline or the selected screen's own.

## Organizing the library

The sidebar selects one group at a time in a collapsible tree. Create a subgroup
from a group's menu, or choose a parent when creating a group. Group moves use
a destination selector with a top-level option; dragging groups reorders siblings.
Projects and versions fit naturally into two or three levels, but the data model
does not impose a fixed depth. Group paths appear in the library, move selectors,
and viewer so identically named groups under different parents stay distinct.

A group shows its directly assigned decks by default. **Include subgroups**
adds decks from all descendants without changing their membership. **Ungrouped
is a filter for decks whose
`group_id` is `null`, not a stored group.** It sits directly below the group list.
Each scope initially shows 24 decks; Load more reveals the next page. Search
covers the whole library, and selecting all includes matching decks that have
not been rendered yet. Cards and list rows use the same selection and actions.

Drag one deck directly onto a sidebar group, or use Ctrl/Cmd-click and
Shift-click to select a set and drag it together. The selection toolbar provides
the same move action without dragging. A move is committed by the server as one
transaction; an invalid item or failed write cannot leave half the selection in
the destination. A group can be deleted only when it has no decks and no child
groups. Move its contents explicitly before deleting it. Moving a group preserves
its entire subtree, deck membership, and existing viewer links.

New group names must be unique among siblings after trimming whitespace; matching
is case-sensitive. Different parents may contain groups with the same name.
Upgrades preserve any duplicate names already stored by older releases, and those
groups remain reorderable. Renaming or moving them must not introduce another
sibling-name conflict. The application has favorites and version notes, but no
workflow-status or tag field; nesting does not add or infer one.

The star beside each deck title controls its favorite state. Favorites and
recent visits belong to this MirageGlass instance, so API agents and browsers
see the same state. Existing browser favorites are merged into server favorites
once after a successful write; a failed migration keeps the local data available
for a later retry. Library display preferences, such as card/list view and zoom,
remain browser presentation choices.

The console uses the approved Korean labels through `web/locales/ko.js`.
Implementation, API messages, and documentation remain in English.

## Automating organization and editing

Every persistent console operation has an API equivalent. Existing agents keep
using `Authorization: Bearer <MIRAGEGLASS_TOKEN>` and the same upload endpoints.
No browser session, click automation, or new registration format is required.
Reads remain unauthenticated; every write requires the operation token or an
enabled first-party console session.

| Task | API |
| --- | --- |
| Read groups, ordered decks, favorites, and recent visits | `GET /api/v1/library` |
| Create, rename, or delete a group | `POST /api/v1/groups`, `PATCH /api/v1/groups/{id}`, `DELETE /api/v1/groups/{id}` |
| Move a group to another parent or change sibling order | `POST /api/v1/groups/{id}/move` |
| Rename or delete a deck | `PATCH /api/v1/decks/{id}`, `DELETE /api/v1/decks/{id}` |
| Move or reorder one deck | `POST /api/v1/decks/{id}/move` |
| Move or reorder multiple decks atomically | `POST /api/v1/decks/move` |
| Set a favorite explicitly | `PUT /api/v1/decks/{id}/favorite` |
| Set favorites for multiple decks atomically | `PUT /api/v1/decks/favorites` |
| Record a recent visit | `POST /api/v1/decks/{id}/visit` |
| Read version history and notes | `GET /api/v1/decks/{id}/versions` |
| Edit a version note | `PATCH /api/v1/decks/{id}/versions/{version}` |
| Register, upload a version, or activate an earlier version | Existing `POST /api/v1/decks`, `POST /api/v1/decks/{id}/versions`, `POST /api/v1/decks/{id}/versions/{version}/activate` |
| Inspect, download, or compare source versions | Existing screen, file-manifest, download, and version-specific viewer endpoints |

Use real IDs from the library response, not display names. Names are not globally
unique. A `null` target moves a deck to Ungrouped; never create a group named
Ungrouped to represent that state. See [the automation guide](docs/automation.md)
for a complete requests-based organization workflow, ordering semantics, and
failure handling. `/api/v1/help` and `/openapi.json` describe the running server's
current contract.

## Project layout

```text
main.go, assets.go    Entry point; embeds web/ and internal/db/sql/
internal/
  cli/                Command line: serve, token, set port
  config/             Environment variables and .env
  auth/               Operation token and console sessions
  httpapi/            Routes, usage guide, OpenAPI specification, viewer
  store/              Database access
  db/                 SQLite connection, named queries, and migrations
  files/              ZIP validation, extraction, and storage paths
  thumb/              Thumbnail capture with an installed browser
  testkit/            Test server and browser helpers
  repocheck/          Rules for documentation and sources
web/index.html        Console shell
web/*.css, web/*.js   Library, shared UI, and viewer modules served at /static/
web/locales/ko.js     Console labels
tools/release/        Builds the executables, checksums, and license notices
docs/                 Automation examples and the API, database, and storage contract
assets/images/        Documentation images
.env.example          Optional configuration template
```

## Building and testing

Building needs Go 1.26 or newer and no C compiler.

```bash
go run ./tools/release                        # Linux and Windows executables in dist/
go run ./tools/release -target linux/amd64    # one of them
go run ./tools/release -check                 # build, verify the format, delete
go vet ./...
go test ./...
```

To try a change, build with `go build` and run the resulting executable. `go run .` builds into a temporary folder, so `.env` and `storage/` would be created there.

Pushing a `v*` tag that matches the program version publishes a release.

## Storage layout

```text
storage/
  mirageglass.db
  decks/{id}/versions/{n}/src/index.html
  decks/{id}/versions/{n}/thumb.png
  tmp/
```

## Operational notes

- `/v/{id}` and `/v/{id}/v{n}` redirect with `307` to their trailing-slash forms. The trailing slash is required for relative deck assets to resolve correctly.
- Upgrades apply additive SQLite migrations at startup. Back up `storage/` before upgrading an instance; its existing decks, groups, order, version archives, and active links are retained. Migration 006 adds nullable `parent_id`; every existing group stays at the top level, with no automatic regrouping or deletion. See [the upgrade and organization sequence](docs/automation.md#upgrading-and-organizing-existing-decks).
- The console shell, its `/static/` assets, and API responses use `Cache-Control: no-store`. Immutable `/v/{id}/v{n}/` content keeps its existing long-lived cache policy.
- Behind an HTTPS proxy on another machine, add its address to `FORWARDED_ALLOW_IPS` so that the console sees the request as HTTPS: the session cookie is then marked `Secure` and the same-origin check for writes matches.
- On consoles using cp932, cp949, or another non-UTF-8 code page, `curl.exe -F` can corrupt non-ASCII deck names. This is a client encoding issue; automated registration should send UTF-8 multipart fields.

## License

[MIT License](LICENSE) - Copyright (c) 2026 horrible-gh.
