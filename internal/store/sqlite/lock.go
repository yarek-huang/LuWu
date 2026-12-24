package sqlite

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// lockFileName is the advisory lock file inside a data directory. It is never
// deleted, so a second instance can always find and contend on the same file.
const lockFileName = ".luwu.lock"

// DirLock is the single instance mutex for one data directory. The lock is
// owned by the operating system: it disappears when the process dies, so a
// crashed control service never leaves a stale lock behind.
type DirLock struct {
	mu   sync.Mutex
	file *os.File
	path string
}

// AcquireDirLock takes the exclusive data directory lock. It never blocks: a
// second instance fails immediately with ErrDataDirLocked.
func AcquireDirLock(dir string) (*DirLock, error) {
	if dir == "" {
		return nil, errors.New("sqlite: empty data directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sqlite: create data directory: %w", err)
	}
	path := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open lock file: %w", err)
	}
	if err := lockFileExclusive(f); err != nil {
		f.Close()
		if errors.Is(err, errLocked) {
			return nil, fmt.Errorf("%w: %s", ErrDataDirLocked, dir)
		}
		return nil, fmt.Errorf("sqlite: lock data directory: %w", err)
	}
	// Record the owner for diagnostics. Failing to write it must not drop the
	// lock, so the error is deliberately ignored.
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		_ = err
	}
	return &DirLock{file: f, path: path}, nil
}

// Path is the lock file path.
func (l *DirLock) Path() string { return l.path }

// Release drops the lock. It is safe to call more than once.
func (l *DirLock) Release() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := unlockFile(l.file)
	if cerr := l.file.Close(); err == nil {
		err = cerr
	}
	l.file = nil
	return err
}

// errLocked is the platform neutral "somebody else holds it" signal.
var errLocked = errors.New("sqlite: lock held by another instance")
