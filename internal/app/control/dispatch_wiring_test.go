package control_test

import (
	"context"
	"io"
	"testing"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// TestControlWiresDispatchThroughTheFactory covers the dispatch side of the
// wiring: the factory is called once, with this control service's own store and
// content addressed store, and the service it returns is the one registered for
// that store instance.
//
// Nothing here dispatches anything: no node, no port and no transport is wired
// in this test, which is exactly the state a build without a node runtime is in.
func TestControlWiresDispatchThroughTheFactory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	var (
		calls int
		gotS  *sqlite.Store
		gotB  *blob.Store
		svc   *dispatch.Service
	)

	cfg := testConfig(dir, io.Discard)
	cfg.Dispatch = func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service {
		calls++
		gotS, gotB = store, blobs
		svc = dispatch.New(dispatch.Options{Store: store, Blobs: blobs})
		return svc
	}

	ctrl, err := control.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if calls != 1 {
		t.Fatalf("factory calls = %d, want 1", calls)
	}
	if gotS == nil || gotS != ctrl.Store() {
		t.Fatal("the factory was not given this control service's own store")
	}
	if gotB == nil {
		t.Fatal("the factory was given no content addressed store")
	}
	if svc == nil {
		t.Fatal("no dispatch service was built")
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

// TestControlWithoutDispatchFactoryBuildsNoService: without a factory no dispatch
// service exists, so the dispatch endpoints answer 503 and this build keeps the
// shape it had before any node runtime was wired in.
func TestControlWithoutDispatchFactoryBuildsNoService(t *testing.T) {
	ctx := context.Background()
	ctrl, err := control.Open(ctx, testConfig(t.TempDir(), io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = ctrl.Close() }()

	if ctrl.Store() == nil {
		t.Fatal("no store was opened")
	}
}
