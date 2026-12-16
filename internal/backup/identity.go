package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

const (
	installationMarkerSchemaVersion = 1
	quarantineMarkerSchemaVersion   = 1
)

// InstallationMarker is a separate non-transactional marker distinguishing an intentionally
// fresh installation from a damaged existing installation (B-07, D-04).
// Never included in backups; preserved across restores (except validated corrupt-marker repair).
type InstallationMarker struct {
	SchemaVersion int          `json:"schemaVersion"`
	InstallID     string       `json:"installId"`
	Layout        TargetLayout `json:"layout"`
	CreatedAtUTC  string       `json:"createdAtUtc"`
}

// QuarantineMarker persists a durable pre-existing DB corruption state across TX cleanup
// and server restarts until a verified healthy RestoreFull commits (D-03, B-08).
type QuarantineMarker struct {
	SchemaVersion int          `json:"schemaVersion"`
	Reason        string       `json:"reason"`
	Layout        TargetLayout `json:"layout"`
	DBSHA256      string       `json:"dbSha256"`
	WALSHA256     string       `json:"walSha256,omitempty"`
	JournalSHA256 string       `json:"journalSha256,omitempty"`
	DetectedAtUTC string       `json:"detectedAtUtc"`
}

type installationMarkerStatus struct {
	Exists         bool
	Valid          bool
	Corrupt        bool
	IOErr          bool
	LayoutMismatch bool
	Marker         InstallationMarker
	Err            error
}

func inspectInstallationMarker(root *os.Root, absDir string, expectedLayout TargetLayout, ioH fsIOHooks) installationMarkerStatus {
	info, exists, err := statStrictRoot(root, absDir, installationMarkerFile, ioH)
	if err != nil {
		return installationMarkerStatus{Exists: true, IOErr: true, Err: fmt.Errorf("stat installation marker: %w", err)}
	}
	if !exists {
		return installationMarkerStatus{Exists: false}
	}
	if !isRegularSafeMode(info.Mode()) {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", "installation marker is not a regular file")}
	}
	raw, err := readRegularFileFromRootSafe(root, absDir, installationMarkerFile, maxMarkerJSONBytes)
	if err != nil {
		if de, ok := domain.AsDomainError(err); ok && de.Code == "FILE_TOO_LARGE" {
			return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", err.Error())}
		}
		return installationMarkerStatus{Exists: true, IOErr: true, Err: fmt.Errorf("read installation marker: %w", err)}
	}
	var m InstallationMarker
	if err := decodeStrictJSON(raw, &m); err != nil {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", fmt.Sprintf("invalid installation marker JSON: %v", err))}
	}
	if m.SchemaVersion != installationMarkerSchemaVersion {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", fmt.Sprintf("unsupported installation marker schemaVersion %d", m.SchemaVersion))}
	}
	if err := ValidateOpID(m.InstallID); err != nil {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", "invalid installId in installation marker")}
	}
	if err := ValidateTargetLayoutNames(m.Layout); err != nil {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", fmt.Sprintf("invalid layout in installation marker: %v", err))}
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAtUTC); err != nil {
		return installationMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_INSTALLATION_MARKER", "invalid createdAtUtc in installation marker")}
	}
	if !m.Layout.Equal(expectedLayout) {
		return installationMarkerStatus{
			Exists:         true,
			LayoutMismatch: true,
			Marker:         m,
			Err: domain.ConflictError("INSTALLATION_MARKER_LAYOUT_MISMATCH",
				fmt.Sprintf("installation marker layout (%s/%s/%s) disagrees with configured layout (%s/%s/%s)",
					m.Layout.DBFile, m.Layout.ReceiptsDir, m.Layout.ConfigDir,
					expectedLayout.DBFile, expectedLayout.ReceiptsDir, expectedLayout.ConfigDir)),
		}
	}
	return installationMarkerStatus{Exists: true, Valid: true, Marker: m}
}

func writeInstallationMarkerNoReplace(root *os.Root, absDir string, layout TargetLayout, ioH fsIOHooks) (InstallationMarker, error) {
	id, err := newOpID()
	if err != nil {
		return InstallationMarker{}, err
	}
	return writeInstallationMarkerWithIDNoReplace(root, absDir, layout, id, ioH)
}

func writeInstallationMarkerWithIDNoReplace(root *os.Root, absDir string, layout TargetLayout, installID string, ioH fsIOHooks) (InstallationMarker, error) {
	if err := ValidateOpID(installID); err != nil {
		var genErr error
		installID, genErr = newOpID()
		if genErr != nil {
			return InstallationMarker{}, genErr
		}
	}
	m := InstallationMarker{
		SchemaVersion: installationMarkerSchemaVersion,
		InstallID:     installID,
		Layout:        TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		CreatedAtUTC:  time.Now().UTC().Format(time.RFC3339Nano),
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return InstallationMarker{}, err
	}
	if err := publishBytesNoReplace(root, absDir, installationMarkerFile, b, 0o640, ioH); err != nil {
		return InstallationMarker{}, fmt.Errorf("publish installation marker: %w", err)
	}
	return m, nil
}

// replaceCorruptInstallationMarker removes a previously verified corrupt marker and writes a fresh valid one.
// ONLY called after validated COMMITTED restore with explicit AllowRepairCorruptInstallMarker OR
// explicit RepairInstallationMarker on a Scratch-verified HEALTHY DB (D-04, L-01, L-09).
func replaceCorruptInstallationMarker(root *os.Root, absDir string, layout TargetLayout, ioH fsIOHooks) (InstallationMarker, error) {
	return replaceCorruptInstallationMarkerWithID(root, absDir, layout, "", ioH)
}

func replaceCorruptInstallationMarkerWithID(root *os.Root, absDir string, layout TargetLayout, installID string, ioH fsIOHooks) (InstallationMarker, error) {
	if ioH.onCleanup != nil {
		if err := ioH.onCleanup(filepath.Join(absDir, installationMarkerFile)); err != nil {
			return InstallationMarker{}, fmt.Errorf("remove corrupt installation marker: %w", err)
		}
	}
	if err := root.Remove(installationMarkerFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return InstallationMarker{}, fmt.Errorf("remove corrupt installation marker: %w", err)
	}
	if err := syncDirPlatform(absDir, ioH); err != nil {
		return InstallationMarker{}, err
	}
	if installID == "" {
		return writeInstallationMarkerNoReplace(root, absDir, layout, ioH)
	}
	return writeInstallationMarkerWithIDNoReplace(root, absDir, layout, installID, ioH)
}

// EnsureInstallationMarkerLocked creates .openportfolio.installation.json (No-Replace) if absent
// after successful DB initialization/migration or existing-DB adoption (B-07, D-07).
// Fails closed if writing fails (never silently ignores adoption failures!).
func EnsureInstallationMarkerLocked(lock *DataDirLock, layout TargetLayout) (InstallationMarker, error) {
	if lock == nil || lock.Root() == nil {
		return InstallationMarker{}, fmt.Errorf("valid DataDirLock required")
	}
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return InstallationMarker{}, err
	}
	st := inspectInstallationMarker(lock.Root(), lock.CanonicalDir(), layout, fsIOHooks{})
	if st.Valid {
		return st.Marker, nil
	}
	if st.Exists {
		return InstallationMarker{}, st.Err
	}
	return writeInstallationMarkerNoReplace(lock.Root(), lock.CanonicalDir(), layout, fsIOHooks{})
}

type quarantineMarkerStatus struct {
	Exists  bool
	Valid   bool
	Corrupt bool
	Marker  QuarantineMarker
	Err     error
}

func inspectQuarantineMarker(root *os.Root, absDir string, expectedLayout TargetLayout, ioH fsIOHooks) quarantineMarkerStatus {
	info, exists, err := statStrictRoot(root, absDir, quarantineMarkerFile, ioH)
	if err != nil {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: fmt.Errorf("stat quarantine marker: %w", err)}
	}
	if !exists {
		return quarantineMarkerStatus{Exists: false}
	}
	if !isRegularSafeMode(info.Mode()) {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_QUARANTINE_MARKER", "quarantine marker is not a regular file")}
	}
	raw, err := readRegularFileFromRootSafe(root, absDir, quarantineMarkerFile, maxMarkerJSONBytes)
	if err != nil {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: fmt.Errorf("read quarantine marker: %w", err)}
	}
	var q QuarantineMarker
	if err := decodeStrictJSON(raw, &q); err != nil {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_QUARANTINE_MARKER", fmt.Sprintf("invalid quarantine marker: %v", err))}
	}
	if q.SchemaVersion != quarantineMarkerSchemaVersion || q.Reason == "" || !ValidateLowerHex64(q.DBSHA256) {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: domain.ValidationError("CORRUPT_QUARANTINE_MARKER", "incomplete quarantine marker")}
	}
	if !q.Layout.Equal(expectedLayout) {
		return quarantineMarkerStatus{Exists: true, Corrupt: true, Err: domain.ConflictError("QUARANTINE_LAYOUT_MISMATCH", "quarantine marker layout mismatch")}
	}
	return quarantineMarkerStatus{Exists: true, Valid: true, Marker: q}
}

func ensureQuarantineMarker(root *os.Root, absDir string, layout TargetLayout, dbSHA, walSHA, jrnSHA, reason string, ioH fsIOHooks) error {
	existing := inspectQuarantineMarker(root, absDir, layout, ioH)
	if existing.Valid && existing.Marker.DBSHA256 == dbSHA && existing.Marker.WALSHA256 == walSHA && existing.Marker.JournalSHA256 == jrnSHA {
		return nil
	}
	if existing.Exists {
		// Replace stale/corrupt quarantine marker with current forensic hashes.
		_ = root.Remove(quarantineMarkerFile)
		_ = syncDirPlatform(absDir, ioH)
	}
	q := QuarantineMarker{
		SchemaVersion: quarantineMarkerSchemaVersion,
		Reason:        reason,
		Layout:        TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		DBSHA256:      dbSHA,
		WALSHA256:     walSHA,
		JournalSHA256: jrnSHA,
		DetectedAtUTC: time.Now().UTC().Format(time.RFC3339Nano),
	}
	b, err := json.MarshalIndent(q, "", "  ")
	if err != nil {
		return err
	}
	return publishBytesNoReplace(root, absDir, quarantineMarkerFile, b, 0o640, ioH)
}

func clearQuarantineMarker(root *os.Root, absDir string, ioH fsIOHooks) error {
	_, exists, stErr := statStrictRoot(root, absDir, quarantineMarkerFile, ioH)
	if stErr != nil {
		return fmt.Errorf("stat quarantine marker before clear: %w", stErr)
	}
	if !exists {
		return nil
	}
	if ioH.onCleanup != nil {
		if err := ioH.onCleanup(filepath.Join(absDir, quarantineMarkerFile)); err != nil {
			return fmt.Errorf("clear quarantine marker: %w", err)
		}
	}
	if err := root.Remove(quarantineMarkerFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirPlatform(absDir, ioH)
}

// cleanOrphanedMarkerTemps best-effort removes orphaned *.tmp files left behind by interrupted
// installation or quarantine marker writes without ever touching the markers themselves (L-16).
func cleanOrphanedMarkerTemps(root *os.Root, absDir string, ioH fsIOHooks) {
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".tmp") {
			continue
		}
		if !strings.HasPrefix(name, installationMarkerFile+".") && !strings.HasPrefix(name, quarantineMarkerFile+".") {
			continue
		}
		if info, exists, stErr := statStrictRoot(root, absDir, name, ioH); stErr == nil && exists && isRegularSafeMode(info.Mode()) {
			_ = root.Remove(name)
		}
	}
}

// RepairInstallationMarker explicitly repairs a corrupt .openportfolio.installation.json
// ONLY when no TX/quarantine/legacy state exists and the active DB passes Scratch-only HEALTHY check (D-04).
func RepairInstallationMarker(ctx context.Context, layout TargetLayout) (InstallationMarker, error) {
	var err error
	layout, err = validateAndCanonicalizeLayout(layout)
	if err != nil {
		return InstallationMarker{}, err
	}
	lock, err := AcquireDataDirLockExisting(layout.TargetDir)
	if err != nil {
		return InstallationMarker{}, err
	}
	defer func() { _ = lock.Release() }()

	root := lock.Root()
	canonDir := lock.CanonicalDir()
	layout.TargetDir = canonDir

	// Refuse repair if any TX, quarantine, or legacy restore artifact exists.
	inv, err := scanTargetRestoreArtifacts(root, canonDir)
	if err != nil {
		return InstallationMarker{}, err
	}
	if len(inv.txDirs) > 0 || len(inv.legacyJournals) > 0 || len(inv.legacyPrevDirs) > 0 {
		return InstallationMarker{}, domain.ConflictError("REPAIR_BLOCKED_BY_RESTORE_STATE",
			"cannot repair installation marker while restore or legacy artifacts exist")
	}
	if q := inspectQuarantineMarker(root, canonDir, layout, fsIOHooks{}); q.Exists {
		return InstallationMarker{}, domain.ConflictError("DB_QUARANTINED_CORRUPT",
			"cannot repair installation marker while database is quarantined as corrupt")
	}

	// L-16: Refuse rotating an already valid installation marker (preserves installId identity!).
	im := inspectInstallationMarker(root, canonDir, layout, fsIOHooks{})
	if im.IOErr {
		return InstallationMarker{}, im.Err
	}
	if im.Valid {
		return InstallationMarker{}, domain.ConflictError("INSTALLATION_MARKER_ALREADY_VALID",
			"installation marker is already valid; refusing unnecessary installId rotation")
	}

	// Verify active DB exists and is HEALTHY on an isolated scratch copy.
	scratchParent, shouldClean, err := resolveVerifyScratchParent("", canonDir)
	if err != nil {
		return InstallationMarker{}, err
	}
	if shouldClean {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	sq := verifySQLiteOnScratch(ctx, root, canonDir, layout.DBFile, scratchParent, true, fsIOHooks{})
	if sq.Health != SQLiteHealthHealthy {
		return InstallationMarker{}, domain.ValidationError("REPAIR_REQUIRES_HEALTHY_DB",
			fmt.Sprintf("cannot repair installation marker: active database is not healthy (%s: %s)", sq.Health, sq.Reason))
	}

	return replaceCorruptInstallationMarker(root, canonDir, layout, fsIOHooks{})
}
