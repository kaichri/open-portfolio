//go:build windows

package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"dev.openportfolio/app/internal/domain"
	"golang.org/x/sys/windows"
)

// DataDirLock holds an OS-kernel-managed exclusive Windows lock on <canonicalDir>\.openportfolio.lock
// opened via raw windows.CreateFile WITHOUT FILE_SHARE_DELETE and WITH FILE_FLAG_OPEN_REPARSE_POINT (D-08).
// This prevents renaming or deleting the held lock file (closing P-V2-4 split-brain) and binds
// the lock handle to the same Windows volume as the os.Root handle.
type DataDirLock struct {
	handle   windows.Handle
	root     *os.Root
	canonDir string
	lockPath string
}

// AcquireDataDirLock creates dataDir safely if absent (for mutating entrypoints) and acquires
// an exclusive non-deletable/non-renamable lock bound to an os.Root handle.
func AcquireDataDirLock(dataDir string) (*DataDirLock, error) {
	canon, err := EnsureTargetDirSafe(dataDir)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("prepare data dir for lock: %v", err))
	}
	return AcquireDataDirLockExisting(canon)
}

// AcquireDataDirLockExisting acquires an exclusive lock on an already-existing dataDir
// without creating directories (D-07/D-08).
func AcquireDataDirLockExisting(dataDir string) (*DataDirLock, error) {
	canon, err := canonicalizeExistingOrParentDir(dataDir)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", err.Error())
	}
	unsafeDir, uErr := isReparseOrUnsafePath(canon)
	if uErr != nil || unsafeDir {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", "target directory is missing or unsafe reparse point")
	}
	dirSerial, _, err := getPathVolumeSerial(canon)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("inspect target volume: %v", err))
	}

	lockPath := filepath.Join(canon, lockFilename)
	lockPtr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("encode lock path: %v", err))
	}

	// Pre-check existing lock path for reparse points or directories.
	var attrData windows.Win32FileAttributeData
	if attrErr := windows.GetFileAttributesEx(lockPtr, windows.GetFileExInfoStandard, (*byte)(unsafe.Pointer(&attrData))); attrErr == nil {
		if attrData.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
			return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", "lock path must not be a directory, symlink, or reparse point")
		}
	} else if !errors.Is(attrErr, windows.ERROR_FILE_NOT_FOUND) {
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("stat lock path: %v", attrErr))
	}

	// Open with raw CreateFile: FILE_SHARE_READ|FILE_SHARE_WRITE and EXPLICITLY NO FILE_SHARE_DELETE!
	// FILE_FLAG_OPEN_REPARSE_POINT prevents transparently following a symlink/junction created in a race.
	h, err := windows.CreateFile(
		lockPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, domain.ConflictError("TARGET_IN_USE",
				"target data directory is locked by an active OpenPortfolio server or concurrent restore")
		}
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("open lock file: %v", err))
	}

	// Post-open handle verification: reject reparse points, directories, or cross-volume handles!
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("inspect lock handle: %v", err))
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		_ = windows.CloseHandle(h)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", "opened lock handle is a directory or reparse point")
	}
	if info.VolumeSerialNumber != dirSerial {
		_ = windows.CloseHandle(h)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", "lock handle volume differs from target directory volume")
	}

	var ol windows.Overlapped
	if err := windows.LockFileEx(
		h,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0,
		1,
		0,
		&ol,
	); err != nil {
		_ = windows.CloseHandle(h)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, domain.ConflictError("TARGET_IN_USE",
				"target data directory is locked by an active OpenPortfolio server or concurrent restore")
		}
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("lock file: %v", err))
	}

	root, err := os.OpenRoot(canon)
	if err != nil {
		var uol windows.Overlapped
		_ = windows.UnlockFileEx(h, 0, 1, 0, &uol)
		_ = windows.CloseHandle(h)
		return nil, domain.ValidationError("DATA_DIR_LOCK_FAILED", fmt.Sprintf("open os.Root for locked dir: %v", err))
	}

	return &DataDirLock{
		handle:   h,
		root:     root,
		canonDir: canon,
		lockPath: lockPath,
	}, nil
}

// Root returns the os.Root handle for the locked target directory.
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
	if l == nil || l.handle == 0 || l.handle == windows.InvalidHandle {
		return nil
	}
	var firstErr error
	if l.root != nil {
		if err := l.root.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		l.root = nil
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(l.handle, 0, 1, 0, &ol)
	if err := windows.CloseHandle(l.handle); err != nil && firstErr == nil {
		firstErr = err
	}
	l.handle = 0
	return firstErr
}
