// Package backup creates and verifies consistent control database backups and
// records what a backup deliberately excludes (§3.4, §11.3).
package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ManifestName is the manifest file inside a backup directory.
const ManifestName = "manifest.json"

// DatabaseName is the snapshot file inside a backup directory.
const DatabaseName = "luwu.db"

// FormatVersion is the manifest layout version.
const FormatVersion = 1

var (
	// ErrExists means the target directory already holds a backup. An existing
	// backup is never overwritten in place.
	ErrExists = errors.New("backup: target already contains a backup")
	// ErrNotBackup means the directory has no readable manifest.
	ErrNotBackup = errors.New("backup: not a backup directory")
	// ErrVerification means the backup failed an integrity check.
	ErrVerification = errors.New("backup: verification failed")
	// ErrInsufficientSpace means the target has too little free space left.
	ErrInsufficientSpace = errors.New("backup: insufficient free space")
)

// DatabaseRef describes the snapshot file.
type DatabaseRef struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// Manifest records what a backup contains, so a restore can prove it restored
// the same thing and can refuse a damaged or swapped snapshot.
type Manifest struct {
	FormatVersion  int              `json:"format_version"`
	CreatedAt      int64            `json:"created_at"`
	AppVersion     string           `json:"app_version"`
	SchemaVersion  int              `json:"schema_version"`
	InstallationID string           `json:"installation_id"`
	InstallMode    string           `json:"install_mode"`
	Database       DatabaseRef      `json:"database"`
	ContentDigest  string           `json:"content_digest"`
	TableCounts    map[string]int64 `json:"table_counts"`
	AuditHighWater int64            `json:"audit_high_water"`
	EventHighWater int64            `json:"event_high_water"`
	// Excluded states the boundary of the backup in plain words (§3.4: no node
	// Git copies, no SSH keys, no terminal transcripts).
	Excluded []string `json:"excluded"`
}

// DefaultExcluded is the documented boundary of a control backup.
func DefaultExcluded() []string {
	return []string{
		"节点 Git 副本与受管工作树",
		"SSH 私钥与 agent socket",
		"hc 运行时与终端屏幕历史",
		"编码 CLI 凭据与会话",
	}
}

// WriteManifest stores the manifest in dir.
func WriteManifest(dir string, m Manifest) error {
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("backup: encode manifest: %w", err)
	}
	body = append(body, '\n')
	path := filepath.Join(dir, ManifestName)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	return nil
}

// ReadManifest loads the manifest from dir.
func ReadManifest(dir string) (Manifest, error) {
	var m Manifest
	body, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, fmt.Errorf("%w: %s", ErrNotBackup, dir)
		}
		return m, fmt.Errorf("backup: read manifest: %w", err)
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return m, fmt.Errorf("%w: unreadable manifest: %v", ErrNotBackup, err)
	}
	if m.FormatVersion != FormatVersion {
		return m, fmt.Errorf("%w: unsupported manifest format %d", ErrNotBackup, m.FormatVersion)
	}
	return m, nil
}
