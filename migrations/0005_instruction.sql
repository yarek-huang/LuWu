-- 0005 instruction: the first task instruction of a run — its single delivery
-- claim and the append-only readiness checks that explain why it was not sent.
--
-- Rules kept from §6.1 ("首条任务指令如何送达") of
-- docs/implementation/个人版实施方案-v0.1.md:
--   * starting the process is one thing, delivering the first instruction is
--     another. `launch_attempts` records the single process start; this table
--     records the single instruction delivery. Neither implies the other, so a
--     run that started once still has no delivered instruction until this row
--     exists;
--   * `run_instruction_deliveries.run_id` is UNIQUE: the claim can be written
--     once per run. A second writer (a second click, a restart, a retry of the
--     same step) hits the constraint instead of sending again;
--   * once the claim exists its state may only move forward to a recorded
--     outcome — acknowledged or unknown — and never back. A lost receipt is
--     unknown, not "not sent", and it never becomes sendable again;
--   * containment: the row records the verified target session (address +
--     created_ms + pid) and the digest of the exact text that was sent, so
--     "who received what" is evidence and the body never has to be kept;
--   * the delivery claim is only written when the session was observed ready.
--     A check that found it not ready writes a `run_instruction_checks` row and
--     nothing else, so no claim, no send and no in-flight operation exists;
--   * `run_instruction_checks` is append only: it is the record of what was
--     observed, not a state to be edited.

-- ---------------------------------------------------------------------------
-- The single delivery claim of one run
-- ---------------------------------------------------------------------------

CREATE TABLE run_instruction_deliveries (
    id             TEXT    PRIMARY KEY,
    -- UNIQUE: one claim per run, for the whole life of the run.
    run_id         TEXT    NOT NULL UNIQUE REFERENCES runs (id) ON DELETE RESTRICT,
    node_id        TEXT    NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    -- claimed  = the claim was written and the one delivery call was made;
    -- acknowledged = the runtime returned a receipt;
    -- unknown  = the claim was written and no usable receipt came back. It is
    --            never read as "not sent".
    state          TEXT    NOT NULL CHECK (state IN ('claimed', 'acknowledged', 'unknown')),
    -- The verified target session: the address alone is not an identity.
    target_address TEXT    NOT NULL,
    target_created INTEGER NOT NULL,
    target_pid     INTEGER NOT NULL CHECK (target_pid > 0),
    -- What was sent, by digest and size. The body stays in the blob store.
    content_digest TEXT    NOT NULL CHECK (length(content_digest) = 64 AND content_digest NOT GLOB '*[^0-9a-f]*'),
    content_bytes  INTEGER NOT NULL CHECK (content_bytes > 0),
    -- Why the session was judged ready, as observed, not as inferred.
    ready_evidence TEXT    NOT NULL,
    claimed_at     INTEGER NOT NULL,
    sent_at        INTEGER,
    receipt_json   TEXT,
    detail         TEXT    NOT NULL DEFAULT '',
    recorded_at    INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    CHECK (updated_at >= recorded_at),
    CHECK (state = 'claimed' OR sent_at IS NOT NULL),
    UNIQUE (id, run_id)
) STRICT;

CREATE INDEX run_instruction_deliveries_by_node ON run_instruction_deliveries (node_id, recorded_at);

CREATE TRIGGER run_instruction_deliveries_no_delete BEFORE DELETE ON run_instruction_deliveries
BEGIN
    SELECT RAISE(ABORT, 'run_instruction_deliveries cannot be deleted');
END;

-- Once the delivery claim exists it never goes back to a state before it: a
-- restart has no permission to deliver the first instruction again.
CREATE TRIGGER run_instruction_deliveries_no_rewind BEFORE UPDATE ON run_instruction_deliveries
WHEN OLD.state IN ('acknowledged', 'unknown') AND NEW.state <> OLD.state
BEGIN
    SELECT RAISE(ABORT, 'a recorded instruction delivery outcome is final');
END;

-- The claim itself is immutable: the run, the node, the target session and the
-- content digest it was claimed for never change afterwards.
CREATE TRIGGER run_instruction_deliveries_claim_immutable BEFORE UPDATE ON run_instruction_deliveries
WHEN NEW.run_id <> OLD.run_id
     OR NEW.node_id <> OLD.node_id
     OR NEW.target_address <> OLD.target_address
     OR NEW.target_created <> OLD.target_created
     OR NEW.target_pid <> OLD.target_pid
     OR NEW.content_digest <> OLD.content_digest
     OR NEW.content_bytes <> OLD.content_bytes
     OR NEW.claimed_at <> OLD.claimed_at
BEGIN
    SELECT RAISE(ABORT, 'an instruction delivery claim is immutable');
END;

-- ---------------------------------------------------------------------------
-- Readiness checks: what was observed before deciding not to send
-- ---------------------------------------------------------------------------

CREATE TABLE run_instruction_checks (
    id           TEXT    PRIMARY KEY,
    run_id       TEXT    NOT NULL REFERENCES runs (id) ON DELETE RESTRICT,
    node_id      TEXT    NOT NULL,
    -- ready / not_ready / already_delivered: the verdict of this observation.
    verdict      TEXT    NOT NULL CHECK (verdict IN ('ready', 'not_ready', 'already_delivered')),
    -- A check never sends anything, so it also records when the flow refused
    -- before even observing: cancelled / isolated / no_session / content.
    stage        TEXT    NOT NULL CHECK (stage IN ('observe', 'refuse', 'deliver')),
    refused_by   TEXT    NOT NULL DEFAULT '',
    reasons_json TEXT    NOT NULL,
    observed_at  INTEGER NOT NULL,
    recorded_at  INTEGER NOT NULL,
    CHECK (recorded_at >= observed_at)
) STRICT;

CREATE INDEX run_instruction_checks_by_run ON run_instruction_checks (run_id, recorded_at);

CREATE TRIGGER run_instruction_checks_no_update BEFORE UPDATE ON run_instruction_checks
BEGIN
    SELECT RAISE(ABORT, 'run_instruction_checks is append only');
END;

CREATE TRIGGER run_instruction_checks_no_delete BEFORE DELETE ON run_instruction_checks
BEGIN
    SELECT RAISE(ABORT, 'run_instruction_checks cannot be deleted');
END;
