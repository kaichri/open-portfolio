//go:build !windows

package backup

import (
	"fmt"
	"os"
	"path/filepath"

	"dev.openportfolio/app/internal/domain"
	"golang.org/x/sys/unix"
)

// DataDirLock holds an OS-kernel-managed exclusive lock on <dataDir>/.openportfolio.lock
// preventing concurrent server starts and offline restore operations (K13).
// The kernel automatically releases the lock if the owning process terminates abnormally.
type DataDirLock struct {
	file *os.File
	path string
}

func AcquireDataDirLock(dataDir string) (*DataDirLock, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir for lock: %w", err)
	}
	lockPath := filepath.Join(dataDir, ".openportfolio.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, domain.ConflictError("TARGET_IN_USE",
			"target data directory is locked by an active OpenPortfolio server or concurrent restore")
	}
	return &DataDirLock{file: f, path: lockPath}, nil
}

func (l *DataDirLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	_ = unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	err := l.file.Close()
	l.file = nil
	return err
}
