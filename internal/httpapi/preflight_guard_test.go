package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// TestStoreSnapshotRefusesADigestMismatchAndContradictoryRows exercises the two
// guards that run before a snapshot is persisted: the recorded bytes must be
// the bytes the digest names, and the recorded material decisions must not
// contradict themselves.
//
// There is deliberately no third guard that reads a material body back and
// looks for it inside the document: whether an unauthorised body stayed out is
// decided by the authorisation flag at the entry (resolveMaterials) and at
// assembly (preflight.Build), not by text comparison at the very end.
func TestStoreSnapshotRefusesADigestMismatchAndContradictoryRows(t *testing.T) {
	blobs, err := blob.New(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	server := &Server{deps: Deps{Blobs: blobs}}

	rendered := []byte("# task\nid: t\n\n## material 约定\nsomething\n")
	sum := sha256.Sum256(rendered)
	digest := hex.EncodeToString(sum[:])
	snapshot := preflight.Snapshot{
		Rendered:        rendered,
		RenderedDigest:  digest,
		RenderedBytes:   int64(len(rendered)),
		RenderedBlobRef: blob.RefPrefix + digest,
	}
	omitted := []sqlite.SnapshotMaterial{{
		MaterialID: "m-secret", MaterialRevision: 1,
		Sensitivity: "sensitive", Authorized: false, Included: false,
		OmissionReason: preflight.OmitUnauthorized,
	}}

	// A snapshot whose bytes do not match its digest is refused before any row
	// or object is written.
	bad := snapshot
	bad.RenderedDigest = hex.EncodeToString(make([]byte, 32))
	if apiErr := server.storeSnapshot(context.Background(), nil, bad, omitted); apiErr == nil {
		t.Fatal("a snapshot whose bytes do not match its digest was accepted")
	} else if apiErr.status < 500 || apiErr.Details["actual_digest"] == nil {
		t.Fatalf("digest mismatch error = %+v", apiErr)
	}
	short := snapshot
	short.RenderedBytes = int64(len(rendered)) + 1
	if apiErr := server.storeSnapshot(context.Background(), nil, short, omitted); apiErr == nil {
		t.Fatal("a snapshot whose size does not match its bytes was accepted")
	}

	// A row that claims an unauthorised material was rendered contradicts
	// itself; that is visible without opening the object at all.
	contradictory := omitted[0]
	contradictory.Included = true
	apiErr := server.storeSnapshot(context.Background(), nil, snapshot,
		[]sqlite.SnapshotMaterial{contradictory})
	if apiErr == nil {
		t.Fatal("a snapshot claiming an unauthorised material was rendered was accepted")
	}
	if got := apiErr.Details["material_id"]; got != "m-secret" {
		t.Fatalf("contradiction error details = %v, want material_id m-secret", apiErr.Details)
	}

	// Consistent rows pass the guard: one left out because it was not
	// authorised, and one rendered because it was.
	if apiErr := refuseContradictoryRows(omitted); apiErr != nil {
		t.Fatalf("an omitted unauthorised material was refused: %+v", apiErr)
	}
	included := omitted[0]
	included.Authorized = true
	included.Included = true
	included.OmissionReason = ""
	if apiErr := refuseContradictoryRows([]sqlite.SnapshotMaterial{included}); apiErr != nil {
		t.Fatalf("an authorised and rendered material was refused: %+v", apiErr)
	}
}
