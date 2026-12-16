//go:build !windows

package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"dev.openportfolio/app/internal/domain"
	"golang.org/x/sys/unix"
)

func sameCanonicalDirPath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func isPlatformOutOfSpaceError(err error) bool {
	return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT)
}

func isReparseOrUnsafePath(absPath string) (bool, error) {
	info, err := os.Lstat(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0 {
		return true, nil
	}
	return false, nil
}

// verifySameFilesystem verifies that all existing paths reside on the exact same POSIX device (B-02).
func verifySameFilesystem(paths ...string) error {
	var expectedDev uint64
	haveDev := false
	for _, p := range paths {
		if p == "" {
			continue
		}
		st, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat for same-fs check: %w", err)
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return domain.ValidationError("SAME_FS_CHECK_UNAVAILABLE", "cannot inspect POSIX device ID")
		}
		dev := uint64(sys.Dev)
		if !haveDev {
			expectedDev = dev
			haveDev = true
			continue
		}
		if dev != expectedDev {
			return domain.ValidationError("CROSS_DEVICE_TARGET_UNSUPPORTED",
				"target artifacts must reside on the same filesystem as target directory")
		}
	}
	return nil
}

func availableDiskSpace(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, fmt.Errorf("invalid statfs block size %d", st.Bsize)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func openDirFDNoFollow(absDir string) (int, error) {
	return unix.Open(absDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func syncDirPlatform(absDir string, ioH fsIOHooks) error {
	if absDir == "" {
		return nil
	}
	if ioH.onSyncDir != nil {
		if err := ioH.onSyncDir(absDir); err != nil {
			return err
		}
	}
	fd, err := openDirFDNoFollow(absDir)
	if err != nil {
		return err
	}
	syncErr := unix.Fsync(fd)
	closeErr := unix.Close(fd)
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// renameNoReplacePlatform performs true OS-level No-Replace publication within absDir (B-03, C-02).
// - Uses unix.Renameat2(RENAME_NOREPLACE) for both files and directories.
// - On ENOSYS/EINVAL/EOPNOTSUPP ONLY:
//   - For directories: FAILS CLOSED (NO_REPLACE_DIR_UNSUPPORTED) — never falls back to plain rename!
//   - For files: uses safe hardlink+fsync+unlink fallback (linkat returns EEXIST if destination exists).
// - EEXIST/EACCES/EXDEV NEVER trigger any fallback.
func renameNoReplacePlatform(absDir, srcName, dstName string, isDir bool, ioH fsIOHooks) error {
	return renameAcrossDirsNoReplacePlatform(absDir, srcName, absDir, dstName, isDir, ioH)
}

func renameAcrossDirsNoReplacePlatform(absSrcDir, srcName, absDstDir, dstName string, isDir bool, ioH fsIOHooks) error {
	srcPath := filepath.Join(absSrcDir, srcName)
	dstPath := filepath.Join(absDstDir, dstName)
	if ioH.onRename != nil {
		if err := ioH.onRename(srcPath, dstPath); err != nil {
			return err
		}
	}
	if ioH.onRenameNoReplace != nil {
		if err := ioH.onRenameNoReplace(srcPath, dstPath, isDir); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("%w: %s", ErrTargetAlreadyExists, dstName)
			}
			// Allow tests to simulate ENOSYS/EINVAL to exercise the real fallback/fail-closed behavior!
			if !(errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP)) {
				return err
			}
			return handleNoReplaceUnsupportedUnix(absSrcDir, srcName, absDstDir, dstName, isDir, ioH)
		}
	}

	srcFD, err := openDirFDNoFollow(absSrcDir)
	if err != nil {
		return err
	}
	defer unix.Close(srcFD)

	dstFD := srcFD
	if absDstDir != absSrcDir {
		dstFD, err = openDirFDNoFollow(absDstDir)
		if err != nil {
			return err
		}
		defer unix.Close(dstFD)
	}

	err = unix.Renameat2(srcFD, srcName, dstFD, dstName, unix.RENAME_NOREPLACE)
	if err == nil {
		if syncErr := syncDirPlatform(absDstDir, ioH); syncErr != nil {
			return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, syncErr)
		}
		if absSrcDir != absDstDir {
			if syncErr := syncDirPlatform(absSrcDir, ioH); syncErr != nil {
				return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, syncErr)
			}
		}
		return nil
	}
	if errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("%w: %s", ErrTargetAlreadyExists, dstName)
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return handleNoReplaceUnsupportedUnix(absSrcDir, srcName, absDstDir, dstName, isDir, ioH)
	}
	return err
}

func handleNoReplaceUnsupportedUnix(absSrcDir, srcName, absDstDir, dstName string, isDir bool, ioH fsIOHooks) error {
	if isDir {
		// C-02: Directories MUST fail closed when RENAME_NOREPLACE is unsupported (no stat+plain-rename fallback!).
		return domain.PreconditionError("NO_REPLACE_DIR_UNSUPPORTED",
			"filesystem does not support atomic no-replace directory rename (RENAME_NOREPLACE)")
	}
	// File-only safe fallback: linkat(2) is strictly No-Replace (returns EEXIST without touching destination).
	srcFD, err := openDirFDNoFollow(absSrcDir)
	if err != nil {
		return err
	}
	defer unix.Close(srcFD)
	dstFD := srcFD
	if absDstDir != absSrcDir {
		dstFD, err = openDirFDNoFollow(absDstDir)
		if err != nil {
			return err
		}
		defer unix.Close(dstFD)
	}
	if err := unix.Linkat(srcFD, srcName, dstFD, dstName, 0); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("%w: %s", ErrTargetAlreadyExists, dstName)
		}
		return err
	}
	if ioH.onAfterLink != nil {
		if err := ioH.onAfterLink(filepath.Join(absSrcDir, srcName), filepath.Join(absDstDir, dstName)); err != nil {
			return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, err)
		}
	}
	if syncErr := syncDirPlatform(absDstDir, ioH); syncErr != nil {
		return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, syncErr)
	}
	_ = unix.Unlinkat(srcFD, srcName, 0)
	if absSrcDir != absDstDir {
		_ = syncDirPlatform(absSrcDir, ioH)
	} else {
		_ = syncDirPlatform(absDstDir, ioH)
	}
	return nil
}
