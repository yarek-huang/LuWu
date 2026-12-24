-- 0008 pairing credential: the single use credential a logged in end issues so
-- another end (a second browser, the desktop shell) can pair with this control
-- service and get a session of its own.
--
-- It is deliberately a separate table from session_bootstrap_tokens, because
-- the two are different things:
--   * a bootstrap credential is the operator's way back in after a restart. It
--     is printed to the trusted terminal, keeps an unkeyed digest so it
--     survives the process, and belongs to the installation;
--   * a pairing credential is issued by one live browser session for another
--     end. It belongs to the session that issued it, so logging that session
--     out (or rotating it, or letting it go idle) kills every unused pairing
--     credential with it. Its digest is derived from the per process instance
--     key like a session cookie or a WebSocket ticket, so nothing on disk can
--     be turned into the credential.
--
-- Rules kept from §3 and §6.4 of docs/implementation/个人版实施方案-v0.1.md:
--   * no table stores a credential: only `credential_hash`, an HMAC digest, is
--     written here. The plain value exists once, in the response of the click
--     that asked for it, and never in a log line, the database, the write
--     ahead log, a backup or a URL;
--   * a credential is single use: `used_at` is only ever set by the
--     conditional UPDATE that redeems it, so exactly one caller can win;
--   * a credential is short lived: `expires_at` is minutes away, not hours;
--   * a credential is never a session: redeeming it produces a new, separate
--     session with its own cookie and CSRF token, so the issuing end and the
--     paired end log out independently.

CREATE TABLE pairing_credentials (
    id                TEXT    PRIMARY KEY,
    installation_id   TEXT    NOT NULL,
    -- The browser session that asked for the credential (the "logged in end").
    -- Revoking that session invalidates the credential: it is the second half
    -- of "注销失效", the first half being the liveness check at redemption.
    issued_by_session TEXT    NOT NULL,
    credential_hash   BLOB    NOT NULL UNIQUE,
    created_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL,
    used_at           INTEGER,
    used_session_id   TEXT,
    revoked_at        INTEGER,
    revoked_reason    TEXT,
    CHECK (expires_at > created_at)
) STRICT;

-- The open credentials of one issuing session, which is what logout, rotation
-- and the "issue a new one" path all look up.
CREATE INDEX pairing_credentials_open
    ON pairing_credentials (issued_by_session, expires_at) WHERE used_at IS NULL;

-- At most one live pairing credential per issuing session. The database, not
-- the handler, is what guarantees it: issuing a new credential must retire the
-- previous open one in the same transaction, so a second click can never leave
-- two usable credentials behind.
CREATE UNIQUE INDEX pairing_credentials_one_open_per_session
    ON pairing_credentials (issued_by_session)
 WHERE used_at IS NULL AND revoked_at IS NULL;
