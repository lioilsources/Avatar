-- Výchozí schéma. Migrace jsou jen dopředné: nový soubor, nikdy úprava
-- staršího. Časy jsou unix milisekundy, 0 = nenastaveno.

CREATE TABLE devices (
    id         TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL
);

CREATE TABLE consents (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  TEXT NOT NULL REFERENCES devices(id),
    version    TEXT NOT NULL,
    adult      INTEGER NOT NULL,
    own_face   INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX consents_device ON consents(device_id);

CREATE TABLE faces (
    id               TEXT PRIMARY KEY,
    device_id        TEXT NOT NULL REFERENCES devices(id),
    created_at       INTEGER NOT NULL,
    source_photos    TEXT NOT NULL DEFAULT '[]',
    ref_crop         TEXT NOT NULL DEFAULT '',
    lora_path        TEXT NOT NULL DEFAULT '',
    lora_trigger     TEXT NOT NULL DEFAULT '',
    train_state      TEXT NOT NULL DEFAULT 'none',
    photos_pruned_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX faces_device ON faces(device_id);

CREATE TABLE recipes (
    id         TEXT PRIMARY KEY,
    device_id  TEXT NOT NULL,
    face_id    TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX recipes_face ON recipes(face_id);

CREATE TABLE jobs (
    id             TEXT PRIMARY KEY,
    device_id      TEXT NOT NULL DEFAULT '',
    type           TEXT NOT NULL,
    status         TEXT NOT NULL,
    face_id        TEXT NOT NULL DEFAULT '',
    recipe_id      TEXT NOT NULL DEFAULT '',
    preset_id      TEXT NOT NULL DEFAULT '',
    payload        TEXT NOT NULL DEFAULT '{}',
    percent        REAL NOT NULL DEFAULT 0,
    stage          TEXT NOT NULL DEFAULT '',
    step           INTEGER NOT NULL DEFAULT 0,
    steps          INTEGER NOT NULL DEFAULT 0,
    error          TEXT NOT NULL DEFAULT '',
    attempts       INTEGER NOT NULL DEFAULT 0,
    claimed_by     TEXT NOT NULL DEFAULT '',
    heartbeat_at   INTEGER NOT NULL DEFAULT 0,
    result_path    TEXT NOT NULL DEFAULT '',
    result_expired INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL,
    started_at     INTEGER NOT NULL DEFAULT 0,
    finished_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX jobs_queue ON jobs(status, type, created_at);
CREATE INDEX jobs_device ON jobs(device_id, type, created_at);
CREATE INDEX jobs_face ON jobs(face_id);

CREATE TABLE audit (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    at        INTEGER NOT NULL,
    device_id TEXT NOT NULL DEFAULT '',
    action    TEXT NOT NULL,
    subject   TEXT NOT NULL DEFAULT '',
    detail    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_at ON audit(at);
