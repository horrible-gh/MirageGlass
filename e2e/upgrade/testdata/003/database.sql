CREATE TABLE migrations (
                    filename TEXT PRIMARY KEY,
                    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
                );
INSERT INTO migrations (filename, applied_at) VALUES ('001_create_decks.sql', '2026-12-28 08:15:02');
INSERT INTO migrations (filename, applied_at) VALUES ('002_deck_versions.sql', '2026-12-28 08:15:02');
INSERT INTO migrations (filename, applied_at) VALUES ('003_deck_screens.sql', '2026-12-28 08:15:02');
CREATE TABLE deck_versions (
    deck_id         TEXT NOT NULL,
    version_no      INTEGER NOT NULL,
    status          TEXT NOT NULL
                    CHECK (status IN ('processing', 'ready', 'failed')),
    has_thumb       INTEGER NOT NULL DEFAULT 0,     -- 0 when capture failed
    idempotency_key TEXT NOT NULL,
    error_message   TEXT,
    created_at      TEXT NOT NULL,                  -- UTC ISO8601
    updated_at      TEXT NOT NULL, screens_json TEXT,
    PRIMARY KEY (deck_id, version_no),
    FOREIGN KEY (deck_id) REFERENCES decks(id) ON DELETE CASCADE
);
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('qn5obvat', 1, 'ready', 1, 'v3-1', NULL, '2026-12-28T08:15:02+00:00', '2026-12-28T08:15:02+00:00', NULL);
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('qn5obvat', 2, 'ready', 1, 'v3-2', NULL, '2026-12-28T08:15:02+00:00', '2026-12-28T08:15:02+00:00', NULL);
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('qn5obvat', 3, 'failed', 0, 'v3-3', 'Not a zip file, or the archive is corrupted.', '2026-12-28T08:15:03+00:00', '2026-12-28T08:15:03+00:00', NULL);
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('cmdq8vk2', 1, 'ready', 1, 'v3-4', NULL, '2026-12-28T08:15:04+00:00', '2026-12-28T08:15:04+00:00', '[{"key": "home", "tag": "'||char(54620,44544)||' '||char(45937)||'", "entry": "'||char(54868,47732)||' 1/index.html"}, {"key": "detail", "tag": "Detail", "entry": "pages/detail.html"}]');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('cmdq8vk2', 2, 'ready', 1, 'v3-5', NULL, '2026-12-28T08:15:04+00:00', '2026-12-28T08:15:04+00:00', '[{"key": "home", "tag": "'||char(54620,44544)||' '||char(45937)||'", "entry": "'||char(54868,47732)||' 1/index.html"}, {"key": "detail", "tag": "Detail", "entry": "pages/detail.html"}]');
INSERT INTO deck_versions (deck_id, version_no, status, has_thumb, idempotency_key, error_message, created_at, updated_at, screens_json) VALUES ('unytls1m', 1, 'ready', 1, 'v3-6', NULL, '2026-12-28T08:15:05+00:00', '2026-12-28T08:15:05+00:00', NULL);
CREATE TABLE "decks" (
    id             TEXT PRIMARY KEY,
    name           TEXT NOT NULL,
    active_version INTEGER,               -- ready v1 -> 1, otherwise NULL
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL
);
INSERT INTO decks (id, name, active_version, created_at, updated_at) VALUES ('qn5obvat', char(54620,44544)||' '||char(45937), 1, '2026-12-28T08:15:02+00:00', '2026-12-28T08:15:03+00:00');
INSERT INTO decks (id, name, active_version, created_at, updated_at) VALUES ('cmdq8vk2', 'Screens', 2, '2026-12-28T08:15:04+00:00', '2026-12-28T08:15:04+00:00');
INSERT INTO decks (id, name, active_version, created_at, updated_at) VALUES ('unytls1m', 'Single', 1, '2026-12-28T08:15:05+00:00', '2026-12-28T08:15:05+00:00');
CREATE UNIQUE INDEX ux_deck_versions_idempotency_key
    ON deck_versions(idempotency_key);
CREATE INDEX idx_decks_created_at ON decks(created_at DESC);
