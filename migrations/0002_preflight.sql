-- 0002 preflight: nodes and their entry points, manual project configuration
-- (bindings, materials, bots with immutable versions, tasks, assignments with
-- prerequisites) plus the immutable context snapshot and the preflight
-- confirmation credential.
--
-- Rules kept from §3 of docs/implementation/个人版实施方案-v0.1.md:
--   * business ids are server generated UUIDs, never paths or names;
--   * times are UTC milliseconds;
--   * every ownership edge is NOT NULL ... ON DELETE RESTRICT;
--   * cross project membership is enforced with composite foreign keys and
--     triggers, not with a single column reference;
--   * immutable records (capability snapshots, bot versions, material
--     versions, task/assignment revisions, snapshots, preflights) are appended
--     and rejected on UPDATE by triggers;
--   * an observation always carries its source: a trusted node observation is
--     never confused with what a client typed in.

-- ---------------------------------------------------------------------------
-- Nodes and their entry points
-- ---------------------------------------------------------------------------

CREATE TABLE nodes (
    id                     TEXT    PRIMARY KEY,
    workspace_id           TEXT    NOT NULL REFERENCES workspaces (id) ON DELETE RESTRICT,
    owner_actor_id         TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    display_name           TEXT    NOT NULL CHECK (length(trim(display_name)) > 0),
    identity_state         TEXT    NOT NULL CHECK (identity_state IN ('unverified', 'confirmed')),
    os                     TEXT    NOT NULL CHECK (os IN ('linux', 'darwin', 'windows', 'unknown')),
    allowed_root           TEXT    NOT NULL CHECK (length(trim(allowed_root)) > 0),
    -- Which capability snapshot may be presented as the trusted observation of
    -- this node. Only a node_observed snapshot is ever referenced here.
    capability_snapshot_id TEXT,
    revision               INTEGER NOT NULL CHECK (revision > 0),
    created_at             INTEGER NOT NULL,
    updated_at             INTEGER NOT NULL,
    archived_at            INTEGER,
    CHECK (updated_at >= created_at),
    UNIQUE (id, workspace_id)
) STRICT;

CREATE INDEX nodes_by_workspace ON nodes (workspace_id);

-- One node can have several verified entry points (ssh host, socket, relay).
-- An entry point address belongs to exactly one node: sharing an address
-- between two nodes is a conflict, never a silent merge (§5.5).
CREATE TABLE node_endpoints (
    id                    TEXT    PRIMARY KEY,
    node_id               TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    connection_ref        TEXT    NOT NULL CHECK (length(trim(connection_ref)) > 0),
    identity_evidence_ref TEXT    NOT NULL DEFAULT '',
    state                 TEXT    NOT NULL CHECK (state IN ('pending', 'verified', 'rejected')),
    verified_at           INTEGER,
    revision              INTEGER NOT NULL CHECK (revision > 0),
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    UNIQUE (node_id, connection_ref),
    UNIQUE (id, node_id)
) STRICT;

CREATE UNIQUE INDEX one_node_per_endpoint_address ON node_endpoints (connection_ref);

-- An append-only record of what was observed about a node. `source` is the
-- distinction the whole preflight depends on:
--   * node_observed  - produced by talking to the node's runtime; the only
--                      source that can confirm identity, capability or a tool;
--   * client_report  - typed in by a person; kept for the record and displayed,
--                      but never treated as proof of anything.
CREATE TABLE capability_snapshots (
    id                   TEXT    PRIMARY KEY,
    node_id              TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    endpoint_id          TEXT    REFERENCES node_endpoints (id) ON DELETE RESTRICT,
    connection_ref       TEXT    NOT NULL CHECK (length(trim(connection_ref)) > 0),
    connection_epoch     TEXT    NOT NULL CHECK (length(trim(connection_epoch)) > 0),
    runtime_instance_ref TEXT    NOT NULL DEFAULT '',
    generation           INTEGER NOT NULL DEFAULT 0,
    version              TEXT    NOT NULL DEFAULT '',
    methods_json         TEXT    NOT NULL DEFAULT '[]',
    features_json        TEXT    NOT NULL DEFAULT '[]',
    tools_json           TEXT    NOT NULL DEFAULT '[]',
    schema_digest        TEXT    NOT NULL DEFAULT '',
    schema_matches       INTEGER NOT NULL CHECK (schema_matches IN (0, 1)),
    decision             TEXT    NOT NULL CHECK (decision IN ('compatible', 'degraded', 'rejected', 'unavailable')),
    missing_json         TEXT    NOT NULL DEFAULT '[]',
    degradations_json    TEXT    NOT NULL DEFAULT '[]',
    result               TEXT    NOT NULL CHECK (result IN ('pass', 'blocked', 'unknown')),
    source               TEXT    NOT NULL CHECK (source IN ('node_observed', 'client_report')),
    reported_by          TEXT    REFERENCES actors (id) ON DELETE RESTRICT,
    note                 TEXT    NOT NULL DEFAULT '',
    observed_at          INTEGER NOT NULL,
    recorded_at          INTEGER NOT NULL,
    -- A client report always names the person who wrote it; a node
    -- observation names the connection it came from, never an actor.
    CHECK ((source = 'client_report' AND reported_by IS NOT NULL) OR
           (source = 'node_observed' AND reported_by IS NULL))
) STRICT;

CREATE INDEX capability_snapshots_by_node ON capability_snapshots (node_id, recorded_at);

CREATE TRIGGER capability_snapshots_no_update BEFORE UPDATE ON capability_snapshots
BEGIN
    SELECT RAISE(ABORT, 'capability_snapshots is append only');
END;

CREATE TRIGGER capability_snapshots_no_delete BEFORE DELETE ON capability_snapshots
BEGIN
    SELECT RAISE(ABORT, 'capability_snapshots is append only');
END;

-- The node may only point at a snapshot that belongs to it and that was
-- actually observed on the node.
CREATE TRIGGER nodes_capability_snapshot_matches BEFORE UPDATE OF capability_snapshot_id ON nodes
BEGIN
    SELECT RAISE(ABORT, 'capability snapshot must be a node observation of this node')
    WHERE NEW.capability_snapshot_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM capability_snapshots s
           WHERE s.id = NEW.capability_snapshot_id
             AND s.node_id = NEW.id
             AND s.source = 'node_observed');
END;

-- ---------------------------------------------------------------------------
-- Manual project configuration: aliases, bindings, materials
-- ---------------------------------------------------------------------------

-- One trusted remote identifies exactly one logical repository inside a
-- project. Two logical repositories that happen to share a remote (a fork, a
-- mirror, a rename) are never merged by name or by remote.
CREATE UNIQUE INDEX one_repository_per_remote ON repository_aliases (project_id, trusted_remote);

-- A logical repository in one project, checked out at one place on one node.
CREATE TABLE bindings (
    id               TEXT    PRIMARY KEY,
    project_id       TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    repo_id          TEXT    NOT NULL,
    node_id          TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    canonical_path   TEXT    NOT NULL CHECK (length(trim(canonical_path)) > 0),
    path_key         TEXT    NOT NULL CHECK (length(trim(path_key)) > 0),
    state            TEXT    NOT NULL CHECK (state IN ('pending', 'confirmed')),
    observed_head    TEXT,
    observed_dirty   INTEGER CHECK (observed_dirty IS NULL OR observed_dirty IN (0, 1)),
    observed_at      INTEGER,
    revision         INTEGER NOT NULL CHECK (revision > 0),
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    archived_at      INTEGER,
    CHECK (updated_at >= created_at),
    CHECK (observed_head IS NULL OR
           (length(observed_head) IN (40, 64) AND observed_head NOT GLOB '*[^0-9a-f]*')),
    UNIQUE (project_id, repo_id, node_id),
    UNIQUE (node_id, path_key),
    UNIQUE (id, project_id),
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX bindings_by_node ON bindings (node_id);

-- The binding lives in the workspace that owns the project, so a node of
-- another workspace can never be bound. A single column reference would let a
-- cross workspace row through.
CREATE TRIGGER bindings_same_workspace BEFORE INSERT ON bindings
BEGIN
    SELECT RAISE(ABORT, 'binding node must belong to the workspace of the project')
    WHERE NOT EXISTS (
        SELECT 1 FROM nodes n JOIN projects p ON p.id = NEW.project_id
         WHERE n.id = NEW.node_id AND n.workspace_id = p.workspace_id);
END;

-- Project, bot and task materials. The content itself lives in the local
-- restricted blob directory; the database keeps the digest, the size and the
-- human confirmation (§7.1).
CREATE TABLE materials (
    id               TEXT    PRIMARY KEY,
    project_id       TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    scope            TEXT    NOT NULL CHECK (scope IN ('project', 'bot', 'task')),
    name             TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    source_ref       TEXT    NOT NULL DEFAULT '',
    sensitivity      TEXT    NOT NULL CHECK (sensitivity IN ('normal', 'sensitive')),
    current_revision INTEGER NOT NULL CHECK (current_revision > 0),
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    UNIQUE (project_id, name),
    UNIQUE (id, project_id)
) STRICT;

CREATE TABLE material_versions (
    id             TEXT    PRIMARY KEY,
    material_id    TEXT    NOT NULL,
    project_id     TEXT    NOT NULL,
    revision       INTEGER NOT NULL CHECK (revision > 0),
    content_digest TEXT    NOT NULL CHECK (length(content_digest) = 64),
    byte_size      INTEGER NOT NULL CHECK (byte_size >= 0),
    blob_ref       TEXT    NOT NULL CHECK (length(trim(blob_ref)) > 0),
    note           TEXT    NOT NULL DEFAULT '',
    confirmed_by   TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at     INTEGER NOT NULL,
    UNIQUE (material_id, revision),
    UNIQUE (id, project_id),
    FOREIGN KEY (material_id, project_id) REFERENCES materials (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER material_versions_no_update BEFORE UPDATE ON material_versions
BEGIN
    SELECT RAISE(ABORT, 'material_versions is append only');
END;

CREATE TRIGGER material_versions_no_delete BEFORE DELETE ON material_versions
BEGIN
    SELECT RAISE(ABORT, 'material_versions is append only');
END;

-- Reading a sensitive material into a run needs an explicit authorisation that
-- names the exact version. A new version is a new material as far as
-- authorisation is concerned: it starts unauthorised.
CREATE TABLE material_authorizations (
    id                TEXT    PRIMARY KEY,
    material_id       TEXT    NOT NULL,
    material_revision INTEGER NOT NULL CHECK (material_revision > 0),
    content_digest    TEXT    NOT NULL CHECK (length(content_digest) = 64),
    actor_id          TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    reason            TEXT    NOT NULL DEFAULT '',
    authorized_at     INTEGER NOT NULL,
    revoked_at        INTEGER,
    UNIQUE (material_id, material_revision),
    FOREIGN KEY (material_id, material_revision) REFERENCES material_versions (material_id, revision) ON DELETE RESTRICT
) STRICT;

-- ---------------------------------------------------------------------------
-- Bots and their immutable versions
-- ---------------------------------------------------------------------------

CREATE TABLE bots (
    id                 TEXT    PRIMARY KEY,
    project_id         TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    name               TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    enabled            INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    max_concurrency    INTEGER NOT NULL CHECK (max_concurrency > 0),
    current_version_id TEXT,
    revision           INTEGER NOT NULL CHECK (revision > 0),
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    archived_at        INTEGER,
    CHECK (updated_at >= created_at),
    UNIQUE (project_id, name),
    UNIQUE (id, project_id)
) STRICT;

CREATE TABLE bot_versions (
    id             TEXT    PRIMARY KEY,
    bot_id         TEXT    NOT NULL,
    project_id     TEXT    NOT NULL,
    number         INTEGER NOT NULL CHECK (number > 0),
    config_json    TEXT    NOT NULL,
    content_digest TEXT    NOT NULL CHECK (length(content_digest) = 64),
    created_by     TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at     INTEGER NOT NULL,
    UNIQUE (bot_id, number),
    UNIQUE (id, bot_id),
    UNIQUE (id, project_id),
    FOREIGN KEY (bot_id, project_id) REFERENCES bots (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER bot_versions_no_update BEFORE UPDATE ON bot_versions
BEGIN
    SELECT RAISE(ABORT, 'bot_versions is append only');
END;

CREATE TRIGGER bot_versions_no_delete BEFORE DELETE ON bot_versions
BEGIN
    SELECT RAISE(ABORT, 'bot_versions is append only');
END;

-- `current_version_id` must point at a version of the same bot (§3.3).
CREATE TRIGGER bots_current_version_same_bot BEFORE UPDATE OF current_version_id ON bots
BEGIN
    SELECT RAISE(ABORT, 'current_version_id must belong to this bot')
    WHERE NEW.current_version_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM bot_versions v WHERE v.id = NEW.current_version_id AND v.bot_id = NEW.id);
END;

-- Which materials a bot version selects, and how large the rendered context
-- budget is allowed to be. Both live in the version and are frozen with it.
CREATE TABLE bot_version_materials (
    bot_version_id TEXT    NOT NULL,
    project_id     TEXT    NOT NULL,
    material_id    TEXT    NOT NULL,
    required       INTEGER NOT NULL CHECK (required IN (0, 1)),
    ordinal        INTEGER NOT NULL CHECK (ordinal > 0),
    PRIMARY KEY (bot_version_id, material_id),
    UNIQUE (bot_version_id, ordinal),
    FOREIGN KEY (bot_version_id, project_id) REFERENCES bot_versions (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (material_id, project_id) REFERENCES materials (id, project_id) ON DELETE RESTRICT
) STRICT;

-- ---------------------------------------------------------------------------
-- Tasks, acceptance items and assignments
-- ---------------------------------------------------------------------------

CREATE TABLE tasks (
    id             TEXT    PRIMARY KEY,
    project_id     TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    owner_actor_id TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    title          TEXT    NOT NULL CHECK (length(trim(title)) > 0),
    goal           TEXT    NOT NULL CHECK (length(trim(goal)) > 0),
    state          TEXT    NOT NULL CHECK (state IN ('draft', 'ready', 'in_progress', 'in_review', 'accepted', 'rejected', 'cancelled', 'archived')),
    revision       INTEGER NOT NULL CHECK (revision > 0),
    scope_revision INTEGER NOT NULL CHECK (scope_revision > 0),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    archived_at    INTEGER,
    CHECK (updated_at >= created_at),
    UNIQUE (id, project_id)
) STRICT;

CREATE INDEX tasks_by_project ON tasks (project_id);

CREATE TABLE task_revisions (
    id            TEXT    PRIMARY KEY,
    task_id       TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    revision      INTEGER NOT NULL CHECK (revision > 0),
    snapshot_json TEXT    NOT NULL,
    reason        TEXT    NOT NULL DEFAULT '',
    created_by    TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at    INTEGER NOT NULL,
    UNIQUE (task_id, revision)
) STRICT;

CREATE TRIGGER task_revisions_no_update BEFORE UPDATE ON task_revisions
BEGIN
    SELECT RAISE(ABORT, 'task_revisions is append only');
END;

CREATE TRIGGER task_revisions_no_delete BEFORE DELETE ON task_revisions
BEGIN
    SELECT RAISE(ABORT, 'task_revisions is append only');
END;

CREATE TABLE acceptance_items (
    id               TEXT    PRIMARY KEY,
    task_id          TEXT    NOT NULL REFERENCES tasks (id) ON DELETE RESTRICT,
    stable_key       TEXT    NOT NULL CHECK (length(trim(stable_key)) > 0),
    current_revision INTEGER NOT NULL CHECK (current_revision > 0),
    retired_at       INTEGER,
    created_at       INTEGER NOT NULL,
    UNIQUE (task_id, stable_key),
    UNIQUE (id, task_id)
) STRICT;

CREATE TABLE acceptance_item_revisions (
    id                  TEXT    PRIMARY KEY,
    item_id             TEXT    NOT NULL,
    task_id             TEXT    NOT NULL,
    revision            INTEGER NOT NULL CHECK (revision > 0),
    text                TEXT    NOT NULL CHECK (length(trim(text)) > 0),
    required            INTEGER NOT NULL CHECK (required IN (0, 1)),
    verification_method TEXT    NOT NULL CHECK (verification_method IN ('automated_test', 'manual_test', 'manual_review', 'mixed')),
    input_kind          TEXT    NOT NULL CHECK (input_kind IN ('code', 'material', 'none')),
    change_reason       TEXT    NOT NULL DEFAULT '',
    created_by          TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at          INTEGER NOT NULL,
    UNIQUE (item_id, revision),
    UNIQUE (item_id, revision, task_id),
    FOREIGN KEY (item_id, task_id) REFERENCES acceptance_items (id, task_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER acceptance_item_revisions_no_update BEFORE UPDATE ON acceptance_item_revisions
BEGIN
    SELECT RAISE(ABORT, 'acceptance_item_revisions is append only');
END;

CREATE TRIGGER acceptance_item_revisions_no_delete BEFORE DELETE ON acceptance_item_revisions
BEGIN
    SELECT RAISE(ABORT, 'acceptance_item_revisions is append only');
END;

-- Required inputs of one acceptance item revision: logical repositories and
-- materials of the same project. The requirement is stored apart from what a
-- later report actually verified (§7.3).
CREATE TABLE acceptance_item_repos (
    item_id       TEXT NOT NULL,
    item_revision INTEGER NOT NULL,
    task_id       TEXT NOT NULL,
    project_id    TEXT NOT NULL,
    repo_id       TEXT NOT NULL,
    PRIMARY KEY (item_id, item_revision, repo_id),
    FOREIGN KEY (item_id, item_revision, task_id) REFERENCES acceptance_item_revisions (item_id, revision, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE TABLE acceptance_item_materials (
    item_id       TEXT NOT NULL,
    item_revision INTEGER NOT NULL,
    task_id       TEXT NOT NULL,
    project_id    TEXT NOT NULL,
    material_id   TEXT NOT NULL,
    PRIMARY KEY (item_id, item_revision, material_id),
    FOREIGN KEY (item_id, item_revision, task_id) REFERENCES acceptance_item_revisions (item_id, revision, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (material_id, project_id) REFERENCES materials (id, project_id) ON DELETE RESTRICT
) STRICT;

-- One piece of work inside a task. `binding_id` may be NULL only for the
-- material/design review case (§7.3); a code assignment must be bound, which
-- the preflight checks rather than the column.
CREATE TABLE assignments (
    id                  TEXT    PRIMARY KEY,
    task_id             TEXT    NOT NULL,
    project_id          TEXT    NOT NULL,
    bot_id              TEXT    NOT NULL,
    binding_id          TEXT,
    required            INTEGER NOT NULL CHECK (required IN (0, 1)),
    goal                TEXT    NOT NULL CHECK (length(trim(goal)) > 0),
    expected_delivery   TEXT    NOT NULL DEFAULT '',
    revision            INTEGER NOT NULL CHECK (revision > 0),
    current_delivery_id TEXT,
    review_state        TEXT    NOT NULL CHECK (review_state IN ('none', 'pending', 'passed', 'rejected')),
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    retired_at          INTEGER,
    CHECK (updated_at >= created_at),
    UNIQUE (id, task_id),
    UNIQUE (id, project_id),
    FOREIGN KEY (task_id, project_id) REFERENCES tasks (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (bot_id, project_id) REFERENCES bots (id, project_id) ON DELETE RESTRICT,
    FOREIGN KEY (binding_id, project_id) REFERENCES bindings (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX assignments_by_task ON assignments (task_id);

CREATE TABLE assignment_revisions (
    id            TEXT    PRIMARY KEY,
    assignment_id TEXT    NOT NULL REFERENCES assignments (id) ON DELETE RESTRICT,
    revision      INTEGER NOT NULL CHECK (revision > 0),
    snapshot_json TEXT    NOT NULL,
    reason        TEXT    NOT NULL DEFAULT '',
    created_by    TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at    INTEGER NOT NULL,
    UNIQUE (assignment_id, revision)
) STRICT;

CREATE TRIGGER assignment_revisions_no_update BEFORE UPDATE ON assignment_revisions
BEGIN
    SELECT RAISE(ABORT, 'assignment_revisions is append only');
END;

CREATE TRIGGER assignment_revisions_no_delete BEFORE DELETE ON assignment_revisions
BEGIN
    SELECT RAISE(ABORT, 'assignment_revisions is append only');
END;

-- Start requirements of an assignment revision. A satisfied prerequisite is
-- still not a start authorisation: it only lets the user confirm.
CREATE TABLE assignment_prerequisites (
    id                     TEXT    PRIMARY KEY,
    assignment_id          TEXT    NOT NULL REFERENCES assignments (id) ON DELETE RESTRICT,
    assignment_revision    INTEGER NOT NULL CHECK (assignment_revision > 0),
    kind                   TEXT    NOT NULL CHECK (kind IN ('upstream_delivered', 'delivery_confirmed', 'version_available')),
    upstream_assignment_id TEXT    REFERENCES assignments (id) ON DELETE RESTRICT,
    delivery_id            TEXT    REFERENCES deliveries (id) ON DELETE RESTRICT,
    required_oid           TEXT,
    target_node_id         TEXT    REFERENCES nodes (id) ON DELETE RESTRICT,
    note                   TEXT    NOT NULL DEFAULT '',
    created_at             INTEGER NOT NULL,
    CHECK (
        (kind = 'upstream_delivered'
            AND upstream_assignment_id IS NOT NULL AND delivery_id IS NULL
            AND required_oid IS NULL AND target_node_id IS NULL) OR
        (kind = 'delivery_confirmed'
            AND delivery_id IS NOT NULL AND required_oid IS NULL AND target_node_id IS NULL) OR
        (kind = 'version_available'
            AND required_oid IS NOT NULL AND target_node_id IS NOT NULL AND length(required_oid) IN (40, 64)
            AND required_oid NOT GLOB '*[^0-9a-f]*')
    )
) STRICT;

CREATE UNIQUE INDEX prerequisites_once ON assignment_prerequisites
    (assignment_id, assignment_revision, kind,
     coalesce(upstream_assignment_id, ''), coalesce(delivery_id, ''),
     coalesce(required_oid, ''), coalesce(target_node_id, ''));

-- An upstream prerequisite must be another assignment of the same task. The
-- composite key cannot express this, so a trigger keeps the two rows in the
-- same task.
CREATE TRIGGER prerequisites_upstream_same_task BEFORE INSERT ON assignment_prerequisites
BEGIN
    SELECT RAISE(ABORT, 'upstream prerequisite must be an assignment of the same task')
    WHERE NEW.upstream_assignment_id IS NOT NULL
      AND NOT EXISTS (
          SELECT 1 FROM assignments u, assignments a
           WHERE u.id = NEW.upstream_assignment_id
             AND a.id = NEW.assignment_id
             AND u.task_id = a.task_id);
END;

CREATE TRIGGER prerequisites_no_self_reference BEFORE INSERT ON assignment_prerequisites
BEGIN
    SELECT RAISE(ABORT, 'an assignment cannot depend on itself')
    WHERE NEW.upstream_assignment_id IS NOT NULL AND NEW.upstream_assignment_id = NEW.assignment_id;
END;

-- ---------------------------------------------------------------------------
-- Deliveries: only the subset the prerequisites of #16 need. Candidate sets,
-- evidence, reviews and acceptance belong to the delivery and acceptance
-- tickets and build on these rows.
-- ---------------------------------------------------------------------------

CREATE TABLE deliveries (
    id               TEXT    PRIMARY KEY,
    assignment_id    TEXT    NOT NULL,
    task_id          TEXT    NOT NULL,
    project_id       TEXT    NOT NULL,
    repo_id          TEXT    NOT NULL,
    source_run_id    TEXT,
    commit_algorithm TEXT    NOT NULL CHECK (commit_algorithm IN ('sha1', 'sha256')),
    commit_oid       TEXT    NOT NULL,
    summary          TEXT    NOT NULL CHECK (length(trim(summary)) > 0),
    location_ref     TEXT    NOT NULL DEFAULT '',
    state            TEXT    NOT NULL CHECK (state IN ('submitted', 'confirmed', 'rejected')),
    created_by       TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at       INTEGER NOT NULL,
    CHECK ((commit_algorithm = 'sha1' AND length(commit_oid) = 40 AND commit_oid NOT GLOB '*[^0-9a-f]*') OR
           (commit_algorithm = 'sha256' AND length(commit_oid) = 64 AND commit_oid NOT GLOB '*[^0-9a-f]*')),
    FOREIGN KEY (assignment_id, task_id) REFERENCES assignments (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (repo_id, project_id) REFERENCES repositories (id, project_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX deliveries_by_assignment ON deliveries (assignment_id);

CREATE TABLE delivery_reviews (
    id                  TEXT    PRIMARY KEY,
    delivery_id         TEXT    NOT NULL REFERENCES deliveries (id) ON DELETE RESTRICT,
    decision            TEXT    NOT NULL CHECK (decision IN ('pass', 'reject')),
    actor_id            TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    task_revision       INTEGER NOT NULL,
    assignment_revision INTEGER NOT NULL,
    reason              TEXT    NOT NULL CHECK (length(trim(reason)) > 0),
    created_at          INTEGER NOT NULL
) STRICT;

CREATE TRIGGER delivery_reviews_no_update BEFORE UPDATE ON delivery_reviews
BEGIN
    SELECT RAISE(ABORT, 'delivery_reviews is append only');
END;

-- Whether a commit actually exists on a target node. A client claim is stored
-- for the record but never satisfies a `version_available` prerequisite.
CREATE TABLE availability_checks (
    id                TEXT    PRIMARY KEY,
    delivery_id       TEXT    REFERENCES deliveries (id) ON DELETE RESTRICT,
    target_node_id    TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    commit_algorithm  TEXT    NOT NULL CHECK (commit_algorithm IN ('sha1', 'sha256')),
    commit_oid        TEXT    NOT NULL,
    location_revision TEXT    NOT NULL DEFAULT '',
    method            TEXT    NOT NULL CHECK (method IN ('node_git_cat_file', 'operator_attestation', 'client_claim')),
    result            TEXT    NOT NULL CHECK (result IN ('available', 'blocked', 'unknown')),
    source            TEXT    NOT NULL CHECK (source IN ('node_observed', 'client_report')),
    proof_ref         TEXT    NOT NULL DEFAULT '',
    recorded_by       TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    checked_at        INTEGER NOT NULL,
    CHECK ((commit_algorithm = 'sha1' AND length(commit_oid) = 40 AND commit_oid NOT GLOB '*[^0-9a-f]*') OR
           (commit_algorithm = 'sha256' AND length(commit_oid) = 64 AND commit_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK ((source = 'node_observed' AND method <> 'client_claim') OR
           (source = 'client_report' AND method = 'client_claim'))
) STRICT;

-- ---------------------------------------------------------------------------
-- Immutable context snapshot and the preflight confirmation credential
-- ---------------------------------------------------------------------------

-- The exact input set that was assembled and shown to the user: fixed config,
-- manifest, rendered digest, budget and omissions. Later edits to a bot, a
-- material or an assignment never rewrite this row.
CREATE TABLE input_snapshots (
    id                  TEXT    PRIMARY KEY,
    project_id          TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    task_id             TEXT    NOT NULL,
    assignment_id       TEXT    NOT NULL,
    assignment_revision INTEGER NOT NULL CHECK (assignment_revision > 0),
    task_revision       INTEGER NOT NULL CHECK (task_revision > 0),
    bot_id              TEXT    NOT NULL,
    bot_version_id      TEXT    NOT NULL,
    config_json         TEXT    NOT NULL,
    manifest_json       TEXT    NOT NULL,
    rendered_digest     TEXT    NOT NULL CHECK (length(rendered_digest) = 64),
    rendered_bytes      INTEGER NOT NULL CHECK (rendered_bytes >= 0),
    budget_json         TEXT    NOT NULL,
    omissions_json      TEXT    NOT NULL,
    created_at          INTEGER NOT NULL,
    FOREIGN KEY (assignment_id, task_id) REFERENCES assignments (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (bot_version_id, bot_id) REFERENCES bot_versions (id, bot_id) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER input_snapshots_no_update BEFORE UPDATE ON input_snapshots
BEGIN
    SELECT RAISE(ABORT, 'input_snapshots is append only');
END;

CREATE TRIGGER input_snapshots_no_delete BEFORE DELETE ON input_snapshots
BEGIN
    SELECT RAISE(ABORT, 'input_snapshots is append only');
END;

CREATE TABLE context_materials (
    id                TEXT    PRIMARY KEY,
    snapshot_id       TEXT    NOT NULL REFERENCES input_snapshots (id) ON DELETE RESTRICT,
    ordinal           INTEGER NOT NULL CHECK (ordinal > 0),
    source_ref        TEXT    NOT NULL DEFAULT '',
    source_revision   INTEGER NOT NULL CHECK (source_revision > 0),
    material_id       TEXT    NOT NULL,
    material_revision INTEGER NOT NULL CHECK (material_revision > 0),
    content_digest    TEXT    NOT NULL CHECK (length(content_digest) = 64),
    blob_ref          TEXT    NOT NULL CHECK (length(trim(blob_ref)) > 0),
    byte_size         INTEGER NOT NULL CHECK (byte_size >= 0),
    rendered_bytes    INTEGER NOT NULL CHECK (rendered_bytes >= 0),
    required          INTEGER NOT NULL CHECK (required IN (0, 1)),
    sensitivity       TEXT    NOT NULL CHECK (sensitivity IN ('normal', 'sensitive')),
    authorized        INTEGER NOT NULL CHECK (authorized IN (0, 1)),
    included          INTEGER NOT NULL CHECK (included IN (0, 1)),
    omission_reason   TEXT    NOT NULL DEFAULT '',
    UNIQUE (snapshot_id, ordinal),
    UNIQUE (snapshot_id, material_id),
    FOREIGN KEY (material_id, material_revision) REFERENCES material_versions (material_id, revision) ON DELETE RESTRICT
) STRICT;

CREATE TRIGGER context_materials_no_update BEFORE UPDATE ON context_materials
BEGIN
    SELECT RAISE(ABORT, 'context_materials is append only');
END;

CREATE TRIGGER context_materials_no_delete BEFORE DELETE ON context_materials
BEGIN
    SELECT RAISE(ABORT, 'context_materials is append only');
END;

-- The confirmation credential (§3.2, §4.2). Everything except
-- `consumed_by_request` is frozen: a stale or expired preflight cannot be
-- revived by editing it, only replaced by a new one.
CREATE TABLE preflights (
    id                     TEXT    PRIMARY KEY,
    project_id             TEXT    NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    task_id                TEXT    NOT NULL,
    assignment_id          TEXT    NOT NULL,
    assignment_revision    INTEGER NOT NULL CHECK (assignment_revision > 0),
    task_revision          INTEGER NOT NULL CHECK (task_revision > 0),
    bot_id                 TEXT    NOT NULL,
    bot_version_id         TEXT    NOT NULL,
    binding_id             TEXT,
    binding_revision       INTEGER,
    node_id                TEXT    REFERENCES nodes (id) ON DELETE RESTRICT,
    capability_snapshot_id TEXT    REFERENCES capability_snapshots (id) ON DELETE RESTRICT,
    snapshot_id            TEXT    NOT NULL REFERENCES input_snapshots (id) ON DELETE RESTRICT,
    baseline_algorithm     TEXT    NOT NULL CHECK (baseline_algorithm IN ('sha1', 'sha256')),
    baseline_oid           TEXT    NOT NULL,
    verdict                TEXT    NOT NULL CHECK (verdict IN ('ready', 'blocked')),
    plan_json              TEXT    NOT NULL,
    plan_digest            TEXT    NOT NULL CHECK (length(plan_digest) = 64),
    expires_at             INTEGER NOT NULL,
    consumed_by_request    TEXT,
    created_by             TEXT    NOT NULL REFERENCES actors (id) ON DELETE RESTRICT,
    created_at             INTEGER NOT NULL,
    CHECK ((baseline_algorithm = 'sha1' AND length(baseline_oid) = 40 AND baseline_oid NOT GLOB '*[^0-9a-f]*') OR
           (baseline_algorithm = 'sha256' AND length(baseline_oid) = 64 AND baseline_oid NOT GLOB '*[^0-9a-f]*')),
    CHECK (binding_id IS NULL OR binding_revision IS NOT NULL),
    FOREIGN KEY (assignment_id, task_id) REFERENCES assignments (id, task_id) ON DELETE RESTRICT,
    FOREIGN KEY (bot_version_id, bot_id) REFERENCES bot_versions (id, bot_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX preflights_by_assignment ON preflights (assignment_id, created_at);
CREATE INDEX preflight_by_digest ON preflights (assignment_id, plan_digest);

CREATE TRIGGER preflights_no_delete BEFORE DELETE ON preflights
BEGIN
    SELECT RAISE(ABORT, 'preflights cannot be deleted');
END;

CREATE TRIGGER preflights_immutable BEFORE UPDATE ON preflights
WHEN OLD.consumed_by_request IS NOT NULL
  OR NEW.id IS NOT OLD.id
  OR NEW.project_id IS NOT OLD.project_id
  OR NEW.task_id IS NOT OLD.task_id
  OR NEW.assignment_id IS NOT OLD.assignment_id
  OR NEW.assignment_revision IS NOT OLD.assignment_revision
  OR NEW.task_revision IS NOT OLD.task_revision
  OR NEW.bot_id IS NOT OLD.bot_id
  OR NEW.bot_version_id IS NOT OLD.bot_version_id
  OR NEW.binding_id IS NOT OLD.binding_id
  OR NEW.binding_revision IS NOT OLD.binding_revision
  OR NEW.node_id IS NOT OLD.node_id
  OR NEW.capability_snapshot_id IS NOT OLD.capability_snapshot_id
  OR NEW.snapshot_id IS NOT OLD.snapshot_id
  OR NEW.baseline_algorithm IS NOT OLD.baseline_algorithm
  OR NEW.baseline_oid IS NOT OLD.baseline_oid
  OR NEW.verdict IS NOT OLD.verdict
  OR NEW.plan_json IS NOT OLD.plan_json
  OR NEW.plan_digest IS NOT OLD.plan_digest
  OR NEW.expires_at IS NOT OLD.expires_at
  OR NEW.created_by IS NOT OLD.created_by
  OR NEW.created_at IS NOT OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'preflight is immutable except for consumed_by_request');
END;
