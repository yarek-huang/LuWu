-- 0009 operator auth: long lived sessions without a lock-out, and an optional
-- administrator password for the browser entry.
--
-- Two changes, both about how the operator gets back into a running service:
--
--   * `session_bootstrap_tokens.until_first_session` marks a bootstrap
--     credential that stays valid until the first session exists. A fresh
--     installation (or a recovered copy that has never been logged into) has
--     no session yet, so a 30 minute credential could expire while the
--     operator is still setting the machine up — and the only way back in was
--     a restart. The credential is still single use and is retired the moment
--     any session is established (bootstrap or password), so it is a door that
--     closes behind the first person through it, not a permanent key.
--
--   * `operator_passwords` is a single row per installation holding a slow
--     hash (PBKDF2-HMAC-SHA256) of an optional administrator password. No row
--     means no password: the printed bootstrap credential is then the only
--     way in. Only the salt and the derived hash are stored — never the
--     password, never anything a log or an audit summary could echo.

ALTER TABLE session_bootstrap_tokens
    ADD COLUMN until_first_session INTEGER NOT NULL DEFAULT 0
        CHECK (until_first_session IN (0, 1));

CREATE TABLE operator_passwords (
    -- One row per installation: switching installation identity (restore, copy)
    -- leaves the old row behind, and it can never match the new identity.
    installation_id TEXT    PRIMARY KEY,
    algorithm       TEXT    NOT NULL CHECK (algorithm = 'pbkdf2-sha256'),
    iterations      INTEGER NOT NULL CHECK (iterations >= 1000),
    salt            BLOB    NOT NULL CHECK (length(salt) >= 16),
    password_hash   BLOB    NOT NULL CHECK (length(password_hash) = 32),
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    CHECK (updated_at >= created_at)
) STRICT;
