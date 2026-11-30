-- Times are Unix milliseconds.
CREATE TABLE devices (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    platform     TEXT NOT NULL DEFAULT 'ios',
    push_token   TEXT NOT NULL DEFAULT '',
    push_env     TEXT NOT NULL DEFAULT 'sandbox',
    secret_hash  TEXT NOT NULL,
    app_version  TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER
);

CREATE TABLE pair_codes (
    code_hash  TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER
);

CREATE TABLE calls (
    id            TEXT PRIMARY KEY,
    device_id     TEXT NOT NULL,
    api_key_name  TEXT NOT NULL,
    caller_name   TEXT NOT NULL DEFAULT '',
    mode          TEXT NOT NULL,
    priority      TEXT NOT NULL,
    status        TEXT NOT NULL,
    end_reason    TEXT,
    attempt       INTEGER NOT NULL DEFAULT 0,
    request_json  TEXT NOT NULL,
    metadata_json TEXT,
    created_at    INTEGER NOT NULL,
    answered_at   INTEGER,
    ended_at      INTEGER
);
CREATE INDEX calls_key_created ON calls (api_key_name, created_at);
CREATE INDEX calls_device_created ON calls (device_id, created_at);

CREATE TABLE turns (
    id          TEXT PRIMARY KEY,
    call_id     TEXT NOT NULL REFERENCES calls (id) ON DELETE CASCADE,
    idx         INTEGER NOT NULL,
    say_json    TEXT,
    listen_json TEXT,
    result_json TEXT,
    started_at  INTEGER NOT NULL,
    ended_at    INTEGER,
    UNIQUE (call_id, idx)
);

CREATE TABLE events (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    call_id   TEXT NOT NULL,
    type      TEXT NOT NULL,
    data_json TEXT NOT NULL,
    ts        INTEGER NOT NULL
);
CREATE INDEX events_call ON events (call_id, id);
CREATE INDEX events_ts ON events (ts);

CREATE TABLE recordings (
    id          TEXT PRIMARY KEY,
    call_id     TEXT NOT NULL,
    turn_id     TEXT,
    path        TEXT NOT NULL,
    duration_ms INTEGER NOT NULL,
    created_at  INTEGER NOT NULL
);
CREATE INDEX recordings_created ON recordings (created_at);
