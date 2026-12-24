package httpapi

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// TestInstanceKeyIsPerProcessAndNeverPersisted pins the two properties the
// credential derivation rests on: every service instance has its own key, and
// that key is in memory only — no file of the data directory holds it.
func TestInstanceKeyIsPerProcessAndNeverPersisted(t *testing.T) {
	dir := t.TempDir()
	store, err := sqlite.Open(sqlite.Config{Path: filepath.Join(dir, "luwu.db"), Now: time.Now})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = store.Close() }()
	if _, err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	deps := Deps{Store: store, Now: time.Now}
	first, err := New(deps)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	second, err := New(deps)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	if first.key == second.key {
		t.Fatal("two service instances share one credential key")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list data dir: %v", err)
	}
	scanned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		scanned++
		if bytes.Contains(data, first.key[:]) {
			t.Errorf("the instance key is stored in %s", entry.Name())
		}
	}
	if scanned == 0 {
		t.Fatal("no files scanned, the assertion would be blind")
	}

	// Session and ticket digests are keyed, so a stored digest of the previous
	// process matches nothing after a restart.
	if bytes.Equal(first.sessionDigest("cookie"), hashCode("cookie")) {
		t.Error("the session digest ignores the instance key")
	}
	if bytes.Equal(first.ticketDigest("ticket"), hashCode("ticket")) {
		t.Error("the ticket digest ignores the instance key")
	}
	if first.sessionDigest("cookie") == nil {
		t.Error("the session digest is empty")
	}

	// A ticket value is bound to its session and to its random ticket id, and
	// to the instance that derived it.
	value := first.ticketCredential("session-1", "ticket-1")
	if value != first.ticketCredential("session-1", "ticket-1") {
		t.Error("the same ticket was not derived twice: a replay could not reissue it")
	}
	if value == first.ticketCredential("session-1", "ticket-2") {
		t.Error("two tickets of one session share a value")
	}
	if value == first.ticketCredential("session-2", "ticket-1") {
		t.Error("the ticket value is not bound to the session")
	}
	if value == second.ticketCredential("session-1", "ticket-1") {
		t.Error("another instance derived the same ticket value")
	}
}
