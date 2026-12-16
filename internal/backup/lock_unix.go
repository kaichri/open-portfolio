//go:build !windows

package backup

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"dev.openportfolio/app/internal/domain"
	"golang.org/x/sys/unix"
)

// DataDirLock holds an OS-kernel-managed exclusive POSIX flock directly on the canonical targetDir
// directory file descriptor (eliminating .openportfolio.lock unlink/recreate split-brain, D-08/P7)
// bound by (Dev, Ino) identity to an os.Root handle.
//
// Advisory-Lock-Threat-Model: protects cooperating M4.3a+ OpenPortfolio processes only.
// Parallel mixed operation with legacy pre-M4.3a binaries (which flocked .openportfolio.lock) is prohibited.
type DataDirLock struct {
	dirFD    int
	root     *os.Root
	canonDir string
	dev      uint64
	ino      uint64
}

// AcquireDataDirLock creates dataDir safely if absent (for mutating entrypoints) and acquires
// an exclusive directory-FD lock bound to an os.Root handle.
func AcquireDataDirLock(dataDir string) (*DataDirLock, error) {
	canon, err := EnsureTargetDirSafe(dataDir)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("prepare data dir for lock: %v", err))
	}
	return AcquireDataDirLockExisting(canon)
}

// AcquireDataDirLockExisting acquires an exclusive directory-FD lock on an already-existing dataDir
// without creating directories (D-07/D-08).
func AcquireDataDirLockExisting(dataDir string) (*DataDirLock, error) {
	canon, err := canonicalizeExistingOrParentDir(dataDir)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", err.Error())
	}
	fd, err := unix.Open(canon, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("open data dir for lock: %v", err))
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, domain.ConflictError("TARGET_IN_USE",
				"target data directory is locked by an active OpenPortfolio server or concurrent restore")
		}
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("flock data dir: %v", err))
	}
	// Verify write access explicitly so read-only 0555 dirs fail immediately as DATA_DIR_LOCK_FAILED (D-08).
	if err := unix.Access(canon, unix.W_OK); err != nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("data directory is not writable: %v", err))
	}

	// Bind directory FD and os.Root to the exact same (Dev, Ino) identity.
	var fdStat unix.Stat_t
	if err := unix.Fstat(fd, &fdStat); err != nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("fstat lock dir: %v", err))
	}
	root, err := os.OpenRoot(canon)
	if err != nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("open os.Root for locked dir: %v", err))
	}
	pathInfo, err := os.Lstat(canon)
	if err != nil {
		_ = root.Close()
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("re-stat locked dir: %v", err))
	}
	sys, ok := pathInfo.Sys().(*syscall.Stat_t)
	if !ok || uint64(sys.Dev) != uint64(fdStat.Dev) || uint64(sys.Ino) != uint64(fdStat.Ino) {
		_ = root.Close()
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		return nil, domain.ConflictError("DATA_DIR_LOCK_FAILED", "target directory identity changed during lock acquisition")
	}

	return &DataDirLock{
		dirFD:    fd,
		root:     root,
		canonDir: canon,
		dev:      uint64(fdStat.Dev),
		ino:      uint64(fdStat.Ino),
	}, nil
}

// Root returns the identity-bound os.Root for the locked target directory.
func (l *DataDirLock) Root() *os.Root {
	if l == nil {
		return nil
	}
	return l.root
}

// CanonicalDir returns the canonical absolute path of the locked directory.
func (l *DataDirLock) CanonicalDir() string {
	if l == nil {
		return ""
	}
	return l.canonDir
}

func (l *DataDirLock) Release() error {
	if l == nil || l.dirFD <= 0 {
		return nil
	}
	var firstErr error
	if l.root != nil {
		if err := l.root.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		l.root = nil
	}
	_ = unix.Flock(l.dirFD, unix.LOCK_UN)
	if err := unix.Close(l.dirFD); err != nil && firstErr == nil {
		firstErr = err
	}
	l.dirFD = 0
	return firstErr
}
