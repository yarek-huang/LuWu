package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// expectedBlobRefs is the set of objects a complete copy of a database needs:
// the references its rows hold, plus the content address of every rendered
// context document those rows name. A database from before the material and
// snapshot tables existed references none, which is what keeps an older backup
// restorable as it is.
func expectedBlobRefs(in *sqlite.Inspection) []string {
	set := map[string]bool{}
	for _, ref := range in.BlobRefs {
		set[ref] = true
	}
	for _, digest := range in.RenderedDigests {
		if strings.TrimSpace(digest) == "" {
			continue
		}
		// The rendered context is content addressed: its reference follows
		// from the digest the snapshot row already holds.
		set[blob.RefPrefix+digest] = true
	}
	out := make([]string, 0, len(set))
	for ref := range set {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

// copyBlobs writes every object the database references into the backup
// directory, under the same content addressed reference, so a restore puts
// each object back exactly where the rows point at (§3.4, §7.1).
//
// A malformed reference or a referenced object that is not in the store fails
// the backup: a copy that silently drops the material a plan was assembled
// from is worse than no copy at all. It returns the manifest entries and the
// files it created, so a later failure can be rolled back.
func copyBlobs(in *sqlite.Inspection, store *blob.Store, dir string) ([]BlobRef, []string, error) {
	refs := expectedBlobRefs(in)
	if len(refs) == 0 {
		return nil, nil, nil
	}
	if store == nil {
		return nil, nil, fmt.Errorf("%w: the local blob store is not available", ErrMissingBlob)
	}
	var (
		copied []BlobRef
		files  []string
	)
	for _, ref := range refs {
		digest, err := blob.DigestOf(ref)
		if err != nil {
			return copied, files, fmt.Errorf("%w: %q", ErrBadBlob, ref)
		}
		content, err := store.Get(digest)
		if err != nil {
			if errors.Is(err, blob.ErrNotFound) {
				return copied, files, fmt.Errorf("%w: %s is referenced by the database but not in the store",
					ErrMissingBlob, ref)
			}
			return copied, files, fmt.Errorf("backup: read blob %s: %w", ref, err)
		}
		path, err := BlobPath(dir, ref)
		if err != nil {
			return copied, files, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return copied, files, fmt.Errorf("backup: create blob directory: %w", err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			return copied, files, fmt.Errorf("backup: write blob %s: %w", ref, err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return copied, files, fmt.Errorf("backup: restrict blob permissions: %w", err)
		}
		files = append(files, path)
		copied = append(copied, BlobRef{Ref: ref, Digest: digest, Size: int64(len(content))})
	}
	return copied, files, nil
}

// discardBlobCopies removes the objects a failed backup wrote. Only the files
// it created and the two directories it may have added are removed, so a
// target directory holding unrelated content is left alone.
func discardBlobCopies(dir string, files []string) {
	for _, f := range files {
		_ = os.Remove(f)
	}
	_ = os.Remove(filepath.Join(dir, filepath.FromSlash(blob.RefPrefix)))
	_ = os.Remove(filepath.Join(dir, "blobs"))
}

// verifyBlobs proves the backup carries exactly the objects the snapshot
// database references, byte for byte. A missing object, content that no longer
// matches its digest, an entry the manifest lists but the database never
// references, and a reference that does not name a place inside the backup are
// all refused.
func verifyBlobs(dir string, m Manifest, in *sqlite.Inspection) error {
	expected := expectedBlobRefs(in)
	listed := make(map[string]BlobRef, len(m.Blobs))
	for _, entry := range m.Blobs {
		digest, err := blob.DigestOf(entry.Ref)
		if err != nil {
			return fmt.Errorf("%w: manifest lists an unusable reference %q", ErrBadBlob, entry.Ref)
		}
		if digest != entry.Digest {
			return fmt.Errorf("%w: manifest entry %s names digest %s", ErrBadBlob, entry.Ref, entry.Digest)
		}
		if _, dup := listed[entry.Ref]; dup {
			return fmt.Errorf("%w: manifest lists %s twice", ErrBadBlob, entry.Ref)
		}
		listed[entry.Ref] = entry
	}
	for _, ref := range expected {
		if _, ok := listed[ref]; !ok {
			return fmt.Errorf("%w: the database references %s but the backup does not carry it",
				ErrMissingBlob, ref)
		}
	}
	for _, ref := range sortedKeys(listed) {
		if !containsRef(expected, ref) {
			return fmt.Errorf("%w: the backup carries %s which the database does not reference", ErrBadBlob, ref)
		}
		entry := listed[ref]
		path, err := BlobPath(dir, ref)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: %s is missing from the backup", ErrMissingBlob, ref)
			}
			return fmt.Errorf("backup: stat blob %s: %w", ref, err)
		}
		if info.Size() != entry.Size {
			return fmt.Errorf("%w: %s is %d bytes, manifest says %d", ErrVerification, ref, info.Size(), entry.Size)
		}
		digest, size, err := digestFile(path)
		if err != nil {
			return fmt.Errorf("%w: read blob %s: %v", ErrVerification, ref, err)
		}
		if digest != entry.Digest || size != entry.Size {
			return fmt.Errorf("%w: %s no longer matches its digest %s", ErrVerification, ref, entry.Digest)
		}
	}
	return nil
}

func sortedKeys(m map[string]BlobRef) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func containsRef(list []string, want string) bool {
	for _, ref := range list {
		if ref == want {
			return true
		}
	}
	return false
}
