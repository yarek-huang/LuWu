-- 0004 dispatch: persistent dispatch intent, the single send claim, the
-- worktree a run owns, reconciliation records, isolation, the separately
-- confirmed bot slot release, stop intents and task decisions (cancel).
--
-- Rules kept from §3 of docs/implementation/个人版实施方案-v0.1.md:
--   * one active run per assignment: `one_active_run` partial unique index.
--     unknown / launch_pending / stop_pending all stay active=1 and are never
--     zeroed by a timeout or a task cancel;
--   * active=0 requires a release proof that belongs to this run and whose
--     conclusion is not_started or ended — enforced by CHECK plus a trigger,
--     so no caller can release without one;
--   * `launch_attempts UNIQUE(intent_id)` is the first stop single send claim:
--     a send may be claimed once, and a claimed attempt never returns to
--     "not yet claimed";
--   * a run that has crossed the send claim can never go back to a pre-send
--     phase (trigger), so a restart cannot re-send;
--   * the bot slot of a run is counted from active=1 runs that carry no
--     `bot_slot_releases` row: isolation keeps the slot, only a separate
--     confirmation frees it, and a late end proof of the original run never
--     hands the slot back twice;
--   * immutable rows (run snapshots, reconciliation records, isolations, task
--     decisions) are append only.

-- ---------------------------------------------------------------------------
-- Runs: one actual attempt of one assignment
-- ---------------------------------------------------------------------------

CREATE TABLE runs (
    id                  TEXT    PRIMARY KEY,
    project_id          TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    task_id             TEXT    NOT NULL,
    assignment_id       TEXT    NOT NULL,
    attempt_no          INTEGER NOT NULL CHECK (attempt_no > 0),
    -- The stable identity of the dispatch request that reserved this run: the
    -- same request never creates a second run.
    dispatch_request_id TEXT    NOT NULL UNIQUE,
    initiator_actor_id  TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    bot_id              TEXT    NOT NULL,
    bot_version_id      TEXT    NOT NULL,
    binding_id          TEXT,
    node_id             TEXT    REFERENCES nodes (id) ON DELETE RESTRICT,
    repo_id             TEXT,
    baseline_algorithm  TEXT    NOT NULL CHECK (baseline_algorithm IN ('sha1', 'sha256')),
    baseline_oid        TEXT    NOT NULL,
    snapshot_id         TEXT    NOT NULL REFERENCES input_snapshots (id) ON DELETE RESTRICT,
    -- active is the assignment execution qualification. It is 1 for every
    -- run that has not been proven not started or ended.
    active              INTEGER NOT NULL CHECK (active IN (0, 1)),
    phase               TEXT    NOT NULL CHECK (phase IN (
                            'reserved', 'preparing', 'prepared', 'send_claimed',
                            'acknowledged', 'preparation_blocked', 'launch_unknown',
                            'reconciling', 'stop_pending', 'ended')),
    -- Isolated execution: input is revoked and automatic cleanup is forbidden,
    -- but the run keeps its slot and the assignment keeps its qualification.
    isolated            INTEGER NOT NULL DEFAULT 0 CHECK (isolated IN (0, 1)),
    -- A release proof is a reconciliation record. It must belong to this run
    -- and conclude not_started or ended; see the trigger below.
    release_proof_id    TEXT    REFERENCES reconciliation_records (id) ON DELETE RESTRICT,
    revision            INTEGER NOT NULL CHECK (revision > 0),
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    CHECK ((baseline_algorithm = 'sha1' AND length(baseline_oid) = 40 AND baseline_oid NOT GLOB '*[^0-9a-f]*') OR
           (baseline_algorithm = 'sha256' AND length(baseline_oid) = 64 AND baseline_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK (active = 1 OR release_proof_id IS NOT NULL),
    CHECK (isolated = 0 OR active = 1),
    UNIQUE (assignment_id, attempt_no),
    UNIQUE (id, assignment_id),
    UNIQUE (id, task_id),
    FOREIGN KEY (assignment_id, task_id) REFERENCES assignments (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (bot_id, project_id) REFERENCES bots (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (bot_version_id, bot_id) REFERENCES bot_versions (id, bot_id) ON DELETE RESTRICT,
    FOREIGN KEY (binding_id, project_id) REFERENCES bindings (id, project_id) ON DELETE RESTRICT
) STRICT;

-- One active run per assignment. A new attempt needs the previous one to carry
-- a release proof first.
CREATE UNIQUE INDEX one_active_run ON runs (assignment_id) WHERE active = 1;

CREATE INDEX runs_by_task ON runs (task_id, active);
CREATE INDEX runs_by_bot ON runs (bot_id, active);
CREATE INDEX runs_by_node ON runs (node_id);

CREATE TRIGGER runs_no_delete BEFORE DELETE ON runs
BEGIN
    SELECT RAISE(ABORT, 'runs cannot be deleted');
END;

-- Releasing a run always needs a release proof that belongs to this run and
-- whose conclusion is not_started or ended (§3.3). A client boolean cannot
-- stand in for it.
CREATE TRIGGER runs_release_needs_proof BEFORE UPDATE OF active ON runs
WHEN NEW.active = 0 AND OLD.active = 1
BEGIN
    SELECT RAISE(ABORT, 'a run is released only with a reconciliation record of this run concluding not_started or ended')
    WHERE NEW.release_proof_id IS NULL
       OR NOT EXISTS (
           SELECT 1 FROM reconciliation_records r
            WHERE r.id = NEW.release_proof_id
              AND r.run_id = NEW.id
              AND r.conclusion IN ('not_started', 'ended'));
END;

-- A released run is never reactivated: the assignment qualifies for a new
-- attempt only through a new run with a new branch and worktree.
CREATE TRIGGER runs_released_stays_released BEFORE UPDATE OF active ON runs
WHEN OLD.active = 0 AND NEW.active = 1
BEGIN
    SELECT RAISE(ABORT, 'a released run cannot become active again');
END;

-- Once the send claim has been crossed the run may never return to a phase
-- before the send: a restart has no permission to send again.
CREATE TRIGGER runs_phase_never_rewinds_before_claim BEFORE UPDATE OF phase ON runs
WHEN OLD.phase IN ('send_claimed', 'acknowledged', 'launch_unknown', 'reconciling', 'stop_pending', 'ended')
     AND NEW.phase IN ('reserved', 'preparing', 'prepared', 'preparation_blocked')
BEGIN
    SELECT RAISE(ABORT, 'a run that crossed the send claim never goes back to a pre-send phase');
END;

CREATE TRIGGER runs_ended_is_terminal BEFORE UPDATE OF phase ON runs
WHEN OLD.phase = 'ended' AND NEW.phase <> 'ended'
BEGIN
    SELECT RAISE(ABORT, 'an ended run keeps its phase');
END;

-- ---------------------------------------------------------------------------
-- Run snapshot: the fixed input set of one run
-- ---------------------------------------------------------------------------

CREATE TABLE run_snapshots (
    id              TEXT    PRIMARY KEY,
    run_id          TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    snapshot_id     TEXT    NOT NULL REFERENCES input_snapshots (id) ON DELETE RESTRICT,
    config_json     TEXT    NOT NULL DEFAULT '{}',
    manifest_json   TEXT    NOT NULL DEFAULT '[]',
    rendered_digest TEXT    NOT NULL CHECK (length(rendered_digest) = 64),
    budget_json     TEXT    NOT NULL DEFAULT '{}',
    omissions_json  TEXT    NOT NULL DEFAULT '[]',
    created_at      INTEGER NOT NULL
) STRICT;

CREATE TRIGGER run_snapshots_no_update BEFORE UPDATE ON run_snapshots
BEGIN
    SELECT RAISE(ABORT, 'run_snapshots is append only');
END;

CREATE TRIGGER run_snapshots_no_delete BEFORE DELETE ON run_snapshots
BEGIN
    SELECT RAISE(ABORT, 'run_snapshots is append only');
END;

-- ---------------------------------------------------------------------------
-- Launch intent and the single send claim
-- ---------------------------------------------------------------------------

-- What will be started, fixed before any node operation. `keep` is pinned to 0
-- for the first release: a lost program must not be hidden behind a new shell.
CREATE TABLE launch_intents (
    id          TEXT    PRIMARY KEY,
    run_id      TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    node_id     TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    argv_json   TEXT    NOT NULL,
    cwd         TEXT    NOT NULL CHECK (length(trim(cwd)) > 0),
    labels_json TEXT    NOT NULL DEFAULT '{}',
    keep        INTEGER NOT NULL DEFAULT 0 CHECK (keep = 0),
    created_at  INTEGER NOT NULL
) STRICT;

CREATE TRIGGER launch_intents_no_update BEFORE UPDATE ON launch_intents
BEGIN
    SELECT RAISE(ABORT, 'launch_intents is append only');
END;

CREATE TRIGGER launch_intents_no_delete BEFORE DELETE ON launch_intents
BEGIN
    SELECT RAISE(ABORT, 'launch_intents cannot be deleted');
END;

-- The send claim of one intent. UNIQUE(intent_id) is the invariant: a send may
-- be claimed at most once, so a concurrent or restarted sender cannot claim it
-- a second time. `identity_json` is the node process identity observed before
-- the claim: reconciliation needs it, and without it the answer is unknown.
CREATE TABLE launch_attempts (
    id              TEXT    PRIMARY KEY,
    intent_id       TEXT    NOT NULL UNIQUE REFERENCES launch_intents (id) ON DELETE RESTRICT,
    run_id          TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    claimed_at      INTEGER NOT NULL,
    identity_json   TEXT    NOT NULL DEFAULT '',
    request_json    TEXT    NOT NULL DEFAULT '',
    sent_at         INTEGER,
    outcome         TEXT    NOT NULL CHECK (outcome IN ('claimed', 'acknowledged', 'unknown')),
    receipt_address TEXT    NOT NULL DEFAULT '',
    receipt_created INTEGER,
    receipt_pid     INTEGER,
    receipt_json    TEXT    NOT NULL DEFAULT '',
    detail          TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX launch_attempts_by_run ON launch_attempts (run_id);

CREATE TRIGGER launch_attempts_no_delete BEFORE DELETE ON launch_attempts
BEGIN
    SELECT RAISE(ABORT, 'launch_attempts cannot be deleted');
END;

-- A recorded outcome never returns to claimed: an ambiguous send stays
-- ambiguous, and an acknowledged one is not un-acknowledged.
CREATE TRIGGER launch_attempts_outcome_forward_only BEFORE UPDATE ON launch_attempts
WHEN OLD.outcome <> 'claimed' AND NEW.outcome = 'claimed'
BEGIN
    SELECT RAISE(ABORT, 'a launch attempt outcome never goes back to claimed');
END;

CREATE TRIGGER launch_attempts_claim_is_fixed BEFORE UPDATE ON launch_attempts
WHEN NEW.intent_id IS NOT OLD.intent_id
  OR NEW.run_id IS NOT OLD.run_id
  OR NEW.claimed_at IS NOT OLD.claimed_at
  OR NEW.identity_json IS NOT OLD.identity_json
BEGIN
    SELECT RAISE(ABORT, 'the claim of a launch attempt is fixed once recorded');
END;

-- ---------------------------------------------------------------------------
-- Worktrees: every attempt owns its own branch and directory
-- ---------------------------------------------------------------------------

CREATE TABLE worktrees (
    id                 TEXT    PRIMARY KEY,
    run_id             TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    node_id            TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    project_id         TEXT    NOT NULL,
    repo_id            TEXT    NOT NULL,
    branch             TEXT    NOT NULL CHECK (length(trim(branch)) > 0),
    canonical_path     TEXT    NOT NULL CHECK (length(trim(canonical_path)) > 0),
    path_key           TEXT    NOT NULL CHECK (length(trim(path_key)) > 0),
    baseline_algorithm TEXT    NOT NULL CHECK (baseline_algorithm IN ('sha1', 'sha256')),
    baseline_oid       TEXT    NOT NULL,
    head_algorithm     TEXT    CHECK (head_algorithm IS NULL OR head_algorithm IN ('sha1', 'sha256')),
    head_oid           TEXT,
    state              TEXT    NOT NULL CHECK (state IN ('preparing', 'prepared', 'preparation_blocked', 'kept')),
    detail             TEXT    NOT NULL DEFAULT '',
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    CHECK ((baseline_algorithm = 'sha1' AND length(baseline_oid) = 40 AND baseline_oid NOT GLOB '*[^0-9a-f]*') OR
           (baseline_algorithm = 'sha256' AND length(baseline_oid) = 64 AND baseline_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK (head_oid IS NULL OR (head_algorithm = 'sha1' AND length(head_oid) = 40 AND head_oid NOT GLOB '*[^0-9a-f]*') OR
                               (head_algorithm = 'sha256' AND length(head_oid) = 64 AND head_oid NOT GLOB '*[^0-9a-f]*')),
    UNIQUE (run_id, repo_id),
    UNIQUE (node_id, path_key),
    UNIQUE (id, node_id),
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX worktrees_by_run ON worktrees (run_id);

CREATE TRIGGER worktrees_no_delete BEFORE DELETE ON worktrees
BEGIN
    SELECT RAISE(ABORT, 'worktrees cannot be deleted: the scene of an attempt is kept');
END;

CREATE TRIGGER worktrees_identity_is_fixed BEFORE UPDATE ON worktrees
WHEN NEW.run_id IS NOT OLD.run_id
  OR NEW.node_id IS NOT OLD.node_id
  OR NEW.branch IS NOT OLD.branch
  OR NEW.canonical_path IS NOT OLD.canonical_path
  OR NEW.path_key IS NOT OLD.path_key
  OR NEW.baseline_oid IS NOT OLD.baseline_oid
BEGIN
    SELECT RAISE(ABORT, 'a worktree row keeps the path, branch and baseline it was created with');
END;

-- ---------------------------------------------------------------------------
-- Reconciliation, isolation, slot release, stop intents and task decisions
-- ---------------------------------------------------------------------------

-- One recorded reconciliation: what was observed, from where, and what follows.
-- Only a not_started or ended conclusion can serve as a release proof.
CREATE TABLE reconciliation_records (
    id              TEXT    PRIMARY KEY,
    run_id          TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    action          TEXT    NOT NULL CHECK (action IN ('none', 'associate', 'keep_unknown',
                            'proven_not_started', 'proven_ended', 'await_operator')),
    conclusion      TEXT    CHECK (conclusion IS NULL OR conclusion IN ('not_started', 'ended', 'unknown', 'associated')),
    evidence_source TEXT    NOT NULL DEFAULT '',
    terminal_address TEXT   NOT NULL DEFAULT '',
    incarnation     TEXT    NOT NULL DEFAULT '',
    candidates      INTEGER NOT NULL DEFAULT 0 CHECK (candidates >= 0),
    reasons_json    TEXT    NOT NULL DEFAULT '[]',
    observed_at     INTEGER NOT NULL DEFAULT 0,
    recorded_by     TEXT    REFERENCES actors (id) ON DELETE RESTRICT,
    recorded_at     INTEGER NOT NULL,
    CHECK ((action = 'proven_not_started' AND conclusion = 'not_started') OR
           (action = 'proven_ended' AND conclusion = 'ended') OR
           (action = 'associate' AND conclusion = 'associated') OR
           (action IN ('none', 'keep_unknown', 'await_operator') AND conclusion = 'unknown'))
) STRICT;

CREATE INDEX reconciliation_records_by_run ON reconciliation_records (run_id, recorded_at);

CREATE TRIGGER reconciliation_records_no_update BEFORE UPDATE ON reconciliation_records
BEGIN
    SELECT RAISE(ABORT, 'reconciliation_records is append only');
END;

CREATE TRIGGER reconciliation_records_no_delete BEFORE DELETE ON reconciliation_records
BEGIN
    SELECT RAISE(ABORT, 'reconciliation_records cannot be deleted');
END;

-- Isolated execution. Isolation never releases the run or the bot slot, and it
-- needs an explicit second confirmation of the remaining risk.
CREATE TABLE isolations (
    id               TEXT    PRIMARY KEY,
    run_id           TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    reason           TEXT    NOT NULL CHECK (length(trim(reason)) > 0),
    risk_acknowledged INTEGER NOT NULL CHECK (risk_acknowledged = 1),
    run_revision     INTEGER NOT NULL CHECK (run_revision > 0),
    actor_id         TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    recorded_at      INTEGER NOT NULL
) STRICT;

CREATE TRIGGER isolations_no_update BEFORE UPDATE ON isolations
BEGIN
    SELECT RAISE(ABORT, 'isolations is append only');
END;

CREATE TRIGGER isolations_no_delete BEFORE DELETE ON isolations
BEGIN
    SELECT RAISE(ABORT, 'isolations cannot be deleted');
END;

-- Freeing the bot's local scheduling slot of one run is a separate decision
-- that requires an isolation record of the same run and its own confirmation
-- that the old process may still run and bill. It never touches `runs.active`
-- or `runs.release_proof_id`.
CREATE TABLE bot_slot_releases (
    id                        TEXT    PRIMARY KEY,
    run_id                    TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    isolation_id              TEXT    NOT NULL REFERENCES isolations (id) ON DELETE RESTRICT,
    reason                    TEXT    NOT NULL CHECK (length(trim(reason)) > 0),
    billing_risk_acknowledged INTEGER NOT NULL CHECK (billing_risk_acknowledged = 1),
    actor_id                  TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    released_at               INTEGER NOT NULL
) STRICT;

CREATE TRIGGER bot_slot_releases_same_run BEFORE INSERT ON bot_slot_releases
BEGIN
    SELECT RAISE(ABORT, 'a bot slot release needs an isolation record of the same run')
    WHERE NOT EXISTS (
        SELECT 1 FROM isolations i WHERE i.id = NEW.isolation_id AND i.run_id = NEW.run_id);
END;

CREATE TRIGGER bot_slot_releases_no_update BEFORE UPDATE ON bot_slot_releases
BEGIN
    SELECT RAISE(ABORT, 'bot_slot_releases is append only');
END;

CREATE TRIGGER bot_slot_releases_no_delete BEFORE DELETE ON bot_slot_releases
BEGIN
    SELECT RAISE(ABORT, 'bot_slot_releases cannot be deleted');
END;

-- ---------------------------------------------------------------------------
-- Declared shared resources
-- ---------------------------------------------------------------------------

-- A worktree gives an attempt its own directory and branch, but it isolates
-- nothing else: a system port, a database or a device lock is still shared
-- (§2.1). Whoever dispatches declares such a resource by key, and only one
-- active run per node may hold the same key. The rows are kept after a run is
-- released: what an attempt used stays on the record.
CREATE TABLE run_resource_claims (
    run_id       TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    node_id      TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    resource_key TEXT    NOT NULL CHECK (length(trim(resource_key)) > 0),
    declared_at  INTEGER NOT NULL,
    PRIMARY KEY (run_id, resource_key)
) STRICT;

CREATE INDEX run_resource_claims_by_key ON run_resource_claims (node_id, resource_key);

CREATE TRIGGER run_resource_claims_no_update BEFORE UPDATE ON run_resource_claims
BEGIN
    SELECT RAISE(ABORT, 'run_resource_claims is append only');
END;

CREATE TRIGGER run_resource_claims_no_delete BEFORE DELETE ON run_resource_claims
BEGIN
    SELECT RAISE(ABORT, 'run_resource_claims cannot be deleted');
END;

-- A stop intent is persisted separately from the stop's outcome: a lost
-- connection keeps it pending, and a receipt is not a stop fact.
CREATE TABLE stop_intents (
    id           TEXT    PRIMARY KEY,
    run_id       TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    action       TEXT    NOT NULL CHECK (action IN ('interrupt', 'terminate')),
    reason       TEXT    NOT NULL DEFAULT '',
    state        TEXT    NOT NULL CHECK (state IN ('requested', 'pending', 'confirmed')),
    requested_by TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    requested_at INTEGER NOT NULL,
    detail       TEXT    NOT NULL DEFAULT ''
) STRICT;

CREATE INDEX stop_intents_by_run ON stop_intents (run_id, requested_at);

CREATE TRIGGER stop_intents_no_delete BEFORE DELETE ON stop_intents
BEGIN
    SELECT RAISE(ABORT, 'stop_intents cannot be deleted');
END;

-- Cancel, reopen, archive: each is a separate decision recorded with the task
-- revision it moved. Cancel writes the stop intents of the active runs too.
--
-- Every name here carries the dispatch_ prefix: the acceptance decision history
-- of a task is a different record with a different meaning, and two tables that
-- both read as "the task's decisions" cannot share a name in one database.
CREATE TABLE dispatch_task_decisions (
    id              TEXT    PRIMARY KEY,
    task_id         TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    action          TEXT    NOT NULL CHECK (action IN ('cancel', 'reopen', 'archive')),
    reason          TEXT    NOT NULL CHECK (length(trim(reason)) > 0),
    revision_before INTEGER NOT NULL CHECK (revision_before > 0),
    revision_after  INTEGER NOT NULL CHECK (revision_after > revision_before),
    actor_id        TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    recorded_at     INTEGER NOT NULL
) STRICT;

CREATE INDEX dispatch_task_decisions_by_task ON dispatch_task_decisions (task_id, recorded_at);

CREATE TRIGGER dispatch_task_decisions_no_update BEFORE UPDATE ON dispatch_task_decisions
BEGIN
    SELECT RAISE(ABORT, 'dispatch_task_decisions is append only');
END;

CREATE TRIGGER dispatch_task_decisions_no_delete BEFORE DELETE ON dispatch_task_decisions
BEGIN
    SELECT RAISE(ABORT, 'dispatch_task_decisions cannot be deleted');
END;
