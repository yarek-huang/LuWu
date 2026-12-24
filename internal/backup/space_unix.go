//go:build unix

package backup

import "golang.org/x/sys/unix"

// availableBytes reports the free bytes for an unprivileged user on the
// filesystem holding path. known is false when the platform cannot tell.
func availableBytes(path string) (int64, bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, false, err
	}
	// Bavail is the space available to a non-root user, which is what a backup
	// actually needs.
	return int64(st.Bavail) * int64(st.Bsize), true, nil
}
