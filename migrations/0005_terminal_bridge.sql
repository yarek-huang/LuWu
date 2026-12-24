-- 0005 terminal bridge: the persisted half of the browser terminal stream.
--
-- Raw terminal output never reaches SQLite (§3.2): the bridge keeps it in a
-- bounded in-memory buffer only. What is stored here is what a later reader has
-- to be able to check: the four kinds of facts (connection, process, agent,
-- delivery) kept apart, their append-only history, and the human facing
-- blocking records with their dedup key.
--
-- Rules kept from §3 and §6.3 of docs/implementation/个人版实施方案-v0.1.md:
--   * the four kinds never derive from each other; each row carries its own
--     source and observation time, and `stale` says whether it still counts;
--   * an observation is appended, never overwritten in place;
--   * a verified end (`exited`/`stopped`) is not turned back into a running
--     process by a later, older event;
--   * one block is deduplicated by (session, kind, occurrence); being read does
--     not lift it; a recurrence is a new occurrence and raises a new reminder.

-- ---------------------------------------------------------------------------
-- Four kinds of facts: the current projection and its history
-- ---------------------------------------------------------------------------

-- terminal_sessions is the bridge's durable name for one interactive entry
-- point. Runs are not modeled yet, so a session is registered by whoever wires
-- a terminal source in; the row exists so facts and blocks have a stable owner.
CREATE TABLE terminal_sessions (
    id           TEXT    NOT NULL PRIMARY KEY,
    display_name TEXT    NOT NULL CHECK (length(trim(display_name)) > 0),
    node_label   TEXT    NOT NULL DEFAULT '',
    registered_at INTEGER NOT NULL
) STRICT;

CREATE TABLE terminal_facts (
    session_id   TEXT    NOT NULL REFERENCES terminal_sessions (id) ON DELETE RESTRICT,
    kind         TEXT    NOT NULL CHECK (kind IN ('connection', 'process', 'agent', 'delivery')),
    status       TEXT    NOT NULL CHECK (length(trim(status)) > 0),
    reason       TEXT    NOT NULL DEFAULT '',
    source       TEXT    NOT NULL CHECK (length(trim(source)) > 0),
    -- incarnation is the terminal identity this observation belongs to. The
    -- same address after a `keep` restart is a different incarnation.
    incarnation  TEXT    NOT NULL DEFAULT '',
    stale        INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0, 1)),
    observed_at  INTEGER NOT NULL,
    revision     INTEGER NOT NULL CHECK (revision > 0),
    PRIMARY KEY (session_id, kind)
) STRICT;

CREATE TABLE terminal_fact_history (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id  TEXT    NOT NULL REFERENCES terminal_sessions (id) ON DELETE RESTRICT,
    kind        TEXT    NOT NULL CHECK (kind IN ('connection', 'process', 'agent', 'delivery')),
    status      TEXT    NOT NULL,
    reason      TEXT    NOT NULL DEFAULT '',
    source      TEXT    NOT NULL,
    incarnation TEXT    NOT NULL DEFAULT '',
    stale       INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0, 1)),
    observed_at INTEGER NOT NULL,
    recorded_at INTEGER NOT NULL,
    -- empty unless the observation was refused by the monotonic guard, in which
    -- case it is kept for the record but is not the current projection.
    ignored_reason TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX terminal_fact_history_session ON terminal_fact_history (session_id, id);

-- History is append only: a fact that was recorded once stays as it was.
CREATE TRIGGER terminal_fact_history_no_update BEFORE UPDATE ON terminal_fact_history
BEGIN
SELECT RAISE(ABORT, 'terminal_fact_history is append only');
END;

CREATE TRIGGER terminal_fact_history_no_delete BEFORE DELETE ON terminal_fact_history
BEGIN
SELECT RAISE(ABORT, 'terminal_fact_history is append only');
END;

-- ---------------------------------------------------------------------------
-- Blocking records
-- ---------------------------------------------------------------------------

-- A blocker is deduplicated by (session_id, kind, occurrence). The occurrence
-- is the identifier of "this time it happened": repeating the report of one
-- episode changes nothing, and a recurrence after a resolution carries a new
-- occurrence and therefore reminds again.
CREATE TABLE terminal_blocks (
    id          TEXT    NOT NULL PRIMARY KEY,
    session_id  TEXT    NOT NULL REFERENCES terminal_sessions (id) ON DELETE RESTRICT,
    kind        TEXT    NOT NULL CHECK (length(trim(kind)) > 0),
    occurrence  TEXT    NOT NULL CHECK (length(trim(occurrence)) > 0),
    detail      TEXT    NOT NULL DEFAULT '',
    state       TEXT    NOT NULL CHECK (state IN ('open', 'read', 'resolved')),
    -- occurrence_no counts the episodes of (session_id, kind) so the UI can say
    -- "第 2 次" without inventing an order from timestamps.
    occurrence_no INTEGER NOT NULL CHECK (occurrence_no > 0),
    opened_at   INTEGER NOT NULL,
    read_at     INTEGER,
    resolved_at INTEGER,
    resolved_by TEXT,
    UNIQUE (session_id, kind, occurrence),
    CHECK (state <> 'read' OR read_at IS NOT NULL),
    CHECK (state <> 'resolved' OR resolved_at IS NOT NULL),
    CHECK (state <> 'open' OR read_at IS NULL)
) STRICT;

CREATE INDEX terminal_blocks_pending ON terminal_blocks (state, session_id, opened_at);

-- A resolved episode is history: it may be read, but it never returns to the
-- pending set. A recurrence is inserted as a new row instead.
CREATE TRIGGER terminal_blocks_resolved_is_final BEFORE UPDATE ON terminal_blocks
WHEN OLD.state = 'resolved' AND NEW.state <> 'resolved'
BEGIN
SELECT RAISE(ABORT, 'a resolved block stays resolved; a recurrence is a new row');
END;

CREATE TRIGGER terminal_blocks_no_delete BEFORE DELETE ON terminal_blocks
BEGIN
SELECT RAISE(ABORT, 'terminal_blocks cannot be deleted');
END;
