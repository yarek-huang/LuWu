-- 0003 acceptance: per repository final candidates, acceptance evidence with its
-- required inputs, evidence conflicts and reviews, immutable acceptance
-- snapshots and the task decision history.
--
-- Rules (see docs/implementation/个人版实施方案-v0.1.md §3.2, §3.3, §7.2-7.4):
--   * history is append only: a new candidate, evidence or decision is a new row
--     and an old report is never rewritten
--   * candidate and evidence inputs name a complete commit id together with its
--     algorithm, never a short id or a branch name
--   * every ownership edge stays inside one task/project through a composite
--     foreign key or a trigger, never through a single column reference alone
--   * validity of an old report is a projection with its own cause history; a
--     stale report never becomes current again, not even when a commit is reset
--     to an earlier value
--
-- Times are UTC milliseconds; ids are server generated UUIDs.

-- ---------------------------------------------------------------------------
-- Every repository of a task picks exactly one final candidate per revision
-- (§7.2 "任务最终候选版本清单"). A candidate row is immutable history.
-- ---------------------------------------------------------------------------

CREATE TABLE repo_candidates (
    id                      TEXT    PRIMARY KEY,
    task_id                 TEXT    NOT NULL,
    project_id              TEXT    NOT NULL,
    repo_id                 TEXT    NOT NULL,
    revision                INTEGER NOT NULL CHECK (revision > 0),
    commit_algorithm        TEXT    NOT NULL CHECK (commit_algorithm IN ('sha1', 'sha256')),
    commit_oid              TEXT    NOT NULL,
    origin                  TEXT    NOT NULL CHECK (origin IN ('direct_delivery', 'manual_integration', 'bot_integration')),
    actor_id                TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    location_ref            TEXT    NOT NULL DEFAULT '',
    integration_delivery_id TEXT    REFERENCES deliveries (id) ON DELETE RESTRICT,
    -- A source delivery of this candidate changed after it was chosen: the
    -- candidate stays readable but waits for a human re-confirmation instead of
    -- silently switching version (§7.2).
    review_due              INTEGER NOT NULL DEFAULT 0 CHECK (review_due IN (0, 1)),
    review_note             TEXT    NOT NULL DEFAULT '',
    created_at              INTEGER NOT NULL,
    CHECK ((commit_algorithm = 'sha1' AND length(commit_oid) = 40 AND commit_oid NOT GLOB '*[^0-9a-f]*') OR
           (commit_algorithm = 'sha256' AND length(commit_oid) = 64 AND commit_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK (origin <> 'bot_integration' OR integration_delivery_id IS NOT NULL),
    CHECK (origin <> 'manual_integration' OR integration_delivery_id IS NULL),
    UNIQUE (task_id, repo_id, revision),
    UNIQUE (id, repo_id),
    UNIQUE (id, task_id),
    FOREIGN KEY (task_id, project_id) REFERENCES tasks (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX repo_candidates_by_task ON repo_candidates (task_id, repo_id, revision);

-- A candidate never points at a delivery of another task or another repository:
-- the single column reference cannot express that, so a trigger keeps the two
-- rows together.
CREATE TRIGGER repo_candidates_integration_delivery_same_task BEFORE INSERT ON repo_candidates
BEGIN
    SELECT RAISE(ABORT, 'integration delivery must belong to the same task and repository')
    WHERE NEW.integration_delivery_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM deliveries d
           WHERE d.id = NEW.integration_delivery_id
             AND d.task_id = NEW.task_id
             AND d.repo_id = NEW.repo_id);
END;

CREATE TRIGGER repo_candidates_no_delete BEFORE DELETE ON repo_candidates
BEGIN
    SELECT RAISE(ABORT, 'repo_candidates cannot be deleted');
END;

CREATE TRIGGER repo_candidates_immutable BEFORE UPDATE ON repo_candidates
WHEN NEW.id IS NOT OLD.id
  OR NEW.task_id IS NOT OLD.task_id
  OR NEW.project_id IS NOT OLD.project_id
  OR NEW.repo_id IS NOT OLD.repo_id
  OR NEW.revision IS NOT OLD.revision
  OR NEW.commit_algorithm IS NOT OLD.commit_algorithm
  OR NEW.commit_oid IS NOT OLD.commit_oid
  OR NEW.origin IS NOT OLD.origin
  OR NEW.actor_id IS NOT OLD.actor_id
  OR NEW.location_ref IS NOT OLD.location_ref
  OR NEW.integration_delivery_id IS NOT OLD.integration_delivery_id
  OR NEW.created_at IS NOT OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'repo_candidate is immutable except for its review state');
END;

-- Which deliveries a candidate was built from, and how much of each was taken.
-- Partial adoption has to say why and who reviewed it (§7.2).
CREATE TABLE candidate_sources (
    id           TEXT    PRIMARY KEY,
    candidate_id TEXT    NOT NULL,
    task_id      TEXT    NOT NULL,
    repo_id      TEXT    NOT NULL,
    delivery_id  TEXT    NOT NULL REFERENCES deliveries (id) ON DELETE RESTRICT,
    adoption     TEXT    NOT NULL CHECK (adoption IN ('full', 'partial')),
    reason       TEXT    NOT NULL DEFAULT '',
    review_ref   TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    CHECK (adoption <> 'partial' OR (length(trim(reason)) > 0 AND length(trim(review_ref)) > 0)),
    UNIQUE (candidate_id, delivery_id),
    FOREIGN KEY (candidate_id, task_id) REFERENCES repo_candidates (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (candidate_id, repo_id) REFERENCES repo_candidates (id, repo_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER candidate_sources_same_task_repo BEFORE INSERT ON candidate_sources
BEGIN
    SELECT RAISE(ABORT, 'source delivery must belong to the same task and repository as its candidate')
    WHERE NOT EXISTS (
        SELECT 1 FROM deliveries d
         WHERE d.id = NEW.delivery_id
           AND d.task_id = NEW.task_id
           AND d.repo_id = NEW.repo_id);
END;

CREATE TRIGGER candidate_sources_no_update BEFORE UPDATE ON candidate_sources
BEGIN
    SELECT RAISE(ABORT, 'candidate_sources is append only');
END;

CREATE TRIGGER candidate_sources_no_delete BEFORE DELETE ON candidate_sources
BEGIN
    SELECT RAISE(ABORT, 'candidate_sources is append only');
END;

-- One revision of the task's candidate list. A repository whose candidate did
-- not change reuses its existing candidate row.
CREATE TABLE candidate_sets (
    id            TEXT    PRIMARY KEY,
    task_id       TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    revision      INTEGER NOT NULL CHECK (revision > 0),
    actor_id      TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    task_revision INTEGER NOT NULL CHECK (task_revision > 0),
    reason        TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL,
    UNIQUE (task_id, revision)
) STRICT;

CREATE TABLE candidate_entries (
    set_id       TEXT NOT NULL REFERENCES candidate_sets (id) ON DELETE RESTRICT,
    task_id      TEXT NOT NULL,
    repo_id      TEXT NOT NULL,
    candidate_id TEXT NOT NULL,
    PRIMARY KEY (set_id, repo_id),
    FOREIGN KEY (candidate_id, task_id) REFERENCES repo_candidates (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (candidate_id, repo_id) REFERENCES repo_candidates (id, repo_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER candidate_entries_same_task BEFORE INSERT ON candidate_entries
BEGIN
    SELECT RAISE(ABORT, 'candidate entry must use a candidate of the same task')
    WHERE NOT EXISTS (
        SELECT 1 FROM candidate_sets s WHERE s.id = NEW.set_id AND s.task_id = NEW.task_id);
END;

CREATE TRIGGER candidate_sets_no_update BEFORE UPDATE ON candidate_sets
BEGIN
    SELECT RAISE(ABORT, 'candidate_sets is append only');
END;

CREATE TRIGGER candidate_sets_no_delete BEFORE DELETE ON candidate_sets
BEGIN
    SELECT RAISE(ABORT, 'candidate_sets is append only');
END;

CREATE TRIGGER candidate_entries_no_update BEFORE UPDATE ON candidate_entries
BEGIN
    SELECT RAISE(ABORT, 'candidate_entries is append only');
END;

CREATE TRIGGER candidate_entries_no_delete BEFORE DELETE ON candidate_entries
BEGIN
    SELECT RAISE(ABORT, 'candidate_entries is append only');
END;

-- The task points at its current candidate list. The trigger keeps the pointer
-- inside the task that owns the set.
ALTER TABLE tasks ADD COLUMN current_candidate_set_id TEXT REFERENCES candidate_sets (id) ON DELETE RESTRICT;

CREATE TRIGGER tasks_current_candidate_set_same_task BEFORE UPDATE OF current_candidate_set_id ON tasks
BEGIN
    SELECT RAISE(ABORT, 'current candidate set must belong to this task')
    WHERE NEW.current_candidate_set_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM candidate_sets s
           WHERE s.id = NEW.current_candidate_set_id AND s.task_id = NEW.id);
END;

-- ---------------------------------------------------------------------------
-- Evidence: one reviewable record tied to fixed inputs and to the acceptance
-- item revisions it answers (§3.2, §7.3).
-- ---------------------------------------------------------------------------

CREATE TABLE evidence (
    id                  TEXT    PRIMARY KEY,
    task_id             TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    project_id          TEXT    NOT NULL,
    source_run_id       TEXT,
    source_kind         TEXT    NOT NULL CHECK (source_kind IN ('automation_run', 'human_execution', 'human_review', 'mixed')),
    verification_method TEXT    NOT NULL CHECK (verification_method IN ('automated_test', 'manual_review', 'manual_test', 'mixed')),
    checked_object_ref  TEXT    NOT NULL DEFAULT '',
    confirmed_by        TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    confirmed_at        INTEGER NOT NULL,
    result              TEXT    NOT NULL CHECK (result IN ('pass', 'fail', 'incomplete')),
    validity            TEXT    NOT NULL CHECK (validity IN ('current', 'stale', 'unverified')),
    report_blob_ref     TEXT    NOT NULL DEFAULT '',
    commands_json       TEXT    NOT NULL DEFAULT '[]',
    environment_json    TEXT    NOT NULL DEFAULT '{}',
    notes               TEXT    NOT NULL DEFAULT '',
    supersedes_id       TEXT    REFERENCES evidence (id) ON DELETE RESTRICT,
    created_by          TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at          INTEGER NOT NULL,
    CHECK (supersedes_id IS NULL OR supersedes_id <> id),
    FOREIGN KEY (task_id, project_id) REFERENCES tasks (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX evidence_by_task ON evidence (task_id, created_at);

CREATE TRIGGER evidence_supersedes_same_task BEFORE INSERT ON evidence
BEGIN
    SELECT RAISE(ABORT, 'superseded evidence must belong to the same task')
    WHERE NEW.supersedes_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM evidence e WHERE e.id = NEW.supersedes_id AND e.task_id = NEW.task_id);
END;

CREATE TRIGGER evidence_no_delete BEFORE DELETE ON evidence
BEGIN
    SELECT RAISE(ABORT, 'evidence cannot be deleted');
END;

-- An old report is never rewritten: only its validity projection may move.
CREATE TRIGGER evidence_immutable BEFORE UPDATE ON evidence
WHEN NEW.id IS NOT OLD.id
  OR NEW.task_id IS NOT OLD.task_id
  OR NEW.project_id IS NOT OLD.project_id
  OR NEW.source_run_id IS NOT OLD.source_run_id
  OR NEW.source_kind IS NOT OLD.source_kind
  OR NEW.verification_method IS NOT OLD.verification_method
  OR NEW.checked_object_ref IS NOT OLD.checked_object_ref
  OR NEW.confirmed_by IS NOT OLD.confirmed_by
  OR NEW.confirmed_at IS NOT OLD.confirmed_at
  OR NEW.result IS NOT OLD.result
  OR NEW.report_blob_ref IS NOT OLD.report_blob_ref
  OR NEW.commands_json IS NOT OLD.commands_json
  OR NEW.environment_json IS NOT OLD.environment_json
  OR NEW.notes IS NOT OLD.notes
  OR NEW.supersedes_id IS NOT OLD.supersedes_id
  OR NEW.created_by IS NOT OLD.created_by
  OR NEW.created_at IS NOT OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'evidence content is immutable, only its validity may change');
END;

-- A stale report never becomes current again: not after a retest, not after a
-- candidate is reset to an earlier commit. A replacement is a new row.
CREATE TRIGGER evidence_no_resurrection BEFORE UPDATE OF validity ON evidence
WHEN OLD.validity = 'stale' AND NEW.validity <> 'stale'
BEGIN
    SELECT RAISE(ABORT, 'a stale evidence record never becomes current again');
END;

-- The repository inputs of one evidence record: which repository was verified,
-- at which complete commit id, on which node, and with which availability proof.
-- MULTI REPOSITORY JOINT VERIFICATION lives in one evidence row, one row per
-- repository, so a report that misses a required repository is detectable
-- instead of being inferred from what the report happens to mention.
CREATE TABLE evidence_repo_inputs (
    evidence_id           TEXT    NOT NULL REFERENCES evidence (id) ON DELETE RESTRICT,
    task_id               TEXT    NOT NULL,
    repo_id               TEXT    NOT NULL,
    project_id            TEXT    NOT NULL,
    delivery_id           TEXT    REFERENCES deliveries (id) ON DELETE RESTRICT,
    candidate_id          TEXT    REFERENCES repo_candidates (id) ON DELETE RESTRICT,
    commit_algorithm      TEXT    NOT NULL CHECK (commit_algorithm IN ('sha1', 'sha256')),
    commit_oid            TEXT    NOT NULL,
    target_node_id        TEXT    REFERENCES nodes (id) ON DELETE RESTRICT,
    availability_check_id TEXT    REFERENCES availability_checks (id) ON DELETE RESTRICT,
    -- A dirty work tree, a branch or an unknown location is recorded as it is
    -- and keeps the whole record out of acceptance (§7.2).
    pinned                INTEGER NOT NULL DEFAULT 1 CHECK (pinned IN (0, 1)),
    note                  TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (evidence_id, repo_id),
    CHECK ((commit_algorithm = 'sha1' AND length(commit_oid) = 40 AND commit_oid NOT GLOB '*[^0-9a-f]*') OR
           (commit_algorithm = 'sha256' AND length(commit_oid) = 64 AND commit_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK (delivery_id IS NULL OR candidate_id IS NULL),
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (candidate_id, repo_id) REFERENCES repo_candidates (id, repo_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER evidence_repo_inputs_same_task BEFORE INSERT ON evidence_repo_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence repository input must belong to the same task and project')
    WHERE NOT EXISTS (
        SELECT 1 FROM evidence e
         WHERE e.id = NEW.evidence_id AND e.task_id = NEW.task_id AND e.project_id = NEW.project_id);
END;

CREATE TRIGGER evidence_repo_inputs_delivery_same_repo BEFORE INSERT ON evidence_repo_inputs
BEGIN
    SELECT RAISE(ABORT, 'a delivery input must be a delivery of this task and repository')
    WHERE NEW.delivery_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM deliveries d
           WHERE d.id = NEW.delivery_id AND d.task_id = NEW.task_id AND d.repo_id = NEW.repo_id);
END;

CREATE TRIGGER evidence_repo_inputs_availability_matches BEFORE INSERT ON evidence_repo_inputs
BEGIN
    SELECT RAISE(ABORT, 'availability proof must be about this commit on this node')
    WHERE NEW.availability_check_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM availability_checks c
           WHERE c.id = NEW.availability_check_id
             AND c.commit_oid = NEW.commit_oid
             AND c.target_node_id = NEW.target_node_id);
END;

CREATE TRIGGER evidence_repo_inputs_no_update BEFORE UPDATE ON evidence_repo_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_repo_inputs is append only');
END;

CREATE TRIGGER evidence_repo_inputs_no_delete BEFORE DELETE ON evidence_repo_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_repo_inputs is append only');
END;

-- Which acceptance item revisions an evidence record answers. The composite key
-- points at the exact revision, so revising an item is a visible dependency
-- change instead of an implicit reinterpretation.
CREATE TABLE evidence_item_inputs (
    evidence_id   TEXT    NOT NULL REFERENCES evidence (id) ON DELETE RESTRICT,
    item_id       TEXT    NOT NULL,
    item_revision INTEGER NOT NULL CHECK (item_revision > 0),
    task_id       TEXT    NOT NULL,
    PRIMARY KEY (evidence_id, item_id),
    FOREIGN KEY (item_id, item_revision, task_id) REFERENCES acceptance_item_revisions (item_id, revision, task_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER evidence_item_inputs_same_task BEFORE INSERT ON evidence_item_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence item input must belong to the same task')
    WHERE NOT EXISTS (SELECT 1 FROM evidence e WHERE e.id = NEW.evidence_id AND e.task_id = NEW.task_id);
END;

CREATE TRIGGER evidence_item_inputs_no_update BEFORE UPDATE ON evidence_item_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_item_inputs is append only');
END;

CREATE TRIGGER evidence_item_inputs_no_delete BEFORE DELETE ON evidence_item_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_item_inputs is append only');
END;

-- The fixed material versions a review was carried out against, so a later
-- material revision can be computed to have invalidated exactly this report.
CREATE TABLE evidence_material_inputs (
    evidence_id      TEXT    NOT NULL REFERENCES evidence (id) ON DELETE RESTRICT,
    material_id      TEXT    NOT NULL,
    material_revision INTEGER NOT NULL CHECK (material_revision > 0),
    project_id       TEXT    NOT NULL,
    content_digest   TEXT    NOT NULL CHECK (length(content_digest) = 64),
    PRIMARY KEY (evidence_id, material_id),
    FOREIGN KEY (material_id, material_revision) REFERENCES material_versions (material_id, revision) ON DELETE RESTRICT,
    FOREIGN KEY (material_id, project_id) REFERENCES materials (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER evidence_material_inputs_no_update BEFORE UPDATE ON evidence_material_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_material_inputs is append only');
END;

CREATE TRIGGER evidence_material_inputs_no_delete BEFORE DELETE ON evidence_material_inputs
BEGIN
    SELECT RAISE(ABORT, 'evidence_material_inputs is append only');
END;

-- Validity is a projection with its own cause history (§3.2).
CREATE TABLE evidence_validity_changes (
    id            TEXT    PRIMARY KEY,
    evidence_id   TEXT    NOT NULL REFERENCES evidence (id) ON DELETE RESTRICT,
    from_state    TEXT    NOT NULL CHECK (from_state IN ('new', 'current', 'stale', 'unverified')),
    to_state      TEXT    NOT NULL CHECK (to_state IN ('current', 'stale', 'unverified')),
    cause         TEXT    NOT NULL CHECK (length(trim(cause)) > 0),
    task_revision INTEGER NOT NULL CHECK (task_revision > 0),
    created_at    INTEGER NOT NULL
) STRICT;

CREATE INDEX evidence_validity_changes_by_evidence ON evidence_validity_changes (evidence_id, created_at);

CREATE TRIGGER evidence_validity_changes_no_update BEFORE UPDATE ON evidence_validity_changes
BEGIN
    SELECT RAISE(ABORT, 'evidence_validity_changes is append only');
END;

CREATE TRIGGER evidence_validity_changes_no_delete BEFORE DELETE ON evidence_validity_changes
BEGIN
    SELECT RAISE(ABORT, 'evidence_validity_changes is append only');
END;

-- ---------------------------------------------------------------------------
-- Evidence conflicts: two contradictory results for the same item, inputs and
-- verification scope. Every member stays readable and the review is traceable.
-- ---------------------------------------------------------------------------

CREATE TABLE evidence_conflicts (
    id            TEXT    PRIMARY KEY,
    task_id       TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    item_id       TEXT    NOT NULL,
    item_revision INTEGER NOT NULL CHECK (item_revision > 0),
    scope_ref     TEXT    NOT NULL CHECK (length(trim(scope_ref)) > 0),
    state         TEXT    NOT NULL CHECK (state IN ('open', 'resolved')),
    created_at    INTEGER NOT NULL,
    resolved_at   INTEGER,
    CHECK (state = 'open' OR resolved_at IS NOT NULL),
    FOREIGN KEY (item_id, item_revision, task_id) REFERENCES acceptance_item_revisions (item_id, revision, task_id) ON DELETE RESTRICT
) STRICT;

-- At most one open conflict per item and scope: a third contradictory report
-- joins the open conflict instead of opening a second one.
CREATE UNIQUE INDEX one_open_conflict_per_scope ON evidence_conflicts (item_id, item_revision, scope_ref)
    WHERE state = 'open';

CREATE TRIGGER evidence_conflicts_no_delete BEFORE DELETE ON evidence_conflicts
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflicts cannot be deleted');
END;

CREATE TRIGGER evidence_conflicts_immutable BEFORE UPDATE ON evidence_conflicts
WHEN NEW.id IS NOT OLD.id
  OR NEW.task_id IS NOT OLD.task_id
  OR NEW.item_id IS NOT OLD.item_id
  OR NEW.item_revision IS NOT OLD.item_revision
  OR NEW.scope_ref IS NOT OLD.scope_ref
  OR NEW.created_at IS NOT OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflict is immutable except for its state');
END;

CREATE TRIGGER evidence_conflicts_no_reopen BEFORE UPDATE OF state ON evidence_conflicts
WHEN OLD.state = 'resolved' AND NEW.state = 'open'
BEGIN
    SELECT RAISE(ABORT, 'a resolved conflict never reopens; a new contradiction opens a new conflict');
END;

CREATE TABLE evidence_conflict_members (
    conflict_id TEXT NOT NULL REFERENCES evidence_conflicts (id) ON DELETE RESTRICT,
    evidence_id TEXT NOT NULL REFERENCES evidence (id) ON DELETE RESTRICT,
    added_at    INTEGER NOT NULL,
    PRIMARY KEY (conflict_id, evidence_id)
) STRICT;

CREATE TRIGGER evidence_conflict_members_same_task BEFORE INSERT ON evidence_conflict_members
BEGIN
    SELECT RAISE(ABORT, 'conflict member must belong to the same task')
    WHERE NOT EXISTS (
        SELECT 1 FROM evidence_conflicts c, evidence e
         WHERE c.id = NEW.conflict_id AND e.id = NEW.evidence_id AND e.task_id = c.task_id);
END;

CREATE TRIGGER evidence_conflict_members_no_update BEFORE UPDATE ON evidence_conflict_members
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflict_members is append only');
END;

CREATE TRIGGER evidence_conflict_members_no_delete BEFORE DELETE ON evidence_conflict_members
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflict_members is append only');
END;

-- How a conflict was resolved: which human reviewed it, when, why, and whether a
-- newer report replaces the contradictory one. A supersedes link alone never
-- resolves anything, so this row is what an acceptance depends on.
CREATE TABLE evidence_conflict_reviews (
    id             TEXT    PRIMARY KEY,
    conflict_id    TEXT    NOT NULL REFERENCES evidence_conflicts (id) ON DELETE RESTRICT,
    decision       TEXT    NOT NULL CHECK (decision IN ('superseded_by_retest', 'environment_issue', 'report_no_longer_applicable')),
    reason         TEXT    NOT NULL CHECK (length(trim(reason)) > 0),
    reviewer_id    TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    reviewed_at    INTEGER NOT NULL,
    replacement_id TEXT    REFERENCES evidence (id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER evidence_conflict_reviews_same_task BEFORE INSERT ON evidence_conflict_reviews
BEGIN
    SELECT RAISE(ABORT, 'a conflict member must belong to the same task as the conflict')
    WHERE NEW.replacement_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM evidence_conflicts c, evidence e
           WHERE c.id = NEW.conflict_id AND e.id = NEW.replacement_id AND e.task_id = c.task_id);
END;

CREATE TRIGGER evidence_conflict_reviews_no_update BEFORE UPDATE ON evidence_conflict_reviews
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflict_reviews is append only');
END;

CREATE TRIGGER evidence_conflict_reviews_no_delete BEFORE DELETE ON evidence_conflict_reviews
BEGIN
    SELECT RAISE(ABORT, 'evidence_conflict_reviews is append only');
END;

-- ---------------------------------------------------------------------------
-- Acceptance: an immutable snapshot plus the explicit decision history.
-- ---------------------------------------------------------------------------

CREATE TABLE acceptance_snapshots (
    id            TEXT    PRIMARY KEY,
    task_id       TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    task_revision INTEGER NOT NULL CHECK (task_revision > 0),
    snapshot_json TEXT    NOT NULL,
    digest        TEXT    NOT NULL CHECK (length(digest) = 64),
    review_token  TEXT    NOT NULL CHECK (length(review_token) BETWEEN 16 AND 200),
    actor_id      TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    accepted_at   INTEGER NOT NULL,
    UNIQUE (task_id, task_revision)
) STRICT;

CREATE TRIGGER acceptance_snapshots_no_update BEFORE UPDATE ON acceptance_snapshots
BEGIN
    SELECT RAISE(ABORT, 'acceptance_snapshots is append only');
END;

CREATE TRIGGER acceptance_snapshots_no_delete BEFORE DELETE ON acceptance_snapshots
BEGIN
    SELECT RAISE(ABORT, 'acceptance_snapshots is append only');
END;

CREATE TABLE task_decisions (
    id              TEXT    PRIMARY KEY,
    task_id         TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    action          TEXT    NOT NULL CHECK (action IN ('accepted', 'rejected', 'reopened', 'cancelled', 'archived')),
    reason          TEXT    NOT NULL DEFAULT '',
    revision_before INTEGER NOT NULL CHECK (revision_before > 0),
    revision_after  INTEGER NOT NULL CHECK (revision_after > 0),
    snapshot_id     TEXT    REFERENCES acceptance_snapshots (id) ON DELETE RESTRICT,
    actor_id        TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at      INTEGER NOT NULL,
    CHECK (action <> 'accepted' OR snapshot_id IS NOT NULL),
    CHECK (revision_after >= revision_before)
) STRICT;

CREATE INDEX task_decisions_by_task ON task_decisions (task_id, created_at);

CREATE TRIGGER task_decisions_snapshot_same_task BEFORE INSERT ON task_decisions
BEGIN
    SELECT RAISE(ABORT, 'snapshot must belong to the same task')
    WHERE NEW.snapshot_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM acceptance_snapshots s
           WHERE s.id = NEW.snapshot_id AND s.task_id = NEW.task_id);
END;

CREATE TRIGGER task_decisions_no_update BEFORE UPDATE ON task_decisions
BEGIN
    SELECT RAISE(ABORT, 'task_decisions is append only');
END;

CREATE TRIGGER task_decisions_no_delete BEFORE DELETE ON task_decisions
BEGIN
    SELECT RAISE(ABORT, 'task_decisions is append only');
END;

-- ---------------------------------------------------------------------------
-- Availability checks can name a candidate as well as a delivery, exactly one
-- of the two (§3.2). A candidate check proves the object exists where a joint
-- verification will be run.
-- ---------------------------------------------------------------------------

ALTER TABLE availability_checks ADD COLUMN candidate_id TEXT REFERENCES repo_candidates (id) ON DELETE RESTRICT;

CREATE TRIGGER availability_checks_one_subject BEFORE INSERT ON availability_checks
BEGIN
    SELECT RAISE(ABORT, 'an availability check names exactly one delivery or one candidate')
    WHERE (NEW.delivery_id IS NULL) = (NEW.candidate_id IS NULL);
END;
