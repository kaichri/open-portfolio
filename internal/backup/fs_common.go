package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"dev.openportfolio/app/internal/domain"
)

var (
	// ErrTargetAlreadyExists is returned by No-Replace publication primitives when destination already exists.
	ErrTargetAlreadyExists = errors.New("MARKER_ALREADY_EXISTS: target already exists")
	// ErrPublishedSyncFailed indicates a No-Replace file/marker publication succeeded on the OS
	// before a subsequent directory fsync failed (caller MUST NOT roll back or delete the published file!).
	ErrPublishedSyncFailed = errors.New("COMMIT_DURABILITY_UNCERTAIN: directory fsync failed after publication")
)

type fsIOHooks struct {
	onRename          func(src, dst string) error
	onRenameNoReplace func(src, dst string, isDir bool) error
	onSyncDir         func(dir string) error
	onCleanup         func(path string) error
	onStat            func(path string) error
	onFreeSpace       func(dir string) (uint64, bool, error) // optional override: (avail, handled, err)
	onCopyFile        func(src, dst string) error
	onAfterLink       func(src, dst string) error
}

// statStrictRoot performs strict Lstat through os.Root + platform reparse/symlink checks (B-02, B-04).
// ONLY os.ErrNotExist returns (nil, false, nil). Any other error (EACCES, EIO, symlink, junction, irregular)
// returns an error immediately so callers never misclassify a probe failure as "absent".
func statStrictRoot(root *os.Root, absBase, rel string, ioH fsIOHooks) (fs.FileInfo, bool, error) {
	fullPath := filepath.Join(absBase, filepath.FromSlash(rel))
	if ioH.onStat != nil {
		if err := ioH.onStat(fullPath); err != nil {
			return nil, false, err
		}
	}
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	unsafe, uErr := isReparseOrUnsafePath(fullPath)
	if uErr != nil {
		return nil, false, uErr
	}
	if unsafe || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) != 0 {
		return nil, false, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY",
			fmt.Sprintf("symlink, junction, or non-regular entry rejected: %s", rel))
	}
	return info, true, nil
}

// writeFileExclusiveSync creates a brand-new file via os.Root using O_CREATE|O_EXCL|O_WRONLY (NEVER O_TRUNC!),
// writes data, fsyncs, and checks Close error (B-03).
func writeFileExclusiveSync(root *os.Root, rel string, data []byte, perm fs.FileMode) error {
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(rel)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(rel)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(rel)
		return err
	}
	return nil
}

// publishBytesNoReplace atomically publishes a Write-Once file inside absDir using a unique temp file
// (<dstName>.<16hex>.tmp, O_CREATE|O_EXCL|O_WRONLY) + fsync + true OS No-Replace publication + syncDir (B-03).
// Existing destination files are NEVER overwritten or deleted.
func publishBytesNoReplace(root *os.Root, absDir, dstName string, data []byte, perm fs.FileMode, ioH fsIOHooks) error {
	nonce, err := newNonce()
	if err != nil {
		return err
	}
	tmpName := fmt.Sprintf("%s.%s.tmp", dstName, nonce)
	if err := writeFileExclusiveSync(root, tmpName, data, perm); err != nil {
		return fmt.Errorf("write temp %s: %w", dstName, err)
	}
	if err := renameNoReplacePlatform(absDir, tmpName, dstName, false, ioH); err != nil {
		if !errors.Is(err, ErrPublishedSyncFailed) {
			_ = root.Remove(tmpName)
		}
		return err
	}
	return nil
}

// copyFileExclusiveWithHash copies a regular file from srcRoot/srcRel to dstRoot/dstRel using O_CREATE|O_EXCL|O_WRONLY,
// computing SHA-256 during streaming copy, fsyncing the destination, and verifying source hash did not drift (B-04).
func copyFileExclusiveWithHash(srcRoot *os.Root, absSrcBase, srcRel string, dstRoot *os.Root, absDstBase, dstRel string, perm fs.FileMode, ioH fsIOHooks) (string, error) {
	srcPath := filepath.Join(absSrcBase, filepath.FromSlash(srcRel))
	dstPath := filepath.Join(absDstBase, filepath.FromSlash(dstRel))
	if ioH.onCopyFile != nil {
		if err := ioH.onCopyFile(srcPath, dstPath); err != nil {
			return "", err
		}
	}
	info, exists, err := statStrictRoot(srcRoot, absSrcBase, srcRel, ioH)
	if err != nil {
		return "", err
	}
	if !exists || !isRegularSafeMode(info.Mode()) {
		return "", fmt.Errorf("source %s is missing or not a regular file", srcRel)
	}
	if dir := filepath.Dir(filepath.FromSlash(dstRel)); dir != "." && dir != "" {
		if err := mkdirAllRootSafe(dstRoot, absDstBase, filepath.ToSlash(dir), 0o750); err != nil {
			return "", err
		}
	}
	in, err := srcRoot.Open(srcRel)
	if err != nil {
		return "", err
	}
	defer in.Close()

	out, err := dstRoot.OpenFile(dstRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		_ = out.Close()
		_ = dstRoot.Remove(dstRel)
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = dstRoot.Remove(dstRel)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = dstRoot.Remove(dstRel)
		return "", err
	}
	copyHash := hex.EncodeToString(h.Sum(nil))

	// Re-hash destination to verify written bytes on disk match copyHash (defense against silent I/O error).
	verifyHash, err := hashRegularFileFromRootSafe(dstRoot, absDstBase, dstRel, ioH)
	if err != nil {
		_ = dstRoot.Remove(dstRel)
		return "", fmt.Errorf("verify copied file %s: %w", dstRel, err)
	}
	if verifyHash != copyHash {
		_ = dstRoot.Remove(dstRel)
		return "", fmt.Errorf("copied file checksum mismatch for %s", dstRel)
	}
	return copyHash, nil
}

// mkdirAllRootSafe creates nested subdirectories under root while rejecting any symlink/junction/file along the way.
func mkdirAllRootSafe(root *os.Root, absBase, relDir string, perm fs.FileMode) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	parts := strings.Split(relDir, "/")
	cur := ""
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return domain.ValidationError("INVALID_RELATIVE_PATH", "invalid directory segment")
		}
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		info, exists, err := statStrictRoot(root, absBase, cur, fsIOHooks{})
		if err != nil {
			return err
		}
		if exists {
			if !isDirSafeMode(info.Mode()) {
				return domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("expected directory at %s", cur))
			}
			continue
		}
		if err := root.Mkdir(cur, perm); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// hashRegularFileFromRootSafe opens and hashes a regular non-symlink non-reparse file through os.Root.
func hashRegularFileFromRootSafe(root *os.Root, absBase, rel string, ioH fsIOHooks) (string, error) {
	info, exists, err := statStrictRoot(root, absBase, rel, ioH)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", os.ErrNotExist
	}
	if !isRegularSafeMode(info.Mode()) {
		return "", domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("entry is not a regular file: %s", rel))
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// readRegularFileFromRootSafe reads a regular non-symlink non-reparse file with a strict byte cap.
func readRegularFileFromRootSafe(root *os.Root, absBase, rel string, maxBytes int64) ([]byte, error) {
	info, exists, err := statStrictRoot(root, absBase, rel, fsIOHooks{})
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, os.ErrNotExist
	}
	if !isRegularSafeMode(info.Mode()) {
		return nil, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("entry is not a regular file: %s", rel))
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, domain.ValidationError("FILE_TOO_LARGE", fmt.Sprintf("file %s exceeds %d byte limit", rel, maxBytes))
	}
	return data, nil
}

// syncDirTree recursively fsyncs relDir and all nested subdirectories bottom-up (POSIX; no-op on Windows, N-19).
func syncDirTree(root *os.Root, absBase, relDir string, ioH fsIOHooks) error {
	var dirs []string
	start := "."
	if relDir != "" && relDir != "." {
		start = relDir
	}
	err := fs.WalkDir(root.FS(), start, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p == "." {
				dirs = append(dirs, absBase)
			} else {
				dirs = append(dirs, filepath.Join(absBase, filepath.FromSlash(p)))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDirPlatform(dirs[i], ioH); err != nil {
			return err
		}
	}
	return nil
}

// checkFreeSpaceWithHooks checks available disk space using platform primitives (or test hook).
func checkFreeSpaceWithHooks(dir string, requiredBytes uint64, ioH fsIOHooks) error {
	var avail uint64
	var err error
	if ioH.onFreeSpace != nil {
		var handled bool
		avail, handled, err = ioH.onFreeSpace(dir)
		if err != nil {
			return err
		}
		if !handled {
			avail, err = availableDiskSpace(dir)
		}
	} else {
		avail, err = availableDiskSpace(dir)
	}
	if err != nil {
		return fmt.Errorf("check available disk space: %w", err)
	}
	if avail < requiredBytes {
		return domain.PreconditionError("INSUFFICIENT_DISK_SPACE",
			fmt.Sprintf("insufficient disk space on target volume: required %d bytes, available %d bytes", requiredBytes, avail))
	}
	return nil
}

// isOutOfSpaceError classifies platform-native disk-full / quota errors, SQLite SQLITE_FULL (13),
// and domain disk-space precondition errors uniformly across Linux and Windows (B3 / L-20).
func isOutOfSpaceError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENOSPC) || isPlatformOutOfSpaceError(err) {
		return true
	}
	if de, ok := domain.AsDomainError(err); ok {
		if de.Code == "INSUFFICIENT_DISK_SPACE" || de.Code == "ROLLBACK_INSUFFICIENT_SPACE" {
			return true
		}
	}
	type sqliteCoder interface{ Code() int }
	var sc sqliteCoder
	if errors.As(err, &sc) && (sc.Code()&0xff) == 13 { // SQLITE_FULL
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, pat := range []string{
		"insufficient_disk_space",
		"rollback_insufficient_space",
		"no space left",
		"sqlite_full",
		"database or disk is full",
		"not enough space on the disk",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}
