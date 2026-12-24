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

// TestStoreSnapshotRefusesADigestMismatchAndAnUnauthorizedLeak exercises the two
// guards that run before a snapshot is persisted: the recorded bytes must be
// the bytes the digest names, and a material the snapshot records as
// unauthorised must not appear in them.
func TestStoreSnapshotRefusesADigestMismatchAndAnUnauthorizedLeak(t *testing.T) {
	blobs, err := blob.New(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	server := &Server{deps: Deps{Blobs: blobs}}
	secret := "api_key=should-not-leak-into-the-plan"
	_, secretRef, secretSize, err := blobs.Put([]byte(secret))
	if err != nil {
		t.Fatalf("put secret: %v", err)
	}

	rendered := []byte("# task\nid: t\n\n## material 约定\nsomething\n")
	sum := sha256.Sum256(rendered)
	digest := hex.EncodeToString(sum[:])
	snapshot := preflight.Snapshot{
		Rendered:        rendered,
		RenderedDigest:  digest,
		RenderedBytes:   int64(len(rendered)),
		RenderedBlobRef: blob.RefPrefix + digest,
	}
	rows := []sqlite.SnapshotMaterial{{
		MaterialID: "m-secret", MaterialRevision: 1, BlobRef: secretRef, ByteSize: secretSize,
		Sensitivity: "sensitive", Authorized: false, Included: false, OmissionReason: preflight.OmitUnauthorized,
	}}

	// A snapshot whose bytes do not match its digest is refused before any row
	// is written: no transaction, no store, no blob.
	bad := snapshot
	bad.RenderedDigest = hex.EncodeToString(make([]byte, 32))
	if apiErr := server.storeSnapshot(context.Background(), nil, bad, rows); apiErr == nil {
		t.Fatal("a snapshot whose bytes do not match its digest was accepted")
	} else if apiErr.status < 500 || apiErr.Details["actual_digest"] == nil {
		t.Fatalf("digest mismatch error = %+v", apiErr)
	}
	short := snapshot
	short.RenderedBytes = int64(len(rendered)) + 1
	if apiErr := server.storeSnapshot(context.Background(), nil, short, rows); apiErr == nil {
		t.Fatal("a snapshot whose size does not match its bytes was accepted")
	}

	// An unauthorised material whose body reached the rendered document is
	// refused as well.
	leaked := append(append([]byte{}, rendered...), []byte(secret)...)
	leakSum := sha256.Sum256(leaked)
	leakDigest := hex.EncodeToString(leakSum[:])
	leaky := preflight.Snapshot{
		Rendered:        leaked,
		RenderedDigest:  leakDigest,
		RenderedBytes:   int64(len(leaked)),
		RenderedBlobRef: blob.RefPrefix + leakDigest,
	}
	apiErr := server.storeSnapshot(context.Background(), nil, leaky, rows)
	if apiErr == nil {
		t.Fatal("an unauthorised material in the rendered context was accepted")
	}
	if got := apiErr.Details["material_id"]; got != "m-secret" {
		t.Fatalf("leak error details = %v, want material_id m-secret", apiErr.Details)
	}

	// The same content is fine once the snapshot records it as authorised, and
	// a material that cannot be read cannot be leaked either.
	authorised := []sqlite.SnapshotMaterial{rows[0]}
	authorised[0].Authorized = true
	authorised[0].Included = true
	if apiErr := server.refuseUnauthorizedLeak(leaked, authorised); apiErr != nil {
		t.Fatalf("an authorised material was refused: %+v", apiErr)
	}
	gone := []sqlite.SnapshotMaterial{rows[0]}
	gone[0].BlobRef = blob.RefPrefix + hex.EncodeToString(make([]byte, 32))
	if apiErr := server.refuseUnauthorizedLeak(leaked, gone); apiErr != nil {
		t.Fatalf("an unreadable material was treated as a leak: %+v", apiErr)
	}
}
