package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/backup"
	"github.com/yarek-huang/LuWu/internal/blob"
)

// seededControl is a harness with material content and a confirmed plan, so a
// backup has objects outside the database to carry.
type seededControl struct {
	h           *harness
	csrf        string
	preflightID string
	renderedRef string
	objects     map[string][]byte // reference -> exact bytes in the data dir
}

func (s *seededControl) refs() []string {
	out := make([]string, 0, len(s.objects))
	for ref := range s.objects {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

func newSeededControl(t *testing.T) *seededControl {
	t.Helper()
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "备份项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	secret, _ := h.mustCreateMaterial(csrf, projectID, "密钥", "sensitive", testSensitive)
	if resp := h.mustAuthorizeMaterial(csrf, secret, 1, true); resp.status != http.StatusCreated {
		t.Fatalf("authorize material: status=%d body=%s", resp.status, resp.body)
	}
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	view := h.mustPreflight(csrf, assignmentID, 1, nil)
	if fmt.Sprint(planOf(t, view)["verdict"]) != "ready" {
		t.Fatalf("blockers = %v", blockerCodesOf(t, planOf(t, view)))
	}
	preflightID := fmt.Sprint(view["preflight_id"])
	snapshotID, digest, _, _, rows := h.readSnapshotRecord(t, csrf, preflightID)

	// Every object the rows reference, plus the rendered context.
	refs := []string{blob.RefPrefix + digest}
	for _, row := range rows {
		refs = append(refs, row.BlobRef)
	}
	objects := map[string][]byte{}
	for _, ref := range refs {
		digestOfRef, err := blob.DigestOf(ref)
		if err != nil {
			t.Fatalf("material reference %q: %v", ref, err)
		}
		body, err := os.ReadFile(filepath.Join(h.dataDir, "blobs", "sha256", digestOfRef))
		if err != nil {
			t.Fatalf("read local object %s: %v", ref, err)
		}
		objects[ref] = body
	}
	if _, ok := objects[blob.RefPrefix+digest]; !ok {
		t.Fatalf("the rendered context %s is not referenced by snapshot %s", digest, snapshotID)
	}
	return &seededControl{
		h: h, csrf: csrf, preflightID: preflightID,
		renderedRef: blob.RefPrefix + digest, objects: objects,
	}
}

// backupControl writes a backup of the seeded control data directory.
func (s *seededControl) backupControl(t *testing.T) (string, backup.Manifest) {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "backup")
	manifest, err := control.CreateBackup(context.Background(), s.h.dataDir, outDir,
		control.Config{Now: s.h.clock.Now})
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	return outDir, manifest
}

// restoreBackup restores a backup into a fresh data directory and returns it.
func restoreInto(t *testing.T, outDir string) (control.RestoreResult, string) {
	t.Helper()
	target := t.TempDir()
	result, err := control.Restore(context.Background(), outDir, target, control.Config{})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return result, target
}

// TestBackupAndRestoreCarryMaterialAndRenderedContextsByteForByte covers §3.4
// with §7.1: a control backup is not complete without the material content and
// the rendered contexts its rows reference, and a restore puts them back byte
// for byte under the same references.
func TestBackupAndRestoreCarryMaterialAndRenderedContextsByteForByte(t *testing.T) {
	seed := newSeededControl(t)
	outDir, manifest := seed.backupControl(t)

	// The manifest lists exactly the objects the database references.
	got := make([]string, 0, len(manifest.Blobs))
	for _, entry := range manifest.Blobs {
		got = append(got, entry.Ref)
		if entry.Digest != filepath.Base(entry.Ref) {
			t.Fatalf("manifest entry %s names digest %s", entry.Ref, entry.Digest)
		}
		if want := seed.objects[entry.Ref]; int64(len(want)) != entry.Size {
			t.Fatalf("manifest entry %s is %d bytes, the object is %d", entry.Ref, entry.Size, len(want))
		}
	}
	sort.Strings(got)
	if fmt.Sprint(got) != fmt.Sprint(seed.refs()) {
		t.Fatalf("manifest blobs = %v, the database references %v", got, seed.refs())
	}

	// A backup verifies, and verification counts the objects it checked.
	report, err := backup.Verify(context.Background(), outDir)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if report.Blobs != len(manifest.Blobs) || report.Blobs == 0 {
		t.Fatalf("report checked %d objects, the manifest carries %d", report.Blobs, len(manifest.Blobs))
	}

	result, target := restoreInto(t, outDir)
	if result.Blobs != len(manifest.Blobs) {
		t.Fatalf("restore wrote %d objects, the manifest carries %d", result.Blobs, len(manifest.Blobs))
	}
	for ref, want := range seed.objects {
		digestOfRef, err := blob.DigestOf(ref)
		if err != nil {
			t.Fatalf("reference %q: %v", ref, err)
		}
		gotBytes, err := os.ReadFile(filepath.Join(target, "blobs", "sha256", digestOfRef))
		if err != nil {
			t.Fatalf("restored object %s: %v", ref, err)
		}
		if !bytes.Equal(gotBytes, want) {
			t.Fatalf("restored object %s differs from the backed up one", ref)
		}
	}

	// The restored copy shows the same confirmed plan, and its rendered
	// context still hashes to the reference the snapshot names.
	restored := newHarnessAt(t, target, nil)
	restoredCSRF := restored.mustBootstrap()
	before := seed.h.getPreflight(seed.csrf, seed.preflightID)
	after := restored.getPreflight(restoredCSRF, seed.preflightID)
	if fmt.Sprint(before["plan_digest"]) != fmt.Sprint(after["plan_digest"]) {
		t.Fatalf("plan_digest changed across the restore: %v -> %v", before["plan_digest"], after["plan_digest"])
	}
	if fmt.Sprint(before["snapshot_id"]) != fmt.Sprint(after["snapshot_id"]) {
		t.Fatalf("snapshot_id changed across the restore: %v -> %v", before["snapshot_id"], after["snapshot_id"])
	}
	_, digest, _, _, _ := restored.readSnapshotRecord(t, restoredCSRF, seed.preflightID)
	if want := blob.RefPrefix + digest; want != seed.renderedRef {
		t.Fatalf("restored rendered reference = %s, want %s", want, seed.renderedRef)
	}
	if body := restored.archivedRender(t, digest); !bytes.Equal(body, seed.objects[seed.renderedRef]) {
		t.Fatal("the restored rendered context is not the backed up document")
	}
}

// TestBackupVerifyAndRestoreRefuseTamperedOrMissingObjects covers the
// integrity half: an object that no longer hashes to its reference, one that
// is missing, an entry the database never referenced, and a reference that
// would address a file outside the backup are all refused.
func TestBackupVerifyAndRestoreRefuseTamperedOrMissingObjects(t *testing.T) {
	seed := newSeededControl(t)
	ctx := context.Background()

	// mutate makes its own backup, then lets the caller damage it.
	mutate := func(t *testing.T, damage func(t *testing.T, outDir string)) {
		t.Helper()
		outDir, _ := seed.backupControl(t)
		damage(t, outDir)
		if _, err := backup.Verify(ctx, outDir); err == nil {
			t.Error("verification accepted a damaged backup")
		}
		if _, err := control.Restore(ctx, outDir, t.TempDir(), control.Config{}); err == nil {
			t.Error("restore accepted a damaged backup")
		}
	}

	t.Run("a tampered object", func(t *testing.T) {
		mutate(t, func(t *testing.T, outDir string) {
			digest, err := blob.DigestOf(seed.renderedRef)
			if err != nil {
				t.Fatalf("reference: %v", err)
			}
			path := filepath.Join(outDir, "blobs", "sha256", digest)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read backed up object: %v", err)
			}
			body[len(body)/2] ^= 0xff
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatalf("write tampered object: %v", err)
			}
		})
	})

	t.Run("a missing object", func(t *testing.T) {
		mutate(t, func(t *testing.T, outDir string) {
			digest, err := blob.DigestOf(seed.renderedRef)
			if err != nil {
				t.Fatalf("reference: %v", err)
			}
			if err := os.Remove(filepath.Join(outDir, "blobs", "sha256", digest)); err != nil {
				t.Fatalf("remove backed up object: %v", err)
			}
		})
	})

	t.Run("an entry the database does not reference", func(t *testing.T) {
		mutate(t, func(t *testing.T, outDir string) {
			path := filepath.Join(outDir, backup.ManifestName)
			manifest, err := backup.ReadManifest(outDir)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			// A well formed object the rows never mention.
			stranger := []byte("not-referenced-by-any-row")
			digest := digestBytes(stranger)
			blobDir := filepath.Join(outDir, "blobs", "sha256")
			if err := os.MkdirAll(blobDir, 0o700); err != nil {
				t.Fatalf("create blob dir: %v", err)
			}
			if err := os.WriteFile(filepath.Join(blobDir, digest), stranger, 0o600); err != nil {
				t.Fatalf("write stranger object: %v", err)
			}
			manifest.Blobs = append(manifest.Blobs, backup.BlobRef{
				Ref: blob.RefPrefix + digest, Digest: digest, Size: int64(len(stranger)),
			})
			rewriteManifest(t, path, manifest)
		})
	})

	t.Run("a reference that escapes the backup directory", func(t *testing.T) {
		mutate(t, func(t *testing.T, outDir string) {
			path := filepath.Join(outDir, backup.ManifestName)
			manifest, err := backup.ReadManifest(outDir)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			escape := "../../luwu.db"
			manifest.Blobs = append(manifest.Blobs, backup.BlobRef{
				Ref: escape, Digest: digestBytes([]byte(escape)), Size: 1,
			})
			rewriteManifest(t, path, manifest)
		})
	})

	t.Run("a snapshot file name that escapes the backup directory", func(t *testing.T) {
		mutate(t, func(t *testing.T, outDir string) {
			path := filepath.Join(outDir, backup.ManifestName)
			manifest, err := backup.ReadManifest(outDir)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			manifest.Database.File = "../escape.db"
			rewriteManifest(t, path, manifest)
			if _, err := backup.ReadManifest(outDir); !errors.Is(err, backup.ErrNotBackup) {
				t.Fatalf("ReadManifest error = %v, want ErrNotBackup", err)
			}
		})
	})
}

// TestBackupRefusesWhenAReferencedObjectIsMissing keeps a backup from
// pretending to be complete: an object the database references but the local
// store no longer holds fails the backup, and nothing partial is left behind.
func TestBackupRefusesWhenAReferencedObjectIsMissing(t *testing.T) {
	seed := newSeededControl(t)
	digest, err := blob.DigestOf(seed.renderedRef)
	if err != nil {
		t.Fatalf("reference: %v", err)
	}
	if err := os.Remove(filepath.Join(seed.h.dataDir, "blobs", "sha256", digest)); err != nil {
		t.Fatalf("remove local object: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "backup")
	_, err = control.CreateBackup(context.Background(), seed.h.dataDir, outDir, control.Config{})
	if err == nil {
		t.Fatal("a backup succeeded although a referenced object was missing")
	}
	if !errors.Is(err, backup.ErrMissingBlob) {
		t.Fatalf("error = %v, want ErrMissingBlob", err)
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Fatalf("a refused backup left %d entries behind: %v", len(entries), entries)
	}
}

func digestBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func rewriteManifest(t *testing.T, path string, manifest backup.Manifest) {
	t.Helper()
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}
