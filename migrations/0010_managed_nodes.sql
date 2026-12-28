-- 0010 managed nodes: the centrally provisioned node connection, the assembly
-- jobs and their steps, and the repository distributions a project sends to a
-- node (issue #60, v0.2.0).
--
-- v0.1 stopped at "the operator prepares each node by hand and registers what
-- they found". This migration adds the records the central service needs when it
-- is the one that connects, verifies, installs and distributes — without
-- weakening a single red line of the earlier versions:
--
--   * a managed connection is opt-in per node. A `managed_node_profiles` row
--     exists only because a person explicitly registered a host, a port, a user
--     and a host key they verified themselves; nothing scans, adopts or
--     auto-trusts a host. `host_key` is therefore NOT NULL: there is no
--     trust-on-first-use row, a fingerprint is never filled in by the service;
--   * the pinned connection never changes in place. host, port, user, host key,
--     connection_ref and node_id are frozen by a trigger: a different machine
--     behind the same node id is a conflict for a person to resolve, never a
--     silent replacement;
--   * a job request is frozen when it is submitted and every step is appended
--     in order. A finished state never changes again and no job or step is ever
--     deleted, so "what was sent to which node, by whom, when and with what
--     outcome" stays answerable;
--   * one node runs at most one unfinished job: the partial unique index is the
--     mutual exclusion, so two submissions, a retry and a distribution can
--     never write to the same node at the same time. `unknown` is part of that
--     set on purpose — a job whose outcome was lost with a restarted process
--     keeps the node blocked until a person resolves it;
--   * the exclusion holds across the two writers of a node: a node with an
--     active run refuses a new provision job, and a node whose assembly is not
--     released (queued, running or unknown) refuses a new active run;
--   * `unknown` is the state of a job interrupted by a process death. Such a
--     job is only reconciled in the control service's own records, never
--     replayed against the node, and never pushed back to queued or running;
--   * nothing here stores a secret. `credential_ref` is a reference to a
--     credential recorded outside this database, `host_key` is a public host
--     key, and no column can hold a private key, a password or a token.

-- ---------------------------------------------------------------------------
-- The explicitly registered managed connection of one node
-- ---------------------------------------------------------------------------

CREATE TABLE managed_node_profiles (
    -- One managed connection per node: a node id names one machine, so it has
    -- one pinned entry point here. Other entry points stay manual.
    node_id        TEXT    PRIMARY KEY REFERENCES nodes (id) ON DELETE RESTRICT,
    -- The node_endpoints row this managed connection belongs to.
    connection_ref TEXT    NOT NULL CHECK (length(trim(connection_ref)) > 0),
    host           TEXT    NOT NULL CHECK (length(trim(host)) > 0),
    port           INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    ssh_user       TEXT    NOT NULL CHECK (length(trim(ssh_user)) > 0),
    -- A reference, never a credential: the name of a credential recorded
    -- outside this database (an ssh agent key, an external helper). The
    -- service stores the name only.
    credential_ref TEXT    NOT NULL DEFAULT '',
    -- The public host key a person verified by hand. Required: there is no
    -- "trust on first use" row.
    host_key       TEXT    NOT NULL CHECK (length(trim(host_key)) > 0),
    -- The node's allowed root as it was when the connection was registered.
    -- The install and the distribution are confined to it; the node itself
    -- re-checks every path.
    allowed_root   TEXT    NOT NULL CHECK (length(trim(allowed_root)) > 0),
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    CHECK (updated_at >= created_at)
) STRICT;

CREATE UNIQUE INDEX managed_node_profile_by_ref
    ON managed_node_profiles (connection_ref);

-- A managed connection is pinned. Changing the machine behind a node (a new
-- host, another port or account, or another host key) is not an edit of this
-- row: it is a different connection, and it must be declared explicitly so no
-- job can be redirected to another machine by an UPDATE nobody saw.
CREATE TRIGGER managed_node_profiles_pinned BEFORE UPDATE ON managed_node_profiles
BEGIN
    SELECT RAISE(ABORT, 'a managed connection is pinned: host, port, user, host key, connection_ref and node_id never change')
    WHERE NEW.node_id <> OLD.node_id
       OR NEW.connection_ref <> OLD.connection_ref
       OR NEW.host <> OLD.host
       OR NEW.port <> OLD.port
       OR NEW.ssh_user <> OLD.ssh_user
       OR NEW.host_key <> OLD.host_key
       OR NEW.allowed_root <> OLD.allowed_root
       OR NEW.created_at <> OLD.created_at;
END;

-- The registration is a fact about a person's decision, so it is not deleted
-- either: the record of what was trusted stays readable.
CREATE TRIGGER managed_node_profiles_no_delete BEFORE DELETE ON managed_node_profiles
BEGIN
    SELECT RAISE(ABORT, 'a managed connection registration is never deleted');
END;

-- ---------------------------------------------------------------------------
-- Assembly jobs
-- ---------------------------------------------------------------------------

-- `node_provision` installs what a blank node needs (the runtime, git, a coding
-- CLI) and then re-observes the node. `repo_distribution` brings one logical
-- repository of a project to one path on one node at a fixed commit.
CREATE TABLE provision_jobs (
    id              TEXT    PRIMARY KEY,
    kind            TEXT    NOT NULL CHECK (kind IN ('node_provision', 'repo_distribution')),
    node_id         TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    project_id      TEXT    REFERENCES projects (id) ON DELETE RESTRICT,
    repo_id         TEXT,
    state           TEXT    NOT NULL
                            CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'unknown')),
    -- The failure a person reads. Empty while there is nothing to report.
    error           TEXT    NOT NULL DEFAULT '',
    -- What the node reported after a successful distribution: its HEAD and
    -- whether its working tree has changes. NULL means "not observed".
    head            TEXT    CHECK (head IS NULL OR
                                   (length(head) IN (40, 64) AND head NOT GLOB '*[^0-9a-f]*')),
    dirty           INTEGER CHECK (dirty IS NULL OR dirty IN (0, 1)),
    -- The pending binding a distribution produced, if any. A binding is never
    -- confirmed by a job: the person still confirms it.
    binding_id      TEXT    REFERENCES bindings (id) ON DELETE RESTRICT,
    -- The frozen request. Nothing below may change after the insert.
    path            TEXT    NOT NULL DEFAULT '',
    remote          TEXT    NOT NULL DEFAULT '',
    -- The commit the caller named: a full object id, or the name of a
    -- branch/tag the central service resolves to one before it fetches.
    ref             TEXT    NOT NULL DEFAULT '',
    -- The pinned commit. It is set once — at submission when the caller named
    -- an object id, or by the resolve step before any bundle is built — and
    -- never changes afterwards, so what reaches the node is exactly the commit
    -- that was resolved, never "whatever the branch points at by then".
    oid             TEXT    NOT NULL DEFAULT ''
                    CHECK (oid = '' OR (length(oid) IN (40, 64) AND oid NOT GLOB '*[^0-9a-f]*')),
    credential_ref  TEXT    NOT NULL DEFAULT '',
    packages_json   TEXT    NOT NULL DEFAULT '[]',
    -- Digest of the whole request, so the same submission is recognisable as
    -- the same submission and a differing one as a conflict.
    request_digest  TEXT    NOT NULL CHECK (length(request_digest) > 0),
    -- The job this one retries. A retry is always a new row, never a rewind of
    -- the failed one.
    retry_of        TEXT    REFERENCES provision_jobs (id) ON DELETE RESTRICT,
    created_by      TEXT    REFERENCES actors (id) ON DELETE RESTRICT,
    created_at      INTEGER NOT NULL,
    started_at      INTEGER,
    finished_at     INTEGER,
    updated_at      INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    CHECK (finished_at IS NULL OR finished_at >= created_at),
    -- A node assembly always installs something and belongs to no project; a
    -- distribution always names a project, a repository, a path and a commit.
    CHECK ((kind = 'node_provision' AND project_id IS NULL AND repo_id IS NULL
            AND packages_json <> '[]')
        OR (kind = 'repo_distribution' AND project_id IS NOT NULL AND repo_id IS NOT NULL
            AND length(trim(path)) > 0 AND length(trim(remote)) > 0
            AND length(trim(ref)) > 0)),
    -- A job that reached a final state says when it did.
    CHECK (state NOT IN ('succeeded', 'failed', 'cancelled') OR finished_at IS NOT NULL)
) STRICT;

-- One unfinished job per node. This is the mutual exclusion of the whole
-- feature: two submissions, a retry next to a running job or a distribution
-- while an assembly is still under way are refused by SQLite itself.
--
-- `unknown` counts as unfinished on purpose. A job whose outcome was lost with
-- the process it was running in has neither succeeded nor failed, and the node
-- must not receive a second write before a person has resolved that.
CREATE UNIQUE INDEX one_unfinished_provision_job_per_node
    ON provision_jobs (node_id)
 WHERE state IN ('queued', 'running', 'unknown');

CREATE INDEX provision_jobs_by_node ON provision_jobs (node_id, created_at);
CREATE INDEX provision_jobs_by_project ON provision_jobs (project_id, created_at);
CREATE INDEX provision_jobs_by_retry ON provision_jobs (retry_of);

-- The other half of the same lock. The index above refuses a second job of a
-- node; these triggers close the pair, so "one writer per node" also holds
-- between a provision job and a dispatched run:
--
--   * a node with an active run refuses a new job. Installing the toolchain or
--     writing a distribution under a running agent would change the scene the
--     agent is reading;
--   * a node with a queued, running or unknown job refuses a new active run.
--     `unknown` is included on purpose: a job whose outcome was lost with a
--     restart keeps the node blocked until a person resolves it here, so a
--     restart can never slip a dispatch past an unresolved assembly.
CREATE TRIGGER provision_jobs_node_has_no_active_run BEFORE INSERT ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a node with an active run refuses a provision job')
    WHERE EXISTS (
        SELECT 1 FROM runs r
         WHERE r.node_id = NEW.node_id
           AND r.active = 1);
END;

CREATE TRIGGER runs_node_assembly_unreleased BEFORE INSERT ON runs
BEGIN
    SELECT RAISE(ABORT, 'the node has an unfinished provision job: no active run is dispatched to it')
    WHERE NEW.active = 1
      AND EXISTS (
          SELECT 1 FROM provision_jobs p
           WHERE p.node_id = NEW.node_id
             AND p.state IN ('queued', 'running', 'unknown'));
END;

-- Naming the node later is the same act as naming it at insert: a run is never
-- repointed onto a node an unfinished job still holds.
CREATE TRIGGER runs_node_assembly_unreleased_repoint BEFORE UPDATE OF node_id ON runs
BEGIN
    SELECT RAISE(ABORT, 'the node has an unfinished provision job: no run is pointed at it')
    WHERE NEW.node_id IS NOT NULL
      AND COALESCE(NEW.node_id, '') <> COALESCE(OLD.node_id, '')
      AND EXISTS (
          SELECT 1 FROM provision_jobs p
           WHERE p.node_id = NEW.node_id
             AND p.state IN ('queued', 'running', 'unknown'));
END;

-- The request of a job is frozen: what was sent is never edited afterwards. A
-- different request is a different job.
CREATE TRIGGER provision_jobs_request_frozen BEFORE UPDATE ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a provision job request is frozen')
    WHERE NEW.id <> OLD.id
       OR NEW.kind <> OLD.kind
       OR NEW.node_id <> OLD.node_id
       OR COALESCE(NEW.project_id, '') <> COALESCE(OLD.project_id, '')
       OR COALESCE(NEW.repo_id, '') <> COALESCE(OLD.repo_id, '')
       OR NEW.path <> OLD.path
       OR NEW.remote <> OLD.remote
       OR NEW.ref <> OLD.ref
       OR NEW.credential_ref <> OLD.credential_ref
       OR NEW.packages_json <> OLD.packages_json
       OR NEW.request_digest <> OLD.request_digest
       OR COALESCE(NEW.retry_of, '') <> COALESCE(OLD.retry_of, '')
       OR COALESCE(NEW.created_by, '') <> COALESCE(OLD.created_by, '')
       OR NEW.created_at <> OLD.created_at;
END;

-- The pinned commit is written once. A job submitted with a branch or tag name
-- has its object id resolved by the first step and pinned here; from then on it
-- is the only commit this job may fetch, bundle and check the node against.
CREATE TRIGGER provision_jobs_oid_pinned_once BEFORE UPDATE OF oid ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a pinned commit never changes')
    WHERE OLD.oid <> '' AND NEW.oid <> OLD.oid;
    SELECT RAISE(ABORT, 'a pinned commit must be a complete object id')
    WHERE OLD.oid = '' AND NEW.oid <> ''
      AND (length(NEW.oid) NOT IN (40, 64) OR NEW.oid GLOB '*[^0-9a-f]*');
END;

-- A finished job is history: it never moves again.
CREATE TRIGGER provision_jobs_terminal_is_final BEFORE UPDATE ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a finished provision job never changes again')
    WHERE OLD.state IN ('succeeded', 'failed', 'cancelled')
      AND (NEW.state <> OLD.state OR NEW.error <> OLD.error OR NEW.finished_at IS NOT OLD.finished_at);
END;

-- State only moves forward. A job that is running cannot be pushed back to
-- queued to be executed twice.
CREATE TRIGGER provision_jobs_no_rewind BEFORE UPDATE OF state ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a provision job cannot go back to queued')
    WHERE NEW.state = 'queued' AND OLD.state <> 'queued';
END;

-- A job whose outcome was lost with a restart is resolved here, in this
-- database, and never put back into execution: its last remote write may
-- already have landed, so a second run of the same steps is exactly the double
-- write this feature forbids. The only move forward is the final state a person
-- decided after looking at the node (a retry is a new row, and it re-observes
-- the node first).
CREATE TRIGGER provision_jobs_unknown_is_never_replayed BEFORE UPDATE OF state ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'a job of unknown outcome is resolved in the control records only, never replayed against the node')
    WHERE OLD.state = 'unknown'
      AND NEW.state NOT IN ('unknown', 'succeeded', 'failed', 'cancelled');
END;

-- The node a job writes to is only ever read from `nodes`: an unknown node
-- cannot receive a job, and a job never outlives it by being repointed.
CREATE TRIGGER provision_jobs_distribution_same_project BEFORE INSERT ON provision_jobs
WHEN NEW.kind = 'repo_distribution'
BEGIN
    SELECT RAISE(ABORT, 'the distribution repository and node must belong to the project workspace')
    WHERE NOT EXISTS (
        SELECT 1
          FROM repositories r
          JOIN projects p ON p.id = r.project_id
          JOIN nodes n ON n.id = NEW.node_id
         WHERE r.id = NEW.repo_id
           AND r.project_id = NEW.project_id
           AND n.workspace_id = p.workspace_id);
END;

CREATE TRIGGER provision_jobs_no_delete BEFORE DELETE ON provision_jobs
BEGIN
    SELECT RAISE(ABORT, 'provision jobs are never deleted');
END;

-- ---------------------------------------------------------------------------
-- Job steps
-- ---------------------------------------------------------------------------

-- The steps of one job, in the order they are executed. They are written with
-- the job, so a person sees the whole plan before the first write reaches the
-- node, and each step carries what happened to it.
CREATE TABLE provision_job_steps (
    job_id     TEXT    NOT NULL REFERENCES provision_jobs (id) ON DELETE RESTRICT,
    ordinal    INTEGER NOT NULL CHECK (ordinal > 0),
    name       TEXT    NOT NULL CHECK (length(trim(name)) > 0),
    state      TEXT    NOT NULL
                       CHECK (state IN ('pending', 'running', 'succeeded', 'failed', 'skipped', 'cancelled')),
    -- Sanitized text: a failure sentence or what the step observed. Never a
    -- credential, never a command line with an argument a person did not see.
    detail     TEXT    NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK (updated_at >= created_at),
    PRIMARY KEY (job_id, ordinal),
    UNIQUE (job_id, name)
) STRICT;

CREATE TRIGGER provision_job_steps_frozen BEFORE UPDATE ON provision_job_steps
BEGIN
    SELECT RAISE(ABORT, 'a provision step keeps its job, order and name')
    WHERE NEW.job_id <> OLD.job_id OR NEW.ordinal <> OLD.ordinal
       OR NEW.name <> OLD.name OR NEW.created_at <> OLD.created_at;
END;

-- A step that finished is left alone; the next step is the next row.
CREATE TRIGGER provision_job_steps_final BEFORE UPDATE ON provision_job_steps
BEGIN
    SELECT RAISE(ABORT, 'a finished provision step never changes again')
    WHERE OLD.state IN ('succeeded', 'failed', 'skipped', 'cancelled')
      AND (NEW.state <> OLD.state OR NEW.detail <> OLD.detail);
END;

CREATE TRIGGER provision_job_steps_no_rewind BEFORE UPDATE OF state ON provision_job_steps
BEGIN
    SELECT RAISE(ABORT, 'a provision step cannot go back to pending')
    WHERE NEW.state = 'pending' AND OLD.state <> 'pending';
END;

CREATE TRIGGER provision_job_steps_no_delete BEFORE DELETE ON provision_job_steps
BEGIN
    SELECT RAISE(ABORT, 'provision job steps are never deleted');
END;
