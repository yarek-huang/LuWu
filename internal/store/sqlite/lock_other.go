//go:build !unix && !windows

package sqlite

import (
	"errors"
	"fmt"
	"os"
)

// On platforms without flock or LockFileEx, fall back to an exclusive lock file
// next to the data directory. It cannot be released by the OS on a crash, so
// the error message tells the operator how to recover.
func lockFileExclusive(f *os.File) error {
	guard := f.Name() + ".held"
	h, err := os.OpenFile(guard, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return errLocked
		}
		return err
	}
	fmt.Fprintf(h, "%d\n", os.Getpid())
	return h.Close()
}

func unlockFile(f *os.File) error {
	return os.Remove(f.Name() + ".held")
}
