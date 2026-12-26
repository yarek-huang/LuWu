package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

// Derivation labels keep the credential families apart: a digest of one kind
// can never be replayed as another, even though all of them share one key.
const (
	labelSessionCookie = "luwu/session-cookie/v1"
	labelTicketHash    = "luwu/ws-ticket-hash/v1"
	labelTicketValue   = "luwu/ws-ticket-value/v1"
	// labelPairingHash is the stored form of a pairing credential. Unlike the
	// bootstrap credential printed to the terminal, a pairing credential is
	// issued by a live session and dies with it, so it can be keyed: after a
	// restart the digests of the previous process match nothing.
	labelPairingHash = "luwu/pairing-credential-hash/v1"
	// labelPairingValue derives the plain credential from the random id of its
	// row, so a pairing credential (like a WS ticket) exists in no table, log
	// line, backup or URL and there is still nothing to replay from disk.
	labelPairingValue = "luwu/pairing-credential-value/v1"
)

// instanceKeyBytes is the entropy of the per process credential key.
const instanceKeyBytes = 32

// instanceKey is the secret that binds the browser credentials of one running
// service process. It is generated when the HTTP entry is built and lives in
// memory only: it is never written to the database, a log line, a backup or a
// manifest.
//
// Two consequences follow, and both are wanted:
//
//   - a WebSocket ticket can be derived again from its row (session + random
//     ticket id) while the process runs, so a replay of the same request can
//     hand the very same ticket back without any store holding the plaintext;
//   - after a restart the key is gone, so the digests stored by the previous
//     process match nothing: old cookies and old tickets are refused and the
//     browser has to come back with the bootstrap credential the new process
//     printed to the terminal.
type instanceKey [instanceKeyBytes]byte

// newInstanceKey generates the key of one service instance.
func newInstanceKey() (instanceKey, error) {
	var key instanceKey
	if _, err := rand.Read(key[:]); err != nil {
		return instanceKey{}, fmt.Errorf("httpapi: generate instance key: %w", err)
	}
	return key, nil
}

// derive computes HMAC-SHA256 over a label and the parts, separated by NUL so
// two different splits of the same text cannot collide.
func (k instanceKey) derive(label string, parts ...string) []byte {
	return deriveWith(k[:], label, parts...)
}

// deriveWith is derive over an arbitrary key. It exists because the two key
// families of the service are not the same thing:
//
//   - the session cookie digest is keyed by the installation's session key
//     (session.key on disk when one is configured, the process key otherwise),
//     so a browser session can outlive an ordinary restart;
//   - every other credential — WS tickets and pairing credentials — is keyed by
//     the per process instance key and never by a key on disk, so nothing a
//     backup or the database holds can be turned into one of them.
func deriveWith(key []byte, label string, parts ...string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(label))
	for _, part := range parts {
		mac.Write([]byte{0})
		mac.Write([]byte(part))
	}
	return mac.Sum(nil)
}

// sessionDigest is the stored form of a session cookie. Only the digest is
// persisted (browser_sessions.token_hash); the cookie value never is.
//
// When the service was given a session key (control keeps one in session.key
// so ordinary restarts do not log the operator out), the digest is derived
// under that key; without one — a bare httpapi.New in a test — the process
// key is used, which is exactly the old behaviour.
func (s *Server) sessionDigest(cookieValue string) []byte {
	s.sessionMu.RLock()
	key := s.sessionKey
	s.sessionMu.RUnlock()
	if len(key) == sessionKeyBytes {
		return deriveWith(key, labelSessionCookie, cookieValue)
	}
	return s.key.derive(labelSessionCookie, cookieValue)
}

// ticketDigest is the stored form of a ticket (ws_tickets.ticket_hash).
func (s *Server) ticketDigest(plain string) []byte {
	return s.key.derive(labelTicketHash, plain)
}

// ticketCredential derives the plaintext of one ticket from the instance key,
// the session that owns it and the random ticket id, so a ticket is bound to
// exactly one session and the store only ever holds its digest.
//
// The plaintext is therefore reproducible for as long as this process lives —
// which is what lets a replay answer with the same ticket while it is still
// live — while nothing on disk (database, write ahead log, backup) holds it or
// can compute it.
func (s *Server) ticketCredential(sessionID, ticketID string) string {
	return base64.RawURLEncoding.EncodeToString(s.key.derive(labelTicketValue, sessionID, ticketID))
}

// pairingDigest is the stored form of a pairing credential
// (pairing_credentials.credential_hash). The credential itself is never a
// column of any table.
func (s *Server) pairingDigest(plain string) []byte {
	return s.key.derive(labelPairingHash, plain)
}

// pairingCredential derives the plaintext of one pairing credential from the
// instance key, the issuing session and the random row id. It is 256 bits of
// HMAC output, so nothing on disk can be turned into the credential, and the
// issuing response is the only place the value ever appears.
func (s *Server) pairingCredential(issuerSessionID, credentialID string) string {
	return base64.RawURLEncoding.EncodeToString(s.key.derive(labelPairingValue, issuerSessionID, credentialID))
}
