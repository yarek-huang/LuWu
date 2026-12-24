package httpapi_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/blob"
)

// omissionReasonOf reads the recorded omission reason of one material out of
// the plan the API returned.
func omissionReasonOf(t *testing.T, plan map[string]any, materialID string) string {
	t.Helper()
	raw, _ := plan["omissions"].([]any)
	for _, item := range raw {
		omission, ok := item.(map[string]any)
		if !ok || fmt.Sprint(omission["material_id"]) != materialID {
			continue
		}
		return fmt.Sprint(omission["reason"])
	}
	return ""
}

// TestAnUnauthorisedMaterialThatReadsLikeThePlanIsNotTreatedAsALeak covers the
// entry and assembly gate instead of looking for a secret's words inside the
// finished document.
//
// The unauthorised material's body is, word for word, the acceptance text the
// plan renders for its own reasons. Nothing leaked — the material was never
// opened — and a preflight has to succeed and say "blocked, needs
// authorisation", not fail because some other line of the plan happens to
// contain the same characters.
func TestAnUnauthorisedMaterialThatReadsLikeThePlanIsNotTreatedAsALeak(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "同名文字项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)

	const shared = "登录接口测试通过"
	secret, _ := h.mustCreateMaterial(csrf, projectID, "同名密钥", "sensitive", shared)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": shared, "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	resp := h.preflight(csrf, assignmentID, 1, nil)
	if resp.status != http.StatusCreated {
		t.Fatalf("preflight with an unauthorised material that reads like the acceptance text: status=%d body=%s",
			resp.status, resp.body)
	}
	view := resp.data()["preflight"].(map[string]any)
	plan := planOf(t, view)
	if fmt.Sprint(plan["verdict"]) != "blocked" {
		t.Fatalf("verdict = %v, want blocked until the material is authorised", plan["verdict"])
	}
	if !hasCode(blockerCodesOf(t, plan), "SENSITIVE_MATERIAL_UNAUTHORIZED") {
		t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
	}
	if got := omissionReasonOf(t, plan, secret); got != "sensitive_unauthorized" {
		t.Fatalf("omission reason for the secret = %q, want sensitive_unauthorized", got)
	}

	_, digest, size, _, rows := h.readSnapshotRecord(t, csrf, fmt.Sprint(view["preflight_id"]))
	rendered := h.archivedRender(t, digest)
	if int64(len(rendered)) != size {
		t.Fatalf("archived context is %d bytes, the snapshot says %d", len(rendered), size)
	}
	body := string(rendered)
	// The same words are in the document, from the acceptance item: this is
	// what a text comparison would have flagged.
	if !strings.Contains(body, shared) {
		t.Fatalf("the acceptance text is not in the rendered context, so this case proves nothing:\n%s", body)
	}
	// …and the secret material itself was skipped: only its name, revision and
	// digest are indexed, its body was never rendered.
	if strings.Contains(body, "## material 同名密钥") {
		t.Fatalf("the unauthorised material was rendered:\n%s", body)
	}
	for _, row := range rows {
		if row.MaterialID != secret {
			continue
		}
		if row.Authorized || row.Included || row.RenderedBytes != 0 {
			t.Fatalf("frozen row for %s: authorized=%t included=%t rendered_bytes=%d",
				row.MaterialID, row.Authorized, row.Included, row.RenderedBytes)
		}
	}
	// The plan carries no body either, from any material.
	if strings.Contains(fmt.Sprint(plan), shared+shared) {
		t.Fatal("the plan repeats the material body")
	}

	h.runSub(t, "authorising the exact version renders its body for the first time", func(t *testing.T, h *harness) {
		if resp := h.mustAuthorizeMaterial(csrf, secret, 1, true); resp.status != http.StatusCreated {
			t.Fatalf("authorize: status=%d body=%s", resp.status, resp.body)
		}
		second := h.mustPreflight(csrf, assignmentID, 1, nil)
		if fmt.Sprint(planOf(t, second)["verdict"]) != "ready" {
			t.Fatalf("blockers after authorising = %v", blockerCodesOf(t, planOf(t, second)))
		}
		_, digest2, _, _, _ := h.readSnapshotRecord(t, csrf, fmt.Sprint(second["preflight_id"]))
		if digest2 == digest {
			t.Fatal("authorising the material did not change the rendered context")
		}
		if again := string(h.archivedRender(t, digest2)); !strings.Contains(again, "## material 同名密钥") {
			t.Fatalf("an authorised material is missing from the rendered context:\n%s", again)
		}
	})
}

// TestAnUnreadableUnauthorisedBlobStillFollowsPolicy pins where the decision is
// made. An unauthorised body is never fetched, so how readable its object is
// cannot matter — the plan is blocked for authorisation and nothing is reported
// as unreadable. The same unreadable object does block once the material is
// authorised, because then its content is what the context is being built from.
func TestAnUnreadableUnauthorisedBlobStillFollowsPolicy(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "对象不可读项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	secret, _ := h.mustCreateMaterial(csrf, projectID, "密钥", "sensitive", testSensitive)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	// The secret's object becomes unreadable: a directory takes the place of
	// the file, so a read fails for a reason that is not "not found".
	blobs, err := blob.New(h.dataDir)
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	sum := sha256.Sum256([]byte(testSensitive))
	path := filepath.Join(blobs.Dir(), hex.EncodeToString(sum[:]))
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the secret object: %v", err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("replace the secret object: %v", err)
	}
	if _, err := blobs.GetByRef(blob.RefPrefix + hex.EncodeToString(sum[:])); err == nil {
		t.Fatal("the secret object is still readable, so this case proves nothing")
	}

	resp := h.preflight(csrf, assignmentID, 1, nil)
	if resp.status != http.StatusCreated {
		t.Fatalf("preflight with an unreadable unauthorised object: status=%d body=%s", resp.status, resp.body)
	}
	view := resp.data()["preflight"].(map[string]any)
	plan := planOf(t, view)
	codes := blockerCodesOf(t, plan)
	if !hasCode(codes, "SENSITIVE_MATERIAL_UNAUTHORIZED") {
		t.Fatalf("blockers = %v, want SENSITIVE_MATERIAL_UNAUTHORIZED", codes)
	}
	if hasCode(codes, "MATERIAL_CONTENT_UNREADABLE") {
		t.Fatalf("an unreadable object was reported as unreadable content: %v", codes)
	}
	if got := omissionReasonOf(t, plan, secret); got != "sensitive_unauthorized" {
		t.Fatalf("omission reason = %q, want sensitive_unauthorized", got)
	}
	// The snapshot was still archived: the failure mode of the secret's object
	// says nothing about the context that was assembled.
	if _, digest, size, _, _ := h.readSnapshotRecord(t, csrf, fmt.Sprint(view["preflight_id"])); size <= 0 || digest == "" {
		t.Fatal("the snapshot has no rendered context")
	}

	h.runSub(t, "once authorised, the unreadable object is a read error and blocks", func(t *testing.T, h *harness) {
		if resp := h.mustAuthorizeMaterial(csrf, secret, 1, true); resp.status != http.StatusCreated {
			t.Fatalf("authorize: status=%d body=%s", resp.status, resp.body)
		}
		second := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if codes := blockerCodesOf(t, second); !hasCode(codes, "MATERIAL_CONTENT_UNREADABLE") {
			t.Fatalf("blockers = %v, want MATERIAL_CONTENT_UNREADABLE", codes)
		}
	})
}
