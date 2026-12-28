CREATE TABLE migrations (
                    filename TEXT PRIMARY KEY,
                    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
                );
INSERT INTO migrations (filename, applied_at) VALUES ('001_create_decks.sql', '2026-12-28 08:14:58');
INSERT INTO migrations (filename, applied_at) VALUES ('002_deck_versions.sql', '2026-12-28 08:14:59');
INSERT INTO migrations (filename, applied_at) VALUES ('003_deck_screens.sql', '2026-12-28 08:14:59');
INSERT INTO migrations (filename, applied_at) VALUES ('004_library_groups.sql', '2026-12-28 08:14:59');
INSERT INTO migrations (filename, applied_at) VALUES ('005_library_metadata.sql', '2026-12-28 08:14:59');
INSERT INTO migrations (filename, applied_at) VALUES ('006_group_hierarchy.sql', '2026-12-28 08:14:59');
CREATE TABLE deck_versions (
    deck_id         TEXT NOT NULL,
    version_no      INTEGER NOT NULL,
    status          TEXT NOT NULL
                    CHECK (status IN ('processing', 'ready', 'failed')),
    has_thumb       INTEGER NOT NULL DEFAULT 0,     -- 0 when capture failed
    idempotency_key TEXT NOT NULL,
    error_message   TEXT,
    created_at      TEXT NOT NULL,                  -- UTC ISO8601
    updated_at      TEXT NOT NULL, screens_json TEXT, note TEXT NOT NULL DEFAULT ''
    CHECK (length(note) <= 4000),
    PRIMARY KEY (deck_id, version_no),
    FOREIGN KEY (deck_id) REFERENCES decks(id) ON DELETE CASCADE
);
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('rp22r5fr', 1, 'ready', 1, 'v6-1', NULL, '2026-12-28T08:14:59+00:00', '2026-12-28T08:14:59+00:00', NULL, '');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('rp22r5fr', 2, 'ready', 1, 'v6-2', NULL, '2026-12-28T08:14:59+00:00', '2026-12-28T08:15:01+00:00', NULL, char(54620,44544)||' '||char(45937,10)||'second line');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('rp22r5fr', 3, 'failed', 0, 'v6-3', 'Not a zip file, or the archive is corrupted.', '2026-12-28T08:14:59+00:00', '2026-12-28T08:14:59+00:00', NULL, '');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('oc5s4pxh', 1, 'ready', 1, 'v6-4', NULL, '2026-12-28T08:15:00+00:00', '2026-12-28T08:15:00+00:00', '[{"key": "home", "tag": "'||char(54620,44544)||' '||char(45937)||'", "entry": "'||char(54868,47732)||' 1/index.html"}, {"key": "detail", "tag": "Detail", "entry": "pages/detail.html"}]', '');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('oc5s4pxh', 2, 'ready', 1, 'v6-5', NULL, '2026-12-28T08:15:00+00:00', '2026-12-28T08:15:00+00:00', '[{"key": "home", "tag": "'||char(54620,44544)||' '||char(45937)||'", "entry": "'||char(54868,47732)||' 1/index.html"}, {"key": "detail", "tag": "Detail", "entry": "pages/detail.html"}]', '');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('9be3c2e2', 1, 'ready', 1, 'v6-6', NULL, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL, '');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('q93uwx1u', 1, 'ready', 1, 'v6-7', NULL, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL, 'from the upload');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json, note) VALUES ('epdps775', 1, 'ready', 1, 'v6-8', NULL, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL, '');
CREATE TABLE "decks" (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    active_version INTEGER,               -- ready v1 -> 1, otherwise NULL
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL
, group_id TEXT REFERENCES deck_groups(id) ON DELETE SET NULL, sort_order INTEGER NOT NULL DEFAULT 0
    CHECK (sort_order >= 0), favorite INTEGER NOT NULL DEFAULT 0
    CHECK (favorite IN (0, 1)), last_viewed_at TEXT);
INSERT INTO decks (id, name, active_version, created_at, updated_at, group_id, sort_order, favorite, last_viewed_at) VALUES ('rp22r5fr', char(54620,44544)||' '||char(45937), 1, '2026-12-28T08:14:59+00:00', '2026-12-28T08:15:01+00:00', 'guqbneaj3dhi', 1, 1, '2026-12-28T08:15:01.534737+00:00');
INSERT INTO decks (id, name, active_version, created_at, updated_at, group_id, sort_order, favorite, last_viewed_at) VALUES ('oc5s4pxh', 'Screens', 2, '2026-12-28T08:15:00+00:00', '2026-12-28T08:15:01+00:00', 'gnhzeinud42n', 0, 0, '2026-12-28T08:15:01.573148+00:00');
INSERT INTO decks (id, name, active_version, created_at, updated_at, group_id, sort_order, favorite, last_viewed_at) VALUES ('9be3c2e2', 'Single', 1, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', 'guqbneaj3dhi', 0, 0, NULL);
INSERT INTO decks (id, name, active_version, created_at, updated_at, group_id, sort_order, favorite, last_viewed_at) VALUES ('q93uwx1u', 'Loose', 1, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL, 0, 1, NULL);
INSERT INTO decks (id, name, active_version, created_at, updated_at, group_id, sort_order, favorite, last_viewed_at) VALUES ('epdps775', 'Newest', 1, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL, 1, 0, NULL);
CREATE TABLE deck_groups (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL
                CHECK (length(trim(name)) BETWEEN 1 AND 120),
    sort_order  INTEGER NOT NULL
                CHECK (sort_order >= 0),
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
, parent_id TEXT
    REFERENCES deck_groups(id) ON DELETE RESTRICT
    CHECK (parent_id IS NULL OR parent_id <> id));
INSERT INTO deck_groups (id, name, sort_order, created_at, updated_at, parent_id) VALUES ('gnwotfsbutmg', 'Work', 0, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL);
INSERT INTO deck_groups (id, name, sort_order, created_at, updated_at, parent_id) VALUES ('gqms6v3ygg4n', 'Empty', 1, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', NULL);
INSERT INTO deck_groups (id, name, sort_order, created_at, updated_at, parent_id) VALUES ('guqbneaj3dhi', char(54620,44544)||' '||char(45937), 0, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', 'gnwotfsbutmg');
INSERT INTO deck_groups (id, name, sort_order, created_at, updated_at, parent_id) VALUES ('gnhzeinud42n', 'Deep', 0, '2026-12-28T08:15:01+00:00', '2026-12-28T08:15:01+00:00', 'guqbneaj3dhi');
CREATE UNIQUE INDEX ux_deck_versions_idempotency_key
    ON deck_versions(idempotency_key);
CREATE INDEX idx_decks_created_at ON decks(created_at DESC);
CREATE INDEX idx_deck_groups_order
    ON deck_groups(sort_order ASC, id ASC);
CREATE INDEX idx_decks_group_order
    ON decks(group_id, sort_order ASC, id ASC);
CREATE INDEX idx_decks_favorite ON decks(favorite);
CREATE INDEX idx_decks_last_viewed ON decks(last_viewed_at DESC);
CREATE INDEX idx_deck_groups_parent_order
    ON deck_groups(parent_id, sort_order ASC, id ASC);
CREATE INDEX idx_deck_groups_parent_name
    ON deck_groups(parent_id, name);
