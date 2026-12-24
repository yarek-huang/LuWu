-- 0007 terminal binding: the trusted, server side link between a terminal
-- session and the execution it shows.
--
-- 0006 kept terminal_sessions and the runs of 0004 apart: a session was named
-- by whoever wired a terminal source in and knew nothing about a run. This
-- migration closes that gap with one explicit row that names the run, the
-- assignment, the task and the terminal record it belongs to.
--
-- Rules kept from §3 and §6.3 of docs/implementation/个人版实施方案-v0.1.md:
--   * the binding is server side. The browser proposes a session id at most;
--     run, assignment, task, node and process identity all come from the
--     acknowledged launch receipt of the run, never from what a page says;
--   * a binding is not a guess: it exists only when a launch receipt has
--     actually been acknowledged, and only when that receipt names exactly the
--     node and the process the terminal session reports;
--   * identity is node plus process. The same address on another node is a
--     different execution and never inherits this binding;
--   * the binding never rewrites itself: a new execution, a rebound terminal
--     record or a second attempt is a new binding, and isolation, cancel and
--     stop are re-read from the run on every frame instead of being frozen
--     into the row.

-- ---------------------------------------------------------------------------
-- One terminal per execution, one execution per terminal
-- ---------------------------------------------------------------------------

-- terminal_bindings names the execution a terminal session shows. The
-- composite foreign keys are the point: an assignment id or a task id that
-- does not belong to run_id is refused by SQLite itself, not by a later read.
CREATE TABLE terminal_bindings (
    session_id        TEXT    NOT NULL PRIMARY KEY
                              REFERENCES terminal_sessions (id) ON DELETE RESTRICT,
    run_id            TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    assignment_id     TEXT    NOT NULL CHECK (length(trim(assignment_id)) > 0),
    task_id           TEXT    NOT NULL CHECK (length(trim(task_id)) > 0),
    -- node_id is the node the execution runs on, as the receipt named it.
    node_id           TEXT    NOT NULL CHECK (length(trim(node_id)) > 0),
    -- process_address is the terminal address the receipt named. It is not an
    -- identity on its own: the same address on another node is another
    -- execution, which is what node_id is here for.
    process_address   TEXT    NOT NULL CHECK (length(trim(process_address)) > 0),
    process_created   INTEGER,
    process_pid       INTEGER,
    launch_attempt_id TEXT    NOT NULL UNIQUE
                              REFERENCES launch_attempts (id) ON DELETE RESTRICT,
    receipt_json      TEXT    NOT NULL DEFAULT '',
    bound_at          INTEGER NOT NULL,
    FOREIGN KEY (run_id, assignment_id) REFERENCES runs (id, assignment_id),
    FOREIGN KEY (run_id, task_id) REFERENCES runs (id, task_id),
    CHECK (process_created IS NULL OR process_created >= 0),
    CHECK (process_pid IS NULL OR process_pid > 0)
) STRICT;

CREATE INDEX terminal_bindings_by_task ON terminal_bindings (task_id, bound_at);
CREATE INDEX terminal_bindings_by_node ON terminal_bindings (node_id, process_address);

-- A binding is only ever the consequence of an acknowledged receipt: the
-- attempt it points at must belong to the same run and must carry exactly the
-- node and the address the binding claims. A browser that names a session, a
-- run or a task on its own cannot get past this row.
CREATE TRIGGER terminal_bindings_need_verified_receipt BEFORE INSERT ON terminal_bindings
WHEN NOT EXISTS (
    SELECT 1
      FROM launch_attempts a
      JOIN launch_intents i ON i.id = a.intent_id
     WHERE a.id = NEW.launch_attempt_id
       AND a.run_id = NEW.run_id
       AND a.outcome = 'acknowledged'
       AND a.receipt_address = NEW.process_address
       AND i.node_id = NEW.node_id
)
BEGIN
    SELECT RAISE(ABORT, 'a terminal binding comes from an acknowledged receipt of the same run, node and address');
END;

-- A binding is a fact about one execution: it is never rewritten in place. A
-- different execution is a different row, which keeps the history readable.
CREATE TRIGGER terminal_bindings_immutable BEFORE UPDATE ON terminal_bindings
BEGIN
    SELECT RAISE(ABORT, 'terminal_bindings cannot be updated; a new execution binds a new row');
END;

CREATE TRIGGER terminal_bindings_no_delete BEFORE DELETE ON terminal_bindings
BEGIN
    SELECT RAISE(ABORT, 'terminal_bindings cannot be deleted');
END;
