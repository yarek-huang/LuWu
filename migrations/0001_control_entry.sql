-- 0001 control entry: personal space identity, projects, browser entry security,
-- idempotency, audit and business events.
--
-- Rules (see docs/implementation/个人版实施方案-v0.1.md §3):
--   * business ids are server generated UUIDs, never paths or names
--   * times are UTC milliseconds
--   * every ownership edge is NOT NULL ... ON DELETE RESTRICT
--   * history is append-only, archiving is a soft flag
--   * no table stores credentials, keys or terminal transcripts

CREATE TABLE actors (
    id           TEXT    PRIMARY KEY,
    display_name TEXT    NOT NULL CHECK (length(trim(display_name)) > 0),
    created_at   INTEGER NOT NULL
) STRICT;

CREATE TABLE workspaces (
    id             TEXT    PRIMARY KEY,
    owner_actor_id TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    kind           TEXT    NOT NULL CHECK (kind IN ('personal')),
    display_name   TEXT    NOT NULL CHECK (length(trim(display_name)) > 0),
    created_at     INTEGER NOT NULL
) STRICT;

-- Exactly one personal workspace for the single actor of a personal install.
CREATE UNIQUE INDEX one_workspace_per_owner ON workspaces (owner_actor_id);

-- Single row describing this control installation. `mode` is the recovery
-- read-only guard: a restored copy never inherits write authority.
CREATE TABLE installation (
    singleton       INTEGER PRIMARY KEY CHECK (singleton = 1),
    installation_id TEXT    NOT NULL,
    mode            TEXT    NOT NULL CHECK (mode IN ('active', 'recovery')),
    created_at      INTEGER NOT NULL,
    activated_at    INTEGER,
    updated_at      INTEGER NOT NULL,
    CHECK (mode = 'active' OR activated_at IS NULL)
) STRICT;

CREATE TABLE projects (
    id             TEXT    PRIMARY KEY,
    workspace_id   TEXT    NOT NULL REFERENCES workspaces (id) ON DELETE RESTRICT,
    owner_actor_id TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    name           TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    revision       INTEGER NOT NULL CHECK (revision > 0),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    archived_at    INTEGER,
    CHECK (updated_at >= created_at),
    UNIQUE (id, workspace_id)
) STRICT;

CREATE INDEX projects_by_workspace ON projects (workspace_id);

CREATE TABLE repositories (
    id               TEXT    PRIMARY KEY,
    project_id       TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    logical_key      TEXT    NOT NULL CHECK (length(trim(logical_key)) > 0),
    default_baseline TEXT,
    revision         INTEGER NOT NULL CHECK (revision > 0),
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    UNIQUE (project_id, logical_key),
    UNIQUE (id, project_id)
) STRICT;

-- Composite foreign key keeps an alias row inside the project that owns the
-- repository; a plain single column reference would allow cross project rows.
CREATE TABLE repository_aliases (
    id             TEXT    PRIMARY KEY,
    repo_id        TEXT    NOT NULL,
    project_id     TEXT    NOT NULL,
    trusted_remote TEXT    NOT NULL CHECK (length(trim(trusted_remote)) > 0),
    confirmed_by   TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    confirmed_at   INTEGER NOT NULL,
    UNIQUE (repo_id, trusted_remote),
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

-- Browser session bootstrap credential. Only the digest is stored, the plain
-- value is shown once in the trusted local terminal.
CREATE TABLE session_bootstrap_tokens (
    id              TEXT    PRIMARY KEY,
    installation_id TEXT    NOT NULL,
    token_hash      BLOB    NOT NULL UNIQUE,
    created_at      INTEGER NOT NULL,
    expires_at      INTEGER NOT NULL,
    used_at         INTEGER,
    used_session_id TEXT
) STRICT;

CREATE INDEX bootstrap_tokens_open ON session_bootstrap_tokens (expires_at) WHERE used_at IS NULL;

CREATE TABLE browser_sessions (
    id              TEXT    PRIMARY KEY,
    installation_id TEXT    NOT NULL,
    actor_id        TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    token_hash      BLOB    NOT NULL UNIQUE,
    csrf_token      TEXT    NOT NULL,
    created_at      INTEGER NOT NULL,
    last_seen_at    INTEGER NOT NULL,
    expires_at      INTEGER NOT NULL,
    revoked_at      INTEGER,
    revoked_reason  TEXT
) STRICT;

CREATE INDEX browser_sessions_expiry ON browser_sessions (expires_at);

-- Single use short lived ticket for a WebSocket handshake. Never a long lived
-- token in the URL: it is consumed on first successful handshake.
CREATE TABLE ws_tickets (
    id                TEXT    PRIMARY KEY,
    browser_session_id TEXT   NOT NULL REFERENCES browser_sessions (id) ON DELETE RESTRICT,
    kind              TEXT    NOT NULL CHECK (kind IN ('events', 'terminal')),
    target_id         TEXT,
    ticket_hash       BLOB    NOT NULL UNIQUE,
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL,
    consumed_at       INTEGER,
    CHECK (kind <> 'terminal' OR target_id IS NOT NULL)
) STRICT;

-- Persisted idempotency result. UNIQUE(actor_id, operation, key) is what makes
-- a repeated call return the original result instead of executing twice.
CREATE TABLE operation_requests (
    id             TEXT    PRIMARY KEY,
    actor_id       TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    operation      TEXT    NOT NULL,
    key            TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 200),
    payload_digest TEXT    NOT NULL,
    status         INTEGER NOT NULL CHECK (status BETWEEN 200 AND 299),
    result_json    TEXT    NOT NULL,
    target_id      TEXT,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    UNIQUE (actor_id, operation, key)
) STRICT;

CREATE TABLE business_events (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind         TEXT    NOT NULL,
    object_id    TEXT,
    payload_json TEXT    NOT NULL,
    created_at   INTEGER NOT NULL
) STRICT;

CREATE TABLE audit_events (
    seq        INTEGER PRIMARY KEY AUTOINCREMENT,
    id         TEXT    NOT NULL UNIQUE,
    request_id TEXT    NOT NULL,
    actor_id   TEXT,
    object_id  TEXT,
    action     TEXT    NOT NULL,
    result     TEXT    NOT NULL CHECK (result IN ('ok', 'denied', 'failed')),
    summary    TEXT    NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;

CREATE INDEX audit_events_object ON audit_events (object_id, seq);
