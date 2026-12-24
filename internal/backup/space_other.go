//go:build !unix

package backup

// availableBytes reports that this platform cannot tell. The backup still runs
// and SQLite reports a real out-of-space failure on its own.
func availableBytes(path string) (int64, bool, error) {
	return 0, false, nil
}
