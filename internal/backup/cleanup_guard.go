package backup

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"dev.openportfolio/app/internal/domain"
)

// cleanupKind identifies a class of internal temporary/recovery artifact eligible for cleanup.
type cleanupKind int

const (
	cleanupVerifyScratch cleanupKind = iota
	cleanupPrep
	cleanupLegacyStage
	cleanupBackupStage
)

type cleanupEntry struct {
	rel   string
	isDir bool
}

// cleanupGuard centralizes the M-06 backup-preservation invariant shared by every cleanup entry point:
// nothing may be deleted merely because it sits at a cleanup position or carries a reserved prefix.
// A candidate is deletable ONLY when ALL of the following hold:
//   - its name exactly matches the generated internal grammar for its kind,
//   - it is a safe non-reparse directory tree without symlinks/irregular entries,
//   - it contains no backup bundle evidence (manifest.json / SHA256SUMS anywhere recursively),
//   - its complete content shape matches the provably internal artifact created by OpenPortfolio,
//   - it does not collide with an active TargetLayout entry, protected backup root, or protected source path.
//
// Anything ambiguous or bundle-containing is preserved and fails closed with CLEANUP_ARTIFACT_PROTECTED.
type cleanupGuard struct {
	layout           TargetLayout
	protectedTopSegs []string
	protectedPaths   []string
	io               fsIOHooks
}

func cleanupConflict(name, reason string) error {
	return domain.ConflictError("CLEANUP_ARTIFACT_PROTECTED",
		fmt.Sprintf("refusing cleanup of %q: %s (preserved fail-closed)", name, reason))
}

func (g cleanupGuard) validateAll(root *os.Root, absBase string, kind cleanupKind, names []string) error {
	ordered := append([]string(nil), names...)
	sort.Strings(ordered)
	for _, name := range ordered {
		if err := g.validateCandidate(root, absBase, kind, name); err != nil {
			return err
		}
	}
	return nil
}

func (g cleanupGuard) validateCandidate(root *os.Root, absBase string, kind cleanupKind, name string) error {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return cleanupConflict(name, "invalid cleanup artifact name")
	}
	if isActiveLayoutEntry(name, g.layout) {
		return cleanupConflict(name, "matches active target layout entry")
	}
	for _, seg := range g.protectedTopSegs {
		if seg != "" && strings.EqualFold(name, seg) {
			return cleanupConflict(name, "matches configured backup root inside target directory")
		}
	}
	absCand := filepath.Join(absBase, name)
	for _, p := range g.protectedPaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		pClean := filepath.Clean(p)
		if sameCanonicalDirPath(absCand, pClean) ||
			func() bool { _, ok := relPathIfInsideDir(absCand, pClean); return ok }() ||
			func() bool { _, ok := relPathIfInsideDir(pClean, absCand); return ok }() {
			return cleanupConflict(name, "overlaps selected restore source or protected backup path")
		}
	}
	info, exists, err := statStrictRoot(root, absBase, name, g.io)
	if err != nil {
		return err
	}
	if !exists {
		return cleanupConflict(name, "cleanup artifact disappeared or cannot be inspected safely")
	}
	if !info.IsDir() || !isDirSafeMode(info.Mode()) {
		return cleanupConflict(name, "not a regular non-reparse directory")
	}
	if !isValidGeneratedCleanupName(kind, name) {
		return cleanupConflict(name, "name does not match generated internal artifact grammar")
	}
	entries, evidence, err := inspectCleanupTree(root, absBase, name, g.io)
	if err != nil {
		return err
	}
	if evidence {
		return cleanupConflict(name, "contains backup bundle evidence (manifest.json/SHA256SUMS)")
	}
	if !isProvablyInternalShape(kind, entries, g.layout) {
		return cleanupConflict(name, "content does not match provably internal temporary artifact shape")
	}
	return nil
}

func isValidGeneratedCleanupName(kind cleanupKind, name string) bool {
	switch kind {
	case cleanupVerifyScratch:
		if !strings.HasPrefix(name, verifyScratchPrefix) {
			return false
		}
		return isLowerHexExact(strings.TrimPrefix(name, verifyScratchPrefix), 16)
	case cleanupPrep:
		if !strings.HasPrefix(name, prepPrefix) {
			return false
		}
		return isLowerHexExact(strings.TrimPrefix(name, prepPrefix), 32)
	case cleanupLegacyStage:
		if !strings.HasPrefix(name, legacyStagePrefix) {
			return false
		}
		suffix := strings.TrimPrefix(name, legacyStagePrefix)
		if len(suffix) == 0 || len(suffix) > 64 {
			return false
		}
		for i := 0; i < len(suffix); i++ {
			c := suffix[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || c == '-') {
				return false
			}
		}
		return true
	case cleanupBackupStage:
		if !strings.HasPrefix(name, backupStagePrefix) {
			return false
		}
		suffix := strings.TrimPrefix(name, backupStagePrefix)
		if len(suffix) == 0 || len(suffix) > 20 {
			return false
		}
		for i := 0; i < len(suffix); i++ {
			if suffix[i] < '0' || suffix[i] > '9' {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func isLowerHexExact(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isVerifyDirName(name string) bool {
	if !strings.HasPrefix(name, "verify-") {
		return false
	}
	return isLowerHexExact(strings.TrimPrefix(name, "verify-"), 16)
}

// inspectCleanupTree walks a candidate via os.Root without following links and reports all entries
// plus whether any recursive backup bundle marker file exists.
func inspectCleanupTree(root *os.Root, absBase, name string, ioH fsIOHooks) ([]cleanupEntry, bool, error) {
	subRoot, err := root.OpenRoot(name)
	if err != nil {
		return nil, false, err
	}
	defer subRoot.Close()
	absCand := filepath.Join(absBase, name)
	var entries []cleanupEntry
	evidence := false
	count := 0
	walkErr := fs.WalkDir(subRoot.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		count++
		if count > 20000 {
			return cleanupConflict(name, "artifact contains too many entries to prove ownership")
		}
		info, exists, stErr := statStrictRoot(subRoot, absCand, p, ioH)
		if stErr != nil {
			return stErr
		}
		if !exists {
			return cleanupConflict(name, "artifact entry disappeared during inspection")
		}
		if info.IsDir() {
			if !isDirSafeMode(info.Mode()) {
				return cleanupConflict(name, "unsafe directory entry")
			}
		} else if !isRegularSafeMode(info.Mode()) {
			return cleanupConflict(name, "unsafe non-regular entry")
		}
		base := path.Base(p)
		if !info.IsDir() && (strings.EqualFold(base, "manifest.json") || strings.EqualFold(base, "SHA256SUMS")) {
			evidence = true
		}
		entries = append(entries, cleanupEntry{rel: p, isDir: info.IsDir()})
		return nil
	})
	if walkErr != nil {
		return nil, evidence, walkErr
	}
	return entries, evidence, nil
}

func isProvablyInternalShape(kind cleanupKind, entries []cleanupEntry, layout TargetLayout) bool {
	switch kind {
	case cleanupVerifyScratch:
		return isAllowedVerifyScratchShape(entries, layout)
	case cleanupPrep:
		return isAllowedPrepShape(entries, layout)
	case cleanupLegacyStage:
		return isAllowedLegacyStageShape(entries, layout)
	case cleanupBackupStage:
		return isAllowedBackupStageShape(entries)
	default:
		return false
	}
}

func isAllowedScratchFileName(base string, layout TargetLayout) bool {
	lower := strings.ToLower(base)
	if layout.DBFile != "" {
		for _, n := range []string{layout.DBFile, layout.WALFile(), layout.SHMFile(), layout.JournalFile()} {
			if strings.EqualFold(base, n) {
				return true
			}
		}
	}
	for _, suffix := range []string{
		".sqlite", ".sqlite-wal", ".sqlite-shm", ".sqlite-journal",
		".db", ".db-wal", ".db-shm", ".db-journal",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func isAllowedVerifyScratchShape(entries []cleanupEntry, layout TargetLayout) bool {
	for _, e := range entries {
		parts := strings.Split(e.rel, "/")
		switch len(parts) {
		case 1:
			if !e.isDir || !isVerifyDirName(parts[0]) {
				return false
			}
		case 2:
			if e.isDir || !isVerifyDirName(parts[0]) || !isAllowedScratchFileName(parts[1], layout) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isAllowedActiveGenerationEntry(name string, isDir bool, layout TargetLayout) bool {
	if layout.ReceiptsDir != "" && strings.EqualFold(name, layout.ReceiptsDir) {
		return isDir
	}
	if layout.ConfigDir != "" && strings.EqualFold(name, layout.ConfigDir) {
		return isDir
	}
	for _, f := range []string{layout.DBFile, layout.WALFile(), layout.SHMFile(), layout.JournalFile()} {
		if layout.DBFile != "" && strings.EqualFold(name, f) {
			return !isDir
		}
	}
	return false
}

func isApplyingMarkerTempName(name string) bool {
	prefix := applyingMarkerFilename + "."
	suffix := ".tmp"
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) || len(name) <= len(prefix)+len(suffix) {
		return false
	}
	return isLowerHexExact(name[len(prefix):len(name)-len(suffix)], 16)
}

func isAllowedPrepShape(entries []cleanupEntry, layout TargetLayout) bool {
	for _, e := range entries {
		parts := strings.Split(e.rel, "/")
		if len(parts) == 1 {
			name := parts[0]
			if e.isDir {
				switch {
				case name == "new" || name == "prev":
				case isVerifyDirName(name):
				default:
					return false
				}
				continue
			}
			if name == applyingMarkerFilename || isApplyingMarkerTempName(name) {
				continue
			}
			return false
		}
		switch {
		case parts[0] == "new" || parts[0] == "prev":
			if len(parts) == 2 {
				if !isAllowedActiveGenerationEntry(parts[1], e.isDir, layout) {
					return false
				}
			} else {
				parentIsContentDir := (layout.ReceiptsDir != "" && strings.EqualFold(parts[1], layout.ReceiptsDir)) ||
					(layout.ConfigDir != "" && strings.EqualFold(parts[1], layout.ConfigDir))
				if !parentIsContentDir {
					return false
				}
			}
		case isVerifyDirName(parts[0]):
			if len(parts) != 2 || e.isDir || !isAllowedScratchFileName(parts[1], layout) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isAllowedLegacyStageDirName(name string, layout TargetLayout) bool {
	if name == "receipts" || name == "config" {
		return true
	}
	if layout.ReceiptsDir != "" && strings.EqualFold(name, layout.ReceiptsDir) {
		return true
	}
	if layout.ConfigDir != "" && strings.EqualFold(name, layout.ConfigDir) {
		return true
	}
	return false
}

func isAllowedLegacyStagedFileName(name string, layout TargetLayout) bool {
	if layout.DBFile != "" {
		for _, f := range []string{layout.DBFile, layout.WALFile(), layout.SHMFile(), layout.JournalFile()} {
			if strings.EqualFold(name, f) {
				return true
			}
		}
	}
	lower := strings.ToLower(name)
	if lower == defaultDBFilename || lower == defaultDBFilename+"-wal" ||
		lower == defaultDBFilename+"-shm" || lower == defaultDBFilename+"-journal" {
		return true
	}
	return strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".dat") || strings.HasSuffix(lower, ".part")
}

func isAllowedLegacyStageShape(entries []cleanupEntry, layout TargetLayout) bool {
	for _, e := range entries {
		parts := strings.Split(e.rel, "/")
		if len(parts) == 1 {
			name := parts[0]
			if e.isDir {
				if isAllowedLegacyStageDirName(name, layout) {
					continue
				}
				return false
			}
			if isAllowedLegacyStagedFileName(name, layout) {
				continue
			}
			return false
		}
		if !isAllowedLegacyStageDirName(parts[0], layout) {
			return false
		}
	}
	return true
}

func isAllowedBackupStageShape(entries []cleanupEntry) bool {
	for _, e := range entries {
		parts := strings.Split(e.rel, "/")
		if len(parts) == 1 {
			name := parts[0]
			if e.isDir {
				if name == "receipts" || name == "config" {
					continue
				}
				return false
			}
			lower := strings.ToLower(name)
			if lower == defaultDBFilename || lower == defaultDBFilename+"-wal" ||
				lower == defaultDBFilename+"-shm" || lower == defaultDBFilename+"-journal" ||
				strings.HasSuffix(lower, ".tmp") {
				continue
			}
			return false
		}
		if parts[0] != "receipts" && parts[0] != "config" {
			return false
		}
	}
	return true
}
