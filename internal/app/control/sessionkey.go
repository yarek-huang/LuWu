package control

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
)

// SessionKeyFile is the file in the data directory that holds the
// installation's session key: 32 random bytes, mode 0600.
//
// The key binds browser session cookies (browser_sessions.token_hash is an
// HMAC under it), so keeping it on disk lets a browser session outlive an
// ordinary restart — the operator is not logged out by a `docker compose
// restart` or a package upgrade.
//
// It is not an instance key: WS tickets and pairing credentials stay keyed by
// a random key generated per process and never written anywhere, so nothing a
// backup or the database holds can be turned into one of those.
const SessionKeyFile = "session.key"

// sessionKeyBytes is the length of a session key.
const sessionKeyBytes = 32

// newSessionKey returns 32 random bytes.
func newSessionKey() ([]byte, error) {
	key := make([]byte, sessionKeyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("control: generate session key: %w", err)
	}
	return key, nil
}

// loadOrCreateSessionKey reads the session key of a data directory. With
// rotate false an existing 32 byte key is reused; otherwise — and whenever the
// file is missing or malformed — a new key is generated and written. A rotate
// is what a fresh installation, a recovered copy and a restore all need: the
// sessions of the previous key must not survive.
func loadOrCreateSessionKey(dataDir string, rotate bool) ([]byte, error) {
	path := filepath.Join(dataDir, SessionKeyFile)
	if !rotate {
		if key, err := os.ReadFile(path); err == nil && len(key) == sessionKeyBytes {
			return key, nil
		}
	}
	key, err := newSessionKey()
	if err != nil {
		return nil, err
	}
	if err := writeSessionKey(dataDir, key); err != nil {
		return nil, err
	}
	return key, nil
}

// writeSessionKey atomically replaces the session key file, mode 0600. A
// half-written key would lock every session out unpredictably, so the bytes
// land through a temporary file and a rename.
func writeSessionKey(dataDir string, key []byte) error {
	if len(key) != sessionKeyBytes {
		return fmt.Errorf("control: session key must be %d bytes, got %d", sessionKeyBytes, len(key))
	}
	path := filepath.Join(dataDir, SessionKeyFile)
	tmp, err := os.CreateTemp(dataDir, ".luwu-session-key-*")
	if err != nil {
		return fmt.Errorf("control: create session key file: %w", err)
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("control: set session key permissions: %w", err)
	}
	if _, err := tmp.Write(key); err != nil {
		cleanup()
		return fmt.Errorf("control: write session key: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("control: sync session key: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("control: close session key: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("control: install session key: %w", err)
	}
	return nil
}

// removeSessionKey deletes the session key file. The next start generates a
// new one, so every cookie of the previous key is dead.
func removeSessionKey(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, SessionKeyFile))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("control: remove session key: %w", err)
	}
	return nil
}
