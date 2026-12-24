package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// readSnapshotRecord reads the immutable rows one preflight recorded.
func (h *harness) readSnapshotRecord(t *testing.T, csrf, preflightID string) (snapshotID, renderedDigest string, renderedBytes int64, manifestJSON string, rows []sqlite.SnapshotMaterial) {
	t.Helper()
	ctx := context.Background()
	store := h.ctrl.Store()
	view := h.getPreflight(csrf, preflightID)
	snapshotID = fmt.Sprint(view["snapshot_id"])
	snapshot, err := store.InputSnapshot(ctx, store.Read(), snapshotID)
	if err != nil {
		t.Fatalf("read input snapshot: %v", err)
	}
	rows, err = store.SnapshotMaterials(ctx, store.Read(), snapshotID)
	if err != nil {
		t.Fatalf("read snapshot materials: %v", err)
	}
	return snapshotID, snapshot.RenderedDigest, snapshot.RenderedBytes, snapshot.ManifestJSON, rows
}

// archivedRender reads the rendered context a snapshot names back out of the
// local blob store.
func (h *harness) archivedRender(t *testing.T, digest string) []byte {
	t.Helper()
	blobs, err := blob.New(h.dataDir)
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	body, err := blobs.Get(digest)
	if err != nil {
		t.Fatalf("read rendered context %s: %v", digest, err)
	}
	return body
}

// TestArchivedRenderedContextIsTheRenderedBytesAndCarriesNoUnauthorizedContent
// covers §7.1: the snapshot keeps the exact rendered document, its declared
// digest and size describe those bytes, and a sensitive material that was not
// authorised never appears in them.
func TestArchivedRenderedContextIsTheRenderedBytesAndCarriesNoUnauthorizedContent(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "渲染快照项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	secret, _ := h.mustCreateMaterial(csrf, projectID, "密钥", "sensitive", testSensitive)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	// The secret material is still unauthorised, so the plan is blocked.
	first := h.mustPreflight(csrf, assignmentID, 1, nil)
	if fmt.Sprint(planOf(t, first)["verdict"]) != "blocked" {
		t.Fatalf("verdict = %v, want blocked until the sensitive material is authorised", planOf(t, first)["verdict"])
	}
	snapshotID, digest, size, manifest, rows := h.readSnapshotRecord(t, csrf, fmt.Sprint(first["preflight_id"]))

	rendered := h.archivedRender(t, digest)
	if int64(len(rendered)) != size {
		t.Fatalf("archived context is %d bytes, the snapshot says %d", len(rendered), size)
	}
	// The digest itself is not the content: a 64 byte hex string archived in
	// place of the document is exactly the defect this asserts against.
	if len(rendered) == 64 && string(rendered) == digest {
		t.Fatal("the archived context is the digest, not the rendered document")
	}
	sum := sha256.Sum256(rendered)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("archived context digest = %s, the snapshot says %s", hex.EncodeToString(sum[:]), digest)
	}
	// The manifest names where the bytes live, under the manifest digest the
	// plan recorded.
	if want := blob.RefPrefix + digest; !strings.Contains(manifest, want) {
		t.Fatalf("the manifest does not record the rendered context reference %s: %s", want, manifest)
	}
	// The rendered document is the assembled context: the authorised material
	// body and the acceptance scope are in it.
	body := string(rendered)
	if !strings.Contains(body, testConvention) {
		t.Fatalf("the rendered context does not carry the authorised material:\n%s", body)
	}
	if !strings.Contains(body, "接口测试通过") {
		t.Fatalf("the rendered context does not carry the acceptance scope:\n%s", body)
	}
	// …and the unauthorised secret is nowhere in it, only its name and digest.
	if strings.Contains(body, testSensitive) {
		t.Fatalf("an unauthorised sensitive material leaked into the rendered context:\n%s", body)
	}
	for _, row := range rows {
		if row.MaterialID != secret {
			continue
		}
		if row.Authorized || row.Included {
			t.Fatalf("the frozen row for %s claims authorized=%t included=%t", row.MaterialID, row.Authorized, row.Included)
		}
		if row.OmissionReason != "sensitive_unauthorized" {
			t.Fatalf("omission_reason = %q, want sensitive_unauthorized", row.OmissionReason)
		}
	}
	if strings.Contains(fmt.Sprint(first["plan"]), testSensitive) {
		t.Fatal("the unauthorised secret appears in the recorded plan")
	}

	h.runSub(t, "authorising the exact version renders it, and the earlier context stays as it was", func(t *testing.T, h *harness) {
		if resp := h.mustAuthorizeMaterial(csrf, secret, 1, true); resp.status != http.StatusCreated {
			t.Fatalf("authorize: status=%d body=%s", resp.status, resp.body)
		}
		second := h.mustPreflight(csrf, assignmentID, 1, nil)
		if fmt.Sprint(planOf(t, second)["verdict"]) != "ready" {
			t.Fatalf("blockers after authorising = %v", blockerCodesOf(t, planOf(t, second)))
		}
		_, digest2, size2, _, _ := h.readSnapshotRecord(t, csrf, fmt.Sprint(second["preflight_id"]))
		if digest2 == digest {
			t.Fatal("authorising the material did not change the rendered context")
		}
		rendered2 := h.archivedRender(t, digest2)
		if int64(len(rendered2)) != size2 {
			t.Fatalf("archived context is %d bytes, the snapshot says %d", len(rendered2), size2)
		}
		if !bytes.Contains(rendered2, []byte(testSensitive)) {
			t.Fatalf("an authorised material is missing from the rendered context:\n%s", rendered2)
		}
		// The first snapshot's context is content addressed, so it is still
		// exactly the bytes the blocked preflight recorded.
		if again := h.archivedRender(t, digest); !bytes.Equal(again, rendered) {
			t.Fatal("the first rendered context changed after the material was authorised")
		}
		// The frozen rows of the first preflight still say the secret was
		// neither authorised nor included.
		store := h.ctrl.Store()
		still, err := store.SnapshotMaterials(context.Background(), store.Read(), snapshotID)
		if err != nil {
			t.Fatalf("read snapshot materials: %v", err)
		}
		for _, row := range still {
			if row.MaterialID == secret && (row.Authorized || row.Included) {
				t.Fatalf("the frozen row followed the authorisation: authorized=%t included=%t", row.Authorized, row.Included)
			}
		}
		// The plan still never carries the secret body: only the rendered
		// context does, under a digest the user confirmed.
		if strings.Contains(fmt.Sprint(second["plan"]), testSensitive) {
			t.Fatal("the plan carries the sensitive material body")
		}
	})
}
