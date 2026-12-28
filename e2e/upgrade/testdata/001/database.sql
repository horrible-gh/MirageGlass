CREATE TABLE migrations (
                    filename TEXT PRIMARY KEY,
                    applied_at DATETIME DEFAULT CURRENT_TIMESTAMP
                );
INSERT INTO migrations (filename, applied_at) VALUES ('001_create_decks.sql', '2026-12-28 08:14:55');
CREATE TABLE decks (
    id              TEXT PRIMARY KEY,               -- URL-safe random 8 characters
    name            TEXT NOT NULL,
    group_key       TEXT,                           -- unused in v0. Reserved for stable-link grouping
    status          TEXT NOT NULL
                    CHECK (status IN ('processing', 'ready', 'failed')),
    has_thumb       INTEGER NOT NULL DEFAULT 0,     -- 0 when capture failed -> UI falls back to a numbered card
    idempotency_key TEXT NOT NULL,
    error_message   TEXT,
    created_at      TEXT NOT NULL,                  -- UTC ISO8601
    updated_at      TEXT NOT NULL
);
INSERT INTO decks (id, name, group_key, status, has_thumb, idempotency_key, error_message, created_at, updated_at) VALUES ('jmzvfme9', char(54620,44544)||' '||char(45937), NULL, 'ready', 1, 'v0-1', NULL, '2026-12-28T08:14:55+00:00', '2026-12-28T08:14:55+00:00');
INSERT INTO decks (id, name, group_key, status, has_thumb, idempotency_key, error_message, created_at, updated_at) VALUES ('96qi2vci', 'Second', NULL, 'ready', 1, 'v0-2', NULL, '2026-12-28T08:14:56+00:00', '2026-12-28T08:14:56+00:00');
INSERT INTO decks (id, name, group_key, status, has_thumb, idempotency_key, error_message, created_at, updated_at) VALUES ('b8a0wn22', 'Third', NULL, 'ready', 1, 'v0-3', NULL, '2026-12-28T08:14:57+00:00', '2026-12-28T08:14:57+00:00');
INSERT INTO decks (id, name, group_key, status, has_thumb, idempotency_key, error_message, created_at, updated_at) VALUES ('ubzcuskj', 'Failed', NULL, 'failed', 0, 'v0-4', 'Not a zip file, or the archive is corrupted.', '2026-12-28T08:14:57+00:00', '2026-12-28T08:14:57+00:00');
CREATE UNIQUE INDEX ux_decks_idempotency_key
    ON decks(idempotency_key);
CREATE INDEX idx_decks_status_created_at
    ON decks(status, created_at DESC);
