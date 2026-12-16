//go:build windows

package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"dev.openportfolio/app/internal/domain"
	"golang.org/x/sys/windows"
)

func sameCanonicalDirPath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func isPlatformOutOfSpaceError(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) || errors.Is(err, windows.ERROR_HANDLE_DISK_FULL)
}

// isReparseOrUnsafePath checks BOTH Windows FILE_ATTRIBUTE_REPARSE_POINT (catches junctions, symlinks,
// mount points regardless of Go version!) AND Go's FileMode irregular/symlink flags (B-02, P6).
func isReparseOrUnsafePath(absPath string) (bool, error) {
	p16, err := windows.UTF16PtrFromString(absPath)
	if err != nil {
		return true, err
	}
	var data windows.Win32FileAttributeData
	if err := windows.GetFileAttributesEx(p16, windows.GetFileExInfoStandard, (*byte)(unsafe.Pointer(&data))); err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, nil
		}
		return false, err
	}
	if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true, nil
	}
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

func getPathVolumeSerial(absPath string) (uint32, string, error) {
	p16, err := windows.UTF16PtrFromString(absPath)
	if err != nil {
		return 0, "", err
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	if err := windows.GetVolumePathName(p16, &buf[0], uint32(len(buf))); err != nil {
		return 0, "", err
	}
	volPath := windows.UTF16ToString(buf)
	volPtr, err := windows.UTF16PtrFromString(volPath)
	if err != nil {
		return 0, "", err
	}
	var serial uint32
	if err := windows.GetVolumeInformation(volPtr, nil, 0, &serial, nil, nil, nil, 0); err != nil {
		return 0, "", err
	}
	return serial, strings.ToLower(filepath.Clean(volPath)), nil
}

// verifySameFilesystem verifies all existing paths reside on the exact same Windows volume (B-02).
func verifySameFilesystem(paths ...string) error {
	var expSerial uint32
	var expVol string
	have := false
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := os.Lstat(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat for same-fs check: %w", err)
		}
		serial, vol, err := getPathVolumeSerial(p)
		if err != nil {
			return domain.ValidationError("SAME_FS_CHECK_UNAVAILABLE", fmt.Sprintf("cannot inspect Windows volume: %v", err))
		}
		if !have {
			expSerial, expVol, have = serial, vol, true
			continue
		}
		if serial != expSerial || vol != expVol {
			return domain.ValidationError("CROSS_DEVICE_TARGET_UNSUPPORTED",
				"target artifacts must reside on the same Windows volume as target directory")
		}
	}
	return nil
}

func availableDiskSpace(dir string) (uint64, error) {
	p16, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p16, &avail, &total, &free); err != nil {
		return 0, err
	}
	return avail, nil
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
	// Documented platform boundary (N-19): Windows does not support user-mode FlushFileBuffers on directory handles.
	return nil
}

// renameNoReplacePlatform performs true OS-level No-Replace publication on Windows using MoveFileExW
// with MOVEFILE_WRITE_THROUGH and EXPLICITLY WITHOUT MOVEFILE_REPLACE_EXISTING (B-03, P-V2-1).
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
			return err
		}
	}
	srcPtr, err := windows.UTF16PtrFromString(srcPath)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dstPath)
	if err != nil {
		return err
	}
	// MoveFileExW WITHOUT MOVEFILE_REPLACE_EXISTING fails with ERROR_ALREADY_EXISTS/ERROR_FILE_EXISTS if dst exists.
	// Note: MOVEFILE_WRITE_THROUGH is valid for files and directories on the same volume.
	err = windows.MoveFileEx(srcPtr, dstPtr, windows.MOVEFILE_WRITE_THROUGH)
	if err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return fmt.Errorf("%w: %s", ErrTargetAlreadyExists, dstName)
		}
		return err
	}
	if syncErr := syncDirPlatform(absDstDir, ioH); syncErr != nil {
		return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, syncErr)
	}
	if !sameCanonicalDirPath(absSrcDir, absDstDir) {
		if syncErr := syncDirPlatform(absSrcDir, ioH); syncErr != nil {
			return fmt.Errorf("%w: %v", ErrPublishedSyncFailed, syncErr)
		}
	}
	return nil
}
