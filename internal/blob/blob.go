// Package blob is the local, content addressed store for material content and
// rendered context snapshots.
//
// It holds exactly what §7.1 keeps outside the database: the selected material
// content, so a past run can be rebuilt, and the rendered context. The files
// live under the control data directory, which is the operator's own disk; the
// directory is created 0700 and every file 0600, the reference is a digest and
// never a name, and no path outside the store can be addressed.
package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxBytes bounds one stored object. Material content is a document a person
// selected; anything larger is refused instead of silently truncated.
const MaxBytes = 4 << 20

// RefPrefix is the stored form of a blob reference.
const RefPrefix = "blobs/sha256/"

var (
	// ErrNotFound means no object with that digest is stored.
	ErrNotFound = errors.New("blob: not found")
	// ErrTooLarge means the content exceeds MaxBytes.
	ErrTooLarge = errors.New("blob: content exceeds the size limit")
	// ErrBadReference means the reference is not a digest produced by Put.
	ErrBadReference = errors.New("blob: malformed reference")
)

// Store is one blob directory.
type Store struct {
	dir string
}

// New creates the blob directory inside the data directory.
func New(baseDir string) (*Store, error) {
	if strings.TrimSpace(baseDir) == "" {
		return nil, errors.New("blob: empty base directory")
	}
	dir := filepath.Join(baseDir, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("blob: create store: %w", err)
	}
	return &Store{dir: dir}, nil
}

// Dir returns the absolute directory holding the objects.
func (s *Store) Dir() string { return s.dir }

// Put stores content and returns its digest, its reference and its size.
// Content addressing makes a repeated write idempotent: the same bytes land in
// the same file.
func (s *Store) Put(content []byte) (digest, ref string, size int64, err error) {
	if len(content) > MaxBytes {
		return "", "", 0, fmt.Errorf("%w: %d bytes", ErrTooLarge, len(content))
	}
	sum := sha256.Sum256(content)
	digest = hex.EncodeToString(sum[:])
	path := filepath.Join(s.dir, digest)
	if _, statErr := os.Stat(path); statErr == nil {
		return digest, RefPrefix + digest, int64(len(content)), nil
	}
	tmp, err := os.CreateTemp(s.dir, ".put-*")
	if err != nil {
		return "", "", 0, fmt.Errorf("blob: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", "", 0, fmt.Errorf("blob: write object: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return "", "", 0, fmt.Errorf("blob: sync object: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return "", "", 0, fmt.Errorf("blob: close object: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		os.Remove(tmpName)
		return "", "", 0, fmt.Errorf("blob: chmod object: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return "", "", 0, fmt.Errorf("blob: publish object: %w", err)
	}
	return digest, RefPrefix + digest, int64(len(content)), nil
}

// Get reads an object by digest.
func (s *Store) Get(digest string) ([]byte, error) {
	if !validDigest(digest) {
		return nil, fmt.Errorf("%w: %q", ErrBadReference, digest)
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, digest))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("blob: read object: %w", err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("%w: content does not match %s", ErrBadReference, digest)
	}
	return raw, nil
}

// GetByRef reads an object by its stored reference.
func (s *Store) GetByRef(ref string) ([]byte, error) {
	digest, err := DigestOf(ref)
	if err != nil {
		return nil, err
	}
	return s.Get(digest)
}

// DigestOf turns a stored reference back into a digest and refuses anything
// that is not a reference this store produced.
func DigestOf(ref string) (string, error) {
	if !strings.HasPrefix(ref, RefPrefix) {
		return "", fmt.Errorf("%w: %q", ErrBadReference, ref)
	}
	digest := strings.TrimPrefix(ref, RefPrefix)
	if !validDigest(digest) {
		return "", fmt.Errorf("%w: %q", ErrBadReference, ref)
	}
	return digest, nil
}

func validDigest(d string) bool {
	if len(d) != 64 {
		return false
	}
	for _, r := range d {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return true
}
