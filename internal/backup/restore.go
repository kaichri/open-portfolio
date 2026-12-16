package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

// RestoreHooks allows deterministic fault and real child-process os.Exit(137) injection
// at every Prep, TX, Swap, Verify, Commit, and Cleanup boundary. Must be nil in production.
type RestoreHooks struct {
	AfterPrepMkdir           func() error
	AfterPrepNew             func() error
	AfterPrepPrevDB          func() error
	AfterPrepPrevWAL         func() error
	AfterPrepPrev            func() error
	AfterPrepApplyingWritten func() error
	AfterPublishTX           func() error
	AfterDiscardDB           func() error
	AfterDiscardWAL          func() error
	AfterDiscardReceipts     func() error
	AfterDiscardConfig       func() error
	AfterSwapDB              func() error
	AfterSwapReceipts        func() error
	AfterSwapConfig          func() error
	BeforeCommit             func() error
	AfterCommitBeforeCleanup func() error
	AfterCleanupSubdirs      func() error
	AfterCleanupApplying     func() error
	AfterCleanupDone         func() error
	OnRename                 func(src, dst string) error
	OnRenameNoReplace        func(src, dst string, isDir bool) error
	OnSyncDir                func(dir string) error
	OnCleanup                func(path string) error
	OnStat                   func(path string) error
	OnFreeSpace              func(dir string) (uint64, bool, error)
	OnCopyFile               func(src, dst string) error
	OnAfterLink              func(src, dst string) error
}

// RecoveryHooks allows deterministic fault and hard-exit injection during Recovery itself.
type RecoveryHooks struct {
	AfterPrevValidated     func() error
	AfterResidueCleanup    func() error
	AfterDiscardActive     func() error
	AfterRestoreDB         func() error
	AfterRestoreWAL        func() error
	AfterRestoreReceipts   func() error
	AfterRestoreConfig     func() error
	AfterPostVerify        func() error
	BeforeCleanup          func() error
	AfterCleanupSubdirs    func() error
	AfterCleanupApplying   func() error
	AfterCleanupDone       func() error
	OnRename               func(src, dst string) error
	OnRenameNoReplace      func(src, dst string, isDir bool) error
	OnSyncDir              func(dir string) error
	OnCleanup              func(path string) error
	OnStat                 func(path string) error
	OnFreeSpace            func(dir string) (uint64, bool, error)
	OnCopyFile             func(src, dst string) error
	OnAfterLink            func(src, dst string) error
}

// RestoreOptions configures a full offline generation restore (Option C').
type RestoreOptions struct {
	BackupDir                       string
	TargetDBPath                    string
	TargetReceiptsDir               string // Defaults to <dir(TargetDBPath)>/receipts
	TargetConfigDir                 string // Defaults to <dir(TargetDBPath)>/config
	ScratchDir                      string // Optional writable scratch parent for bundle verification
	AllowIncompleteRestore          bool
	AllowRemoveTargetReceipts       bool
	AllowReplaceTargetReceipts      bool
	AllowRemoveTargetConfig         bool
	AllowReplaceTargetConfig        bool
	AllowRepairCorruptInstallMarker bool
	ExpectedPlanDigest              string        // Mandatory whenever PlanRestore reports ANY blocker (B-09)
	Hooks                           *RestoreHooks // Test-only fault/crash injection hooks
}

// RestoreResult reports the restored manifest, plan digest, and any non-blocking cleanup backlog.
type RestoreResult struct {
	Manifest       Manifest `json:"manifest"`
	PlanDigest     string   `json:"planDigest"`
	CleanupPending bool     `json:"cleanupPending"`
	CleanupWarning string   `json:"cleanupWarning,omitempty"`
}

// RecoveryResult reports the recovery outcome and non-blocking cleanup state (N-17, N-21).
type RecoveryResult struct {
	Action         string `json:"action"` // NONE | CLEANED_STAGE | CLEANED_EMPTY_TX | ROLLED_BACK | ROLLED_BACK_PREEXISTING_CORRUPT | FINALIZED_COMMIT
	CleanupPending bool   `json:"cleanupPending"`
	CleanupWarning string `json:"cleanupWarning,omitempty"`
	Quarantined    bool   `json:"quarantined,omitempty"`
}

// StartupOptions configures PrepareDataDirForStartup (S1–S7 Startup Guard, B-07, D-03, D-07).
type StartupOptions struct {
	Layout     TargetLayout
	BackupDir  string // Configured backup root (defaults to <targetDir>/backups)
	ScratchDir string // Optional writable scratch parent for S2/DONE SQLite checks
	Hooks      *RecoveryHooks
}

// LegacyInspectionReport provides a strictly read-only, non-destructive diagnosis of legacy M4.1e/M4.2 artifacts (D-09).
type LegacyInspectionReport struct {
	TargetDir           string   `json:"targetDir"`
	HasLegacyArtifacts  bool     `json:"hasLegacyArtifacts"`
	OnlySafeStageDirs   bool     `json:"onlySafeStageDirs"`
	CleanedStageDirs    []string `json:"cleanedStageDirs,omitempty"`
	LegacyJournals      []string `json:"legacyJournals,omitempty"`
	LegacyPrevDirs      []string `json:"legacyPrevDirs,omitempty"`
	LegacyStageDirs     []string `json:"legacyStageDirs,omitempty"`
	V3TXDirs            []string `json:"v3TxDirs,omitempty"`
	ActiveDBPresent     bool     `json:"activeDbPresent"`
	ActiveWALPresent    bool     `json:"activeWalPresent"`
	ParsedJournalState  string   `json:"parsedJournalState,omitempty"`
	ManualRecoverySteps []string `json:"manualRecoverySteps,omitempty"`
}

// RestoreBackup restores a verified Manifest 2.1 backup generation into targetDBPath's directory
// with default receipts/config names. Fails closed if any N-09 blocker is present.
func RestoreBackup(ctx context.Context, backupDir, targetDBPath string) (Manifest, error) {
	res, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:    backupDir,
		TargetDBPath: targetDBPath,
	})
	return res.Manifest, err
}

// RestoreFull executes Option C' offline restore and returns the restored Manifest.
func RestoreFull(ctx context.Context, opts RestoreOptions) (Manifest, error) {
	res, err := RestoreFullDetailed(ctx, opts)
	return res.Manifest, err
}

// RestoreFullDetailed executes the full Option C' offline generation restore:
// Phase 0: Canonical TargetLayout, Same-FS Preflight, exclusive OS lock, Single-TX & Legacy check,
//          Manifest 2.1 VerifyBackup, PlanRestore + Digest enforcement, Free-Space Preflight.
// Phase 1: Non-authoritative .restore-prep-<opID>/ (new/, prev/ with multi-file consistency,
//          Tri-State Scratch SQLite check, 2nd PlanDigest TOCTOU check, recursive dir fsyncs,
//          Write-Once 01-applying.json inside prep).
// Phase 2: Atomic No-Replace Prep -> .restore-tx-<opID>/ publication + syncDir(targetDir).
// Phase 3: Active -> discard, No-Replace install new/ -> active, Scratch-only post-swap verify.
// Phase 4: Self-contained Write-Once 02-done.json (COMMITTED) + syncDir(txDir) + quarantine clear / marker update.
// Phase 5: Reverse-Order Cleanup with 4 POSIX Fsync barriers (non-blocking CleanupPending on held file).
func RestoreFullDetailed(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	if strings.TrimSpace(opts.BackupDir) == "" || strings.TrimSpace(opts.TargetDBPath) == "" {
		return RestoreResult{}, domain.ValidationError("INVALID_RESTORE_OPTIONS", "backupDir and targetDbPath are required")
	}
	ioH := ioHooksFromRestore(opts.Hooks)

	// Phase 0a: Validate layout & safely create targetDir if absent (D-07).
	layout, err := ResolveTargetLayout(opts.TargetDBPath, opts.TargetReceiptsDir, opts.TargetConfigDir)
	if err != nil {
		return RestoreResult{}, err
	}
	// M-05/M-06: Validate external source and scratch path forms AND capture canonical source path
	// BEFORE any target mutation, directory creation, or cleanup. The selected restore source is
	// then protected against every cleanup candidate in Phase 0c.
	canonSourceBundle, err := canonicalizeExistingOrParentDirWithCode(opts.BackupDir, "BACKUP_INVALID")
	if err != nil {
		return RestoreResult{}, err
	}
	effectiveScratch := strings.TrimSpace(opts.ScratchDir)
	if effectiveScratch == "" {
		effectiveScratch = strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"))
	}
	if effectiveScratch != "" {
		if _, sErr := ValidateScratchDir(effectiveScratch, canonSourceBundle); sErr != nil {
			return RestoreResult{}, sErr
		}
	}
	canonDir, err := EnsureTargetDirSafe(layout.TargetDir)
	if err != nil {
		return RestoreResult{}, err
	}
	layout.TargetDir = canonDir

	// Same-FS preflight for targetDir and existing active children (B-02).
	if err := verifySameFilesystem(layout.TargetDir, layout.DBPath(), layout.ReceiptsPath(), layout.ConfigPath()); err != nil {
		return RestoreResult{}, err
	}

	// Phase 0b: Exclusive OS lock on canonical targetDir (D-08).
	lock, err := AcquireDataDirLockExisting(layout.TargetDir)
	if err != nil {
		return RestoreResult{}, err
	}
	defer func() { _ = lock.Release() }()
	targetRoot := lock.Root()

	// Phase 0c: Single-TX & Legacy check (B-15, D-09, D-13).
	inv, err := scanTargetRestoreArtifacts(targetRoot, layout.TargetDir)
	if err != nil {
		return RestoreResult{}, err
	}
	if len(inv.legacyJournals) > 0 || len(inv.legacyPrevDirs) > 0 {
		return RestoreResult{}, domain.ConflictError("LEGACY_RESTORE_ARTIFACTS_DETECTED",
			"legacy restore artifacts exist in target directory; inspect with 'openportfolio recover-restore --legacy' before restoring")
	}
	// M-06: Validate ALL cleanup candidates against the selected restore source and backup-bundle
	// preservation invariant BEFORE deleting anything. The selected restore source can never be
	// deleted here, even when positioned inside a reserved-prefix directory.
	cleanupG := cleanupGuard{layout: layout, protectedPaths: []string{canonSourceBundle}, io: ioH}
	if err := cleanupG.validateAll(targetRoot, layout.TargetDir, cleanupPrep, inv.prepDirs); err != nil {
		return RestoreResult{}, err
	}
	if err := cleanupG.validateAll(targetRoot, layout.TargetDir, cleanupLegacyStage, inv.legacyStageDirs); err != nil {
		return RestoreResult{}, err
	}
	for _, txName := range inv.txDirs {
		txAbs := filepath.Join(layout.TargetDir, txName)
		if sameCanonicalDirPath(canonSourceBundle, txAbs) {
			return RestoreResult{}, domain.ConflictError("CLEANUP_ARTIFACT_PROTECTED",
				"selected restore source equals an existing restore transaction directory (preserved fail-closed)")
		}
		if _, inside := relPathIfInsideDir(canonSourceBundle, txAbs); inside {
			return RestoreResult{}, domain.ConflictError("CLEANUP_ARTIFACT_PROTECTED",
				"selected restore source resides inside an existing restore transaction directory (preserved fail-closed)")
		}
	}
	// Clean validated non-authoritative .restore-prep-* and safe L0 .restore-stage-* dirs.
	for _, p := range inv.prepDirs {
		_ = targetRoot.RemoveAll(p)
	}
	for _, s := range inv.legacyStageDirs {
		_ = targetRoot.RemoveAll(s)
	}
	if len(inv.txDirs) > 1 {
		return RestoreResult{}, domain.ConflictError("MULTIPLE_RESTORE_TRANSACTIONS",
			"multiple .restore-tx-* directories exist in target directory (fail-closed)")
	}
	if len(inv.txDirs) == 1 {
		txName := inv.txDirs[0]
		empty, emptyErr := isDirEmptyRoot(targetRoot, txName)
		if emptyErr != nil {
			return RestoreResult{}, fmt.Errorf("inspect existing tx dir: %w", emptyErr)
		}
		if empty {
			// D-13: Empty TX dir (crash after 02 removal) is safely removed in Phase 0.
			if err := targetRoot.Remove(txName); err != nil {
				return RestoreResult{}, fmt.Errorf("remove empty tx dir: %w", err)
			}
			_ = syncDirPlatform(layout.TargetDir, ioH)
		} else {
			// Check whether existing TX is DONE (try to finish cleanup) or unresolved (RESTORE_RECOVERY_REQUIRED).
			txRoot, oErr := targetRoot.OpenRoot(txName)
			if oErr != nil {
				return RestoreResult{}, fmt.Errorf("open existing tx dir: %w", oErr)
			}
			txAbs := filepath.Join(layout.TargetDir, txName)
			_, hasDone, dErr := statStrictRoot(txRoot, txAbs, doneMarkerFilename, ioH)
			_ = txRoot.Close()
			if dErr != nil {
				return RestoreResult{}, dErr
			}
			if !hasDone {
				return RestoreResult{}, domain.ConflictError("RESTORE_RECOVERY_REQUIRED",
					"an unresolved restore transaction exists in target directory; run recover-restore first")
			}
			// Single-TX invariant (B-15): attempt to finish DONE cleanup; if still locked, refuse to create a 2nd TX!
			recRes, recErr := recoverSingleTXLocked(ctx, targetRoot, layout, txName, opts.ScratchDir, nil, ioH)
			if recErr != nil {
				return RestoreResult{}, recErr
			}
			if recRes.CleanupPending {
				return RestoreResult{}, domain.ConflictError("RESTORE_CLEANUP_PENDING",
					fmt.Sprintf("previous restore transaction %s still has pending cleanup (%s); resolve before starting a new restore", txName, recRes.CleanupWarning))
			}
		}
	}

	// Phase 0d: Full Manifest 2.1 verification (Scratch-only, D-01, B-05, B-10).
	manifest, bundleDetails, err := verifyBackupDetailed(ctx, opts.BackupDir, VerifyOptions{ScratchDir: opts.ScratchDir, ioHooks: ioH})
	if err != nil {
		return RestoreResult{}, fmt.Errorf("refusing restore of invalid backup: %w", err)
	}

	// Phase 0e: PlanRestore under lock + PlanDigest & individual acknowledgement enforcement (B-09).
	snap0, err := captureTargetInventoryReadOnly(targetRoot, layout.TargetDir, layout, ioH)
	if err != nil {
		return RestoreResult{}, err
	}
	plan0, err := buildRestorePlanFromInventories(layout, bundleDetails, snap0, opts)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := isRestoreAuthorizedByOptions(plan0, opts); err != nil {
		return RestoreResult{}, err
	}

	// Phase 0f: Free-Space Preflight (B-14: S_new + 2*S_prev + S_scratch + Margin).
	sPrev := uint64(snap0.dbBytes + snap0.walBytes + snap0.journalBytes + snap0.receiptBytes + snap0.configBytes)
	sNew := uint64(manifest.DatabaseSizeBytes)
	bundleAbs, _ := filepath.Abs(opts.BackupDir)
	bundleRoot, err := os.OpenRoot(bundleAbs)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("open backup bundle root: %w", err)
	}
	defer bundleRoot.Close()
	for rel := range manifest.ReceiptFiles {
		if st, sErr := bundleRoot.Lstat("receipts/" + rel); sErr == nil {
			sNew += uint64(st.Size())
		}
	}
	for rel := range manifest.ConfigFiles {
		if st, sErr := bundleRoot.Lstat("config/" + rel); sErr == nil {
			sNew += uint64(st.Size())
		}
	}
	sPrevSQLite := uint64(snap0.dbBytes + snap0.walBytes + snap0.journalBytes)
	sNewSQLite := uint64(manifest.DatabaseSizeBytes)
	sScratch := sPrevSQLite
	if sNewSQLite > sScratch {
		sScratch = sNewSQLite
	}
	margin := (sPrev + sNew) / 10
	if margin < 32<<20 {
		margin = 32 << 20
	}
	requiredFree := sNew + 2*sPrev + sScratch + margin
	if err := checkFreeSpaceWithHooks(layout.TargetDir, requiredFree, ioH); err != nil {
		return RestoreResult{}, err
	}

	// Phase 1: Non-authoritative .restore-prep-<opID>/ (ZERO active path mutations!).
	opID, err := newOpID()
	if err != nil {
		return RestoreResult{}, err
	}
	prepName := prepPrefix + opID
	txName := txPrefix + opID
	prepAbs := filepath.Join(layout.TargetDir, prepName)

	if err := targetRoot.Mkdir(prepName, 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("create exclusive prep dir: %w", err)
	}
	cleanupPrepOnFail := true
	defer func() {
		if cleanupPrepOnFail {
			_ = targetRoot.RemoveAll(prepName)
		}
	}()
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterPrepMkdir }); err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupPrepOnFail = false
		}
		return RestoreResult{}, err
	}

	prepRoot, err := targetRoot.OpenRoot(prepName)
	if err != nil {
		return RestoreResult{}, fmt.Errorf("open prep root: %w", err)
	}
	defer func() {
		if prepRoot != nil {
			_ = prepRoot.Close()
		}
	}()

	// 1a. Build prep/new/ completely, verify hashes & Scratch-only SQLite!
	if err := prepRoot.Mkdir("new", 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("create prep/new: %w", err)
	}
	newRoot, err := prepRoot.OpenRoot("new")
	if err != nil {
		return RestoreResult{}, err
	}
	newAbs := filepath.Join(prepAbs, "new")
	newDBHash, err := copyFileExclusiveWithHash(bundleRoot, bundleAbs, manifest.DatabaseFile, newRoot, newAbs, layout.DBFile, 0o640, ioH)
	if err != nil {
		_ = newRoot.Close()
		return RestoreResult{}, fmt.Errorf("stage new db: %w", err)
	}
	if newDBHash != manifest.DatabaseSHA256 {
		_ = newRoot.Close()
		return RestoreResult{}, domain.ValidationError("CHECKSUM_MISMATCH", "staged new db checksum mismatch")
	}
	newReceiptFiles := map[string]string{}
	hasNewReceipts := len(manifest.ReceiptFiles) > 0
	if hasNewReceipts {
		if err := newRoot.Mkdir(layout.ReceiptsDir, 0o750); err != nil {
			_ = newRoot.Close()
			return RestoreResult{}, err
		}
		for rel, expHash := range manifest.ReceiptFiles {
			gotHash, err := copyFileExclusiveWithHash(bundleRoot, bundleAbs, "receipts/"+rel, newRoot, newAbs, layout.ReceiptsDir+"/"+rel, 0o640, ioH)
			if err != nil {
				_ = newRoot.Close()
				return RestoreResult{}, fmt.Errorf("stage new receipt %s: %w", rel, err)
			}
			if gotHash != expHash {
				_ = newRoot.Close()
				return RestoreResult{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("staged receipt checksum mismatch for %s", rel))
			}
			newReceiptFiles[rel] = gotHash
		}
	}
	newConfigFiles := map[string]string{}
	hasNewConfig := len(manifest.ConfigFiles) > 0
	if hasNewConfig {
		if err := newRoot.Mkdir(layout.ConfigDir, 0o750); err != nil {
			_ = newRoot.Close()
			return RestoreResult{}, err
		}
		for rel, expHash := range manifest.ConfigFiles {
			gotHash, err := copyFileExclusiveWithHash(bundleRoot, bundleAbs, "config/"+rel, newRoot, newAbs, layout.ConfigDir+"/"+rel, 0o640, ioH)
			if err != nil {
				_ = newRoot.Close()
				return RestoreResult{}, fmt.Errorf("stage new config %s: %w", rel, err)
			}
			if gotHash != expHash {
				_ = newRoot.Close()
				return RestoreResult{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("staged config checksum mismatch for %s", rel))
			}
			newConfigFiles[rel] = gotHash
		}
	}
	// Scratch-only SQLite verification of prep/new/ (never opens new DB in-place, B-05!).
	sqNew := verifySQLiteOnScratch(ctx, newRoot, newAbs, layout.DBFile, prepAbs, false, ioH)
	if sqNew.Health != SQLiteHealthHealthy {
		_ = newRoot.Close()
		return RestoreResult{}, fmt.Errorf("staged new db verification failed (%s): %v", sqNew.Health, sqNew.Err)
	}
	if sqNew.Inspection.ledgerEventCount != manifest.LedgerEventCount || sqNew.Inspection.inputRevision != manifest.InputRevision {
		_ = newRoot.Close()
		return RestoreResult{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "staged new db metadata disagrees with manifest")
	}
	if err := syncDirTree(newRoot, newAbs, ".", ioH); err != nil {
		_ = newRoot.Close()
		return RestoreResult{}, fmt.Errorf("sync prep/new tree: %w", err)
	}
	_ = newRoot.Close()

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterPrepNew }); err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupPrepOnFail = false
		}
		return RestoreResult{}, err
	}

	// 1b. Build immutable prep/prev/ by COPYING active generation (with multi-file consistency check, B-04/D-11!).
	if err := prepRoot.Mkdir("prev", 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("create prep/prev: %w", err)
	}
	prevRoot, err := prepRoot.OpenRoot("prev")
	if err != nil {
		return RestoreResult{}, err
	}
	prevAbs := filepath.Join(prepAbs, "prev")

	prevManifest, prevSnap, err := captureAndCopyPrevGeneration(ctx, targetRoot, layout.TargetDir, prevRoot, prevAbs, prepAbs, layout, opts.Hooks, ioH)
	_ = prevRoot.Close()
	if err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupPrepOnFail = false
		}
		return RestoreResult{}, err
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterPrepPrev }); err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupPrepOnFail = false
		}
		return RestoreResult{}, err
	}

	// 1c. Second PlanDigest check against ACTUAL copied prev/ snapshot (zero cooperative TOCTOU, B-09!).
	plan1, err := buildRestorePlanFromInventories(layout, bundleDetails, prevSnap, opts)
	if err != nil {
		return RestoreResult{}, err
	}
	if plan1.PlanDigest != plan0.PlanDigest {
		return RestoreResult{}, domain.ConflictError("RESTORE_PLAN_DIGEST_MISMATCH",
			"target state changed between pre-flight plan and prev snapshot; aborting cleanly in PREP with zero active mutations")
	}
	if err := isRestoreAuthorizedByOptions(plan1, opts); err != nil {
		return RestoreResult{}, err
	}

	// 1d. Write-Once 01-applying.json INSIDE prepDir (with recursive syncDirTree first).
	if err := syncDirPlatform(prepAbs, ioH); err != nil {
		return RestoreResult{}, fmt.Errorf("sync prep dir before 01 marker: %w", err)
	}
	applying := ApplyingMarker{
		SchemaVersion: txMarkerSchemaVersion,
		OpID:          opID,
		State:         "APPLYING",
		Layout:        TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		PlanDigest:    plan1.PlanDigest,
		PrevInstallID: prevSnap.installID,
		Prev:          prevManifest,
		New: NewGenerationManifest{
			DBSHA256:                manifest.DatabaseSHA256,
			LedgerEventCount:        manifest.LedgerEventCount,
			InputRevision:           manifest.InputRevision,
			MigrationCount:          manifest.MigrationCount,
			MaxMigrationVersion:     manifest.MaxMigrationVersion,
			HasReceiptsDir:          hasNewReceipts,
			ReceiptFiles:            nonEmptyMap(newReceiptFiles),
			HasConfigDir:            hasNewConfig,
			ConfigFiles:             nonEmptyMap(newConfigFiles),
			BundleManifestSHA256:    bundleDetails.ManifestSHA256,
			BundleComplete:          manifest.BundleComplete,
			MissingReceiptDocuments: append([]string(nil), manifest.MissingReceiptDocuments...),
		},
		CreatedAtUTC: time.Now().UTC().Format(time.RFC3339Nano),
	}
	applyingBytes, err := json.MarshalIndent(applying, "", "  ")
	if err != nil {
		return RestoreResult{}, err
	}
	if err := publishBytesNoReplace(prepRoot, prepAbs, applyingMarkerFilename, applyingBytes, 0o640, ioH); err != nil {
		return RestoreResult{}, fmt.Errorf("publish 01-applying.json in prep: %w", err)
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterPrepApplyingWritten }); err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupPrepOnFail = false
		}
		return RestoreResult{}, err
	}

	// Close prepRoot before renaming prepDir -> txDir (required on Windows!).
	_ = prepRoot.Close()
	prepRoot = nil

	// Phase 2: Atomic No-Replace publication .restore-prep-<opID> -> .restore-tx-<opID> (B-01, C-02)!
	if err := renameNoReplacePlatform(layout.TargetDir, prepName, txName, true, ioH); err != nil {
		if errors.Is(err, ErrPublishedSyncFailed) {
			// B-01 critical rule: TX rename succeeded, syncDir(targetDir) failed -> NEVER delete TX and NEVER mutate active paths!
			cleanupPrepOnFail = false
			return RestoreResult{}, fmt.Errorf("tx directory published but targetDir fsync failed (active paths untouched; run recover-restore): %w", err)
		}
		return RestoreResult{}, fmt.Errorf("publish prep to tx (no-replace): %w", err)
	}
	cleanupPrepOnFail = false // TX now owns the transaction!

	txAbs := filepath.Join(layout.TargetDir, txName)

	// Helper to trigger deterministic direct rollback on any Phase 3 error (NEVER on ErrSimulatedCrash!).
	handleApplyError := func(stepErr error) (RestoreResult, error) {
		if errors.Is(stepErr, ErrSimulatedCrash) {
			return RestoreResult{}, stepErr
		}
		rbRes, rbErr := executeDirectRollbackLocked(ctx, targetRoot, layout, txName, applying, nil, fsIOHooks{})
		if rbErr != nil {
			return RestoreResult{}, fmt.Errorf("%w (rollback error: %v)", stepErr, rbErr)
		}
		return RestoreResult{CleanupPending: rbRes.CleanupPending, CleanupWarning: rbRes.CleanupWarning}, stepErr
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterPublishTX }); err != nil {
		return handleApplyError(err)
	}

	// Phase 3: Forward Swap (active -> discard, No-Replace new/ -> active, Scratch-only post-swap verify).
	// B3 / L-05: Full fail-closed 3rd target inventory guard immediately before the first active move!
	// Never swallows errors and checks ALL authoritative artifacts (DB, WAL, Journal, Receipts, Config, Marker).
	preMoveSnap, pmErr := captureTargetInventoryReadOnly(targetRoot, layout.TargetDir, layout, ioH)
	if pmErr != nil {
		return handleApplyError(fmt.Errorf("pre-swap target inventory check failed: %w", pmErr))
	}
	if preMoveSnap.hadDB != prevSnap.hadDB ||
		preMoveSnap.dbSHA256 != prevSnap.dbSHA256 ||
		preMoveSnap.hadWAL != prevSnap.hadWAL ||
		preMoveSnap.walSHA256 != prevSnap.walSHA256 ||
		preMoveSnap.hadJournal != prevSnap.hadJournal ||
		preMoveSnap.journalSHA256 != prevSnap.journalSHA256 ||
		preMoveSnap.hadReceiptsDir != prevSnap.hadReceiptsDir ||
		!mapsEqualString(preMoveSnap.receiptFiles, prevSnap.receiptFiles) ||
		preMoveSnap.hadConfigDir != prevSnap.hadConfigDir ||
		!mapsEqualString(preMoveSnap.configFiles, prevSnap.configFiles) ||
		preMoveSnap.installID != prevSnap.installID ||
		preMoveSnap.installMarkerCorrupt != prevSnap.installMarkerCorrupt {
		return handleApplyError(domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "active target changed immediately prior to swap"))
	}

	discardNonce, err := newNonce()
	if err != nil {
		return handleApplyError(err)
	}
	discardRel := "discard-" + discardNonce
	discardAbs := filepath.Join(txAbs, discardRel)
	txRoot, err := targetRoot.OpenRoot(txName)
	if err != nil {
		return handleApplyError(err)
	}
	if err := txRoot.Mkdir(discardRel, 0o700); err != nil {
		_ = txRoot.Close()
		return handleApplyError(err)
	}
	_ = txRoot.Close()
	if err := syncDirPlatform(txAbs, ioH); err != nil {
		return handleApplyError(err)
	}

	// Move existing active artifacts to tx/discard-<nonce>/.
	moveActiveToDiscard := func(name string, isDir bool, afterHook func(*RestoreHooks) func() error) error {
		info, exists, stErr := statStrictRoot(targetRoot, layout.TargetDir, name, ioH)
		if stErr != nil {
			return stErr
		}
		if !exists {
			return nil
		}
		actualIsDir := info.IsDir()
		if actualIsDir != isDir {
			return domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("unexpected file/dir kind at active %s", name))
		}
		if err := renameAcrossDirsNoReplacePlatform(layout.TargetDir, name, discardAbs, name, isDir, ioH); err != nil {
			return fmt.Errorf("move active %s to discard: %w", name, err)
		}
		return runRestoreHook(opts.Hooks, afterHook)
	}

	if err := moveActiveToDiscard(layout.DBFile, false, func(h *RestoreHooks) func() error { return h.AfterDiscardDB }); err != nil {
		return handleApplyError(err)
	}
	if err := moveActiveToDiscard(layout.WALFile(), false, func(h *RestoreHooks) func() error { return h.AfterDiscardWAL }); err != nil {
		return handleApplyError(err)
	}
	if err := moveActiveToDiscard(layout.SHMFile(), false, func(h *RestoreHooks) func() error { return nil }); err != nil {
		return handleApplyError(err)
	}
	if err := moveActiveToDiscard(layout.JournalFile(), false, func(h *RestoreHooks) func() error { return nil }); err != nil {
		return handleApplyError(err)
	}
	if err := moveActiveToDiscard(layout.ReceiptsDir, true, func(h *RestoreHooks) func() error { return h.AfterDiscardReceipts }); err != nil {
		return handleApplyError(err)
	}
	if err := moveActiveToDiscard(layout.ConfigDir, true, func(h *RestoreHooks) func() error { return h.AfterDiscardConfig }); err != nil {
		return handleApplyError(err)
	}

	// Verify active target paths are genuinely absent before No-Replace install (B-04).
	for _, name := range []string{layout.DBFile, layout.WALFile(), layout.SHMFile(), layout.JournalFile(), layout.ReceiptsDir, layout.ConfigDir} {
		if _, exists, stErr := statStrictRoot(targetRoot, layout.TargetDir, name, ioH); stErr != nil {
			return handleApplyError(stErr)
		} else if exists {
			return handleApplyError(fmt.Errorf("active target %s still exists after discard move", name))
		}
	}

	// Install new/ -> active via true No-Replace!
	newTxAbs := filepath.Join(txAbs, "new")
	if err := renameAcrossDirsNoReplacePlatform(newTxAbs, layout.DBFile, layout.TargetDir, layout.DBFile, false, ioH); err != nil {
		return handleApplyError(fmt.Errorf("install new db: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapDB }); err != nil {
		return handleApplyError(err)
	}
	if hasNewReceipts {
		if err := renameAcrossDirsNoReplacePlatform(newTxAbs, layout.ReceiptsDir, layout.TargetDir, layout.ReceiptsDir, true, ioH); err != nil {
			return handleApplyError(fmt.Errorf("install new receipts: %w", err))
		}
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapReceipts }); err != nil {
		return handleApplyError(err)
	}
	if hasNewConfig {
		if err := renameAcrossDirsNoReplacePlatform(newTxAbs, layout.ConfigDir, layout.TargetDir, layout.ConfigDir, true, ioH); err != nil {
			return handleApplyError(fmt.Errorf("install new config: %w", err))
		}
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapConfig }); err != nil {
		return handleApplyError(err)
	}

	// Post-swap verification: exact hashes + absence of sidecars/extras + Scratch-only SQLite verify (B-05, I-6)!
	if err := verifyActiveCommittedGeneration(ctx, targetRoot, layout, applying.New, txAbs, ioH); err != nil {
		return handleApplyError(fmt.Errorf("post-swap verification failed: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.BeforeCommit }); err != nil {
		return handleApplyError(err)
	}

	// Phase 4: Publish self-contained Write-Once 02-done.json (COMMITTED) + syncDir(txDir) (B-06, B-14, L-09)!
	effectiveInstallID := prevSnap.installID
	if effectiveInstallID == "" || (prevSnap.installMarkerCorrupt && opts.AllowRepairCorruptInstallMarker) {
		newID, idErr := newOpID()
		if idErr != nil {
			return handleApplyError(idErr)
		}
		effectiveInstallID = newID
	}
	done := DoneMarker{
		SchemaVersion:        txMarkerSchemaVersion,
		OpID:                 opID,
		State:                "DONE",
		Outcome:              "COMMITTED",
		PreExistingDBCorrupt: false,
		Layout:               TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		PrevInstallID:        prevSnap.installID,
		InstallID:            effectiveInstallID,
		ExpectActiveDB:       true,
		ActiveEvidence: ActiveGenerationEvidence{
			DBSHA256:            manifest.DatabaseSHA256,
			MinLedgerEventCount: manifest.LedgerEventCount,
			MinInputRevision:    manifest.InputRevision,
			MigrationCount:      manifest.MigrationCount,
			MaxMigrationVersion: manifest.MaxMigrationVersion,
			ExpectReceiptsDir:   hasNewReceipts,
			ReceiptFiles:        filterNonTempFiles(newReceiptFiles),
			ExpectConfigDir:     hasNewConfig,
			ConfigFiles:         nonEmptyMap(newConfigFiles),
			ConfigFileCount:     len(newConfigFiles),
		},
		CompletedAtUTC: time.Now().UTC().Format(time.RFC3339Nano),
	}
	doneBytes, err := json.MarshalIndent(done, "", "  ")
	if err != nil {
		return handleApplyError(err)
	}
	txRoot, err = targetRoot.OpenRoot(txName)
	if err != nil {
		return handleApplyError(err)
	}
	pubErr := publishBytesNoReplace(txRoot, txAbs, doneMarkerFilename, doneBytes, 0o640, ioH)
	_ = txRoot.Close()
	if pubErr != nil {
		if errors.Is(pubErr, ErrPublishedSyncFailed) {
			// B-14 / D-13: 02-done.json was published, syncDir(txDir) failed -> NEVER roll back, NEVER delete 02, NEVER start cleanup!
			slog.Warn("commit durability uncertain after 02-done.json publication; cleanup deferred", "opId", opID)
			return RestoreResult{
				Manifest:       manifest,
				PlanDigest:     plan1.PlanDigest,
				CleanupPending: true,
				CleanupWarning: pubErr.Error(),
			}, fmt.Errorf("%w: %v", ErrPublishedSyncFailed, pubErr)
		}
		return handleApplyError(fmt.Errorf("publish 02-done.json: %w", pubErr))
	}

	// Commit is now durable! Clear any prior quarantine marker & update/repair installation marker (D-03, D-04, B2/L-01).
	// L-01: NEVER swallow errors from quarantine clear or installation marker update/repair!
	// If any fails (e.g. held file), defer TX cleanup so 02-done.json remains durable for retry via recover-restore!
	if qErr := clearQuarantineMarker(targetRoot, layout.TargetDir, ioH); qErr != nil {
		slog.Warn("restore committed cleanly but clearing quarantine marker failed; TX retained for retry", "opId", opID, "error", qErr.Error())
		return RestoreResult{
			Manifest:       manifest,
			PlanDigest:     plan1.PlanDigest,
			CleanupPending: true,
			CleanupWarning: qErr.Error(),
		}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: clear quarantine marker failed (commit durable; retry recover-restore): %w", qErr)
	}
	if prevSnap.installMarkerCorrupt && opts.AllowRepairCorruptInstallMarker {
		if _, mErr := replaceCorruptInstallationMarkerWithID(targetRoot, layout.TargetDir, layout, effectiveInstallID, ioH); mErr != nil {
			slog.Warn("restore committed cleanly but repairing installation marker failed; TX retained for retry", "opId", opID, "error", mErr.Error())
			return RestoreResult{
				Manifest:       manifest,
				PlanDigest:     plan1.PlanDigest,
				CleanupPending: true,
				CleanupWarning: mErr.Error(),
			}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: repair corrupt installation marker failed (commit durable; retry recover-restore): %w", mErr)
		}
	} else if prevSnap.installID == "" {
		if _, mErr := writeInstallationMarkerWithIDNoReplace(targetRoot, layout.TargetDir, layout, effectiveInstallID, ioH); mErr != nil && !errors.Is(mErr, ErrTargetAlreadyExists) {
			slog.Warn("restore committed cleanly but writing installation marker failed; TX retained for retry", "opId", opID, "error", mErr.Error())
			return RestoreResult{
				Manifest:       manifest,
				PlanDigest:     plan1.PlanDigest,
				CleanupPending: true,
				CleanupWarning: mErr.Error(),
			}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: write installation marker failed (commit durable; retry recover-restore): %w", mErr)
		}
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterCommitBeforeCleanup }); err != nil {
		// Commit already durable: NEVER roll back!
		return RestoreResult{Manifest: manifest, PlanDigest: plan1.PlanDigest, CleanupPending: true}, err
	}

	// Phase 5: Reverse-Order Cleanup with 4 POSIX Fsync barriers (N-17: cleanup failure does NOT fail committed restore!).
	cleanupHooks := cleanupBarrierHooks{
		afterSubdirs:  func() error { return runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterCleanupSubdirs }) },
		afterApplying: func() error { return runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterCleanupApplying }) },
		afterDone:     func() error { return runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterCleanupDone }) },
	}
	if clErr := cleanupDoneTXReverseOrder(targetRoot, layout.TargetDir, txName, cleanupHooks, ioH); clErr != nil {
		if errors.Is(clErr, ErrSimulatedCrash) {
			return RestoreResult{Manifest: manifest, PlanDigest: plan1.PlanDigest, CleanupPending: true}, clErr
		}
		slog.Warn("restore committed cleanly but cleanup pending", "opId", opID, "error", clErr.Error())
		return RestoreResult{
			Manifest:       manifest,
			PlanDigest:     plan1.PlanDigest,
			CleanupPending: true,
			CleanupWarning: clErr.Error(),
		}, nil
	}

	return RestoreResult{
		Manifest:       manifest,
		PlanDigest:     plan1.PlanDigest,
		CleanupPending: false,
	}, nil
}

// captureAndCopyPrevGeneration snapshots active generation into immutable prep/prev/ using
// strict probes, multi-file source hash binding (D-11), and Tri-State Scratch SQLite verification (B-08, D-06).
func captureAndCopyPrevGeneration(
	ctx context.Context,
	targetRoot *os.Root,
	absTargetDir string,
	prevRoot *os.Root,
	absPrevDir string,
	prepAbs string,
	layout TargetLayout,
	hooks *RestoreHooks,
	ioH fsIOHooks,
) (PrevGenerationManifest, targetInventorySnapshot, error) {
	// Pre-copy full target inventory under exclusive lock (strict Lstat + pre-hashes, B-04/D-11).
	preSnap, err := captureTargetInventoryReadOnly(targetRoot, absTargetDir, layout, ioH)
	if err != nil {
		return PrevGenerationManifest{}, targetInventorySnapshot{}, err
	}

	pm := PrevGenerationManifest{
		HadDB:          preSnap.hadDB,
		HadWAL:         preSnap.hadWAL,
		HadJournal:     preSnap.hadJournal,
		HadReceiptsDir: preSnap.hadReceiptsDir,
		HadConfigDir:   preSnap.hadConfigDir,
	}

	if preSnap.hadDB {
		h, err := copyFileExclusiveWithHash(targetRoot, absTargetDir, layout.DBFile, prevRoot, absPrevDir, layout.DBFile, 0o640, ioH)
		if err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("copy prev db: %w", err)
		}
		if h != preSnap.dbSHA256 {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "active db changed during prev copy")
		}
		pm.DBSHA256 = h
		if err := runRestoreHook(hooks, func(h *RestoreHooks) func() error { return h.AfterPrepPrevDB }); err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, err
		}
	}
	if preSnap.hadWAL {
		h, err := copyFileExclusiveWithHash(targetRoot, absTargetDir, layout.WALFile(), prevRoot, absPrevDir, layout.WALFile(), 0o640, ioH)
		if err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("copy prev wal: %w", err)
		}
		if h != preSnap.walSHA256 {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "active wal changed during prev copy")
		}
		pm.WALSHA256 = h
		if err := runRestoreHook(hooks, func(h *RestoreHooks) func() error { return h.AfterPrepPrevWAL }); err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, err
		}
	}
	if preSnap.hadJournal {
		h, err := copyFileExclusiveWithHash(targetRoot, absTargetDir, layout.JournalFile(), prevRoot, absPrevDir, layout.JournalFile(), 0o640, ioH)
		if err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("copy prev journal: %w", err)
		}
		if h != preSnap.journalSHA256 {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "active journal changed during prev copy")
		}
		pm.JournalSHA256 = h
	}
	if preSnap.hadReceiptsDir {
		if err := prevRoot.Mkdir(layout.ReceiptsDir, 0o750); err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, err
		}
		recMap := map[string]string{}
		for rel, expH := range preSnap.receiptFiles {
			h, err := copyFileExclusiveWithHash(targetRoot, absTargetDir, layout.ReceiptsDir+"/"+rel, prevRoot, absPrevDir, layout.ReceiptsDir+"/"+rel, 0o640, ioH)
			if err != nil {
				return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("copy prev receipt %s: %w", rel, err)
			}
			if h != expH {
				return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", fmt.Sprintf("active receipt %s changed during prev copy", rel))
			}
			recMap[rel] = h
		}
		pm.ReceiptFiles = nonEmptyMap(recMap)
	}
	if preSnap.hadConfigDir {
		if err := prevRoot.Mkdir(layout.ConfigDir, 0o750); err != nil {
			return PrevGenerationManifest{}, targetInventorySnapshot{}, err
		}
		cfgMap := map[string]string{}
		for rel, expH := range preSnap.configFiles {
			h, err := copyFileExclusiveWithHash(targetRoot, absTargetDir, layout.ConfigDir+"/"+rel, prevRoot, absPrevDir, layout.ConfigDir+"/"+rel, 0o640, ioH)
			if err != nil {
				return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("copy prev config %s: %w", rel, err)
			}
			if h != expH {
				return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", fmt.Sprintf("active config %s changed during prev copy", rel))
			}
			cfgMap[rel] = h
		}
		pm.ConfigFiles = nonEmptyMap(cfgMap)
	}

	// Post-copy multi-file source consistency check across ALL authoritative files (D-11!).
	postSnap, err := captureTargetInventoryReadOnly(targetRoot, absTargetDir, layout, ioH)
	if err != nil {
		return PrevGenerationManifest{}, targetInventorySnapshot{}, err
	}
	if postSnap.hadDB != preSnap.hadDB || postSnap.dbSHA256 != preSnap.dbSHA256 ||
		postSnap.hadWAL != preSnap.hadWAL || postSnap.walSHA256 != preSnap.walSHA256 ||
		postSnap.hadJournal != preSnap.hadJournal || postSnap.journalSHA256 != preSnap.journalSHA256 ||
		!mapsEqualString(postSnap.receiptFiles, preSnap.receiptFiles) ||
		!mapsEqualString(postSnap.configFiles, preSnap.configFiles) {
		return PrevGenerationManifest{}, targetInventorySnapshot{}, domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION",
			"active generation modified concurrently across multi-file prev snapshot")
	}

	// Tri-State Scratch-only SQLite check of prev/ (B-08, D-06).
	if pm.HadDB {
		sqPrev := verifySQLiteOnScratch(ctx, prevRoot, absPrevDir, layout.DBFile, prepAbs, true, ioH)
		switch sqPrev.Health {
		case SQLiteHealthHealthy:
			pm.SQLiteHealth = SQLiteHealthHealthy
			pm.LedgerEventCount = sqPrev.Inspection.ledgerEventCount
			pm.InputRevision = sqPrev.Inspection.inputRevision
			pm.MigrationCount = sqPrev.Inspection.migrationCount
			pm.MaxMigrationVersion = sqPrev.Inspection.maxMigrationVersion
		case SQLiteHealthCorrupt, SQLiteHealthUninitializedBootstrap:
			// Pre-existing corrupt or empty uninitialized DB is explicitly allowed to be overwritten by a healthy backup (B-08)!
			pm.SQLiteHealth = SQLiteHealthCorrupt
		case SQLiteHealthIncomplete:
			// NEVER misclassify I/O / ENOSPC / permission error as CORRUPT! Abort cleanly in PREP!
			return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("VERIFICATION_INCOMPLETE verifying prev db: %w", sqPrev.Err)
		case SQLiteHealthSchemaTooNew:
			return PrevGenerationManifest{}, targetInventorySnapshot{}, sqPrev.Err
		}
	}

	// Recursive fsync of prev/ tree (N-19).
	if err := syncDirTree(prevRoot, absPrevDir, ".", ioH); err != nil {
		return PrevGenerationManifest{}, targetInventorySnapshot{}, fmt.Errorf("sync prev tree: %w", err)
	}
	return pm, preSnap, nil
}

func verifyActiveCommittedGeneration(ctx context.Context, targetRoot *os.Root, layout TargetLayout, exp NewGenerationManifest, scratchParent string, ioH fsIOHooks) error {
	// Ensure no leftover sidecars exist on a freshly committed standalone VACUUM INTO DB.
	for _, sc := range []string{layout.WALFile(), layout.SHMFile(), layout.JournalFile()} {
		if _, exists, err := statStrictRoot(targetRoot, layout.TargetDir, sc, ioH); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("unexpected leftover SQLite sidecar %s after commit swap", sc)
		}
	}
	gotDBHash, err := hashRegularFileFromRootSafe(targetRoot, layout.TargetDir, layout.DBFile, ioH)
	if err != nil {
		return fmt.Errorf("hash active db: %w", err)
	}
	if gotDBHash != exp.DBSHA256 {
		return fmt.Errorf("active db checksum mismatch")
	}
	// Exact receipt & config directory inventory match (zero extra files!).
	hadRec, gotRec, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH)
	if err != nil {
		return fmt.Errorf("verify active receipts: %w", err)
	}
	if hadRec != exp.HasReceiptsDir || !mapsEqualString(gotRec, exp.ReceiptFiles) {
		return fmt.Errorf("active receipts inventory disagrees with committed manifest")
	}
	hadCfg, gotCfg, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ConfigDir, ioH)
	if err != nil {
		return fmt.Errorf("verify active config: %w", err)
	}
	if hadCfg != exp.HasConfigDir || !mapsEqualString(gotCfg, exp.ConfigFiles) {
		return fmt.Errorf("active config inventory disagrees with committed manifest")
	}
	// Scratch-only SQLite check (NEVER opens active DB in-place, B-05!).
	sq := verifySQLiteOnScratch(ctx, targetRoot, layout.TargetDir, layout.DBFile, scratchParent, false, ioH)
	if sq.Health != SQLiteHealthHealthy {
		return fmt.Errorf("post-swap SQLite scratch verification failed (%s): %v", sq.Health, sq.Err)
	}
	if sq.Inspection.ledgerEventCount != exp.LedgerEventCount ||
		sq.Inspection.inputRevision != exp.InputRevision ||
		sq.Inspection.migrationCount != exp.MigrationCount ||
		sq.Inspection.maxMigrationVersion != exp.MaxMigrationVersion {
		return fmt.Errorf("post-swap SQLite metadata disagrees with manifest")
	}
	return nil
}

// ============================================================================
// Direct Repeatable Rollback (no rb-*), DONE Evidence, Cleanup Barriers & Startup Guard
// ============================================================================

type targetRestoreInventory struct {
	prepDirs        []string
	txDirs          []string
	legacyJournals  []string
	legacyPrevDirs  []string
	legacyStageDirs []string
}

func scanTargetRestoreArtifacts(root *os.Root, absDir string) (targetRestoreInventory, error) {
	var inv targetRestoreInventory
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return inv, fmt.Errorf("read target dir: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, ".restore-") {
			continue
		}
		info, exists, stErr := statStrictRoot(root, absDir, name, fsIOHooks{})
		if stErr != nil {
			return inv, stErr
		}
		if !exists {
			continue
		}
		switch {
		case strings.HasPrefix(name, prepPrefix):
			if !info.IsDir() {
				return inv, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("expected directory for %s", name))
			}
			inv.prepDirs = append(inv.prepDirs, name)
		case strings.HasPrefix(name, txPrefix):
			if !info.IsDir() {
				return inv, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("expected directory for %s", name))
			}
			inv.txDirs = append(inv.txDirs, name)
		case strings.HasPrefix(name, legacyPrevPrefix):
			inv.legacyPrevDirs = append(inv.legacyPrevDirs, name)
		case strings.HasPrefix(name, legacyStagePrefix):
			if !info.IsDir() {
				return inv, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("expected directory for %s", name))
			}
			inv.legacyStageDirs = append(inv.legacyStageDirs, name)
		case lower == ".restore-journal.json" || lower == ".restore-journal.json.tmp" || lower == ".restore-journal.done.json":
			inv.legacyJournals = append(inv.legacyJournals, name)
		default:
			// Unknown .restore-* artifact -> fail-closed via legacyJournals/unknown bucket!
			inv.legacyJournals = append(inv.legacyJournals, name)
		}
	}
	sort.Strings(inv.prepDirs)
	sort.Strings(inv.txDirs)
	sort.Strings(inv.legacyJournals)
	sort.Strings(inv.legacyPrevDirs)
	sort.Strings(inv.legacyStageDirs)
	return inv, nil
}

func isDirEmptyRoot(root *os.Root, relDir string) (bool, error) {
	f, err := root.Open(relDir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		return false, err
	}
	return len(names) == 0, nil
}

// RecoveryOptions carries the full validated layout, protected backup root, scratch, and hooks
// for recovery. BackupDir empty selects the default <target>/backups root.
type RecoveryOptions struct {
	Layout     TargetLayout
	BackupDir  string
	ScratchDir string
	Hooks      *RecoveryHooks
}

// RecoverInterruptedRestore recovers an interrupted restore on targetDir using DefaultTargetLayout.
func RecoverInterruptedRestore(ctx context.Context, targetDir string) (string, error) {
	layout, err := DefaultTargetLayout(targetDir)
	if err != nil {
		return "", err
	}
	res, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil)
	return res.Action, err
}

// RecoverInterruptedRestoreWithHooks runs recovery with default layout and test hooks.
func RecoverInterruptedRestoreWithHooks(ctx context.Context, targetDir string, hooks *RecoveryHooks) (string, error) {
	layout, err := DefaultTargetLayout(targetDir)
	if err != nil {
		return "", err
	}
	res, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", hooks)
	return res.Action, err
}

// RecoverInterruptedRestoreWithLayout acquires the OS lock and recovers any interrupted restore for layout.
func RecoverInterruptedRestoreWithLayout(ctx context.Context, layout TargetLayout, scratchDir string, hooks *RecoveryHooks) (RecoveryResult, error) {
	return RecoverInterruptedRestoreWithOptions(ctx, RecoveryOptions{Layout: layout, ScratchDir: scratchDir, Hooks: hooks})
}

// RecoverInterruptedRestoreWithOptions validates layout, backup root, and scratch paths completely
// BEFORE locking or any cleanup, then recovers interrupted restores. M-05/M-06.
func RecoverInterruptedRestoreWithOptions(ctx context.Context, opts RecoveryOptions) (RecoveryResult, error) {
	// F4 / L-21a: Validate layout names and full TargetDir ancestor chain BEFORE any stat, lock, or cleanup!
	layout, err := validateAndCanonicalizeLayout(opts.Layout)
	if err != nil {
		return RecoveryResult{}, err
	}
	canonBackup, _, err := ValidateBackupDirForLayout(layout, opts.BackupDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	if err := validateRecoveryScratch(opts.ScratchDir, layout); err != nil {
		return RecoveryResult{}, err
	}
	if _, err := os.Stat(layout.TargetDir); errors.Is(err, os.ErrNotExist) {
		return RecoveryResult{Action: "NONE"}, nil
	} else if err != nil {
		return RecoveryResult{}, fmt.Errorf("stat target dir: %w", err)
	}
	lock, err := AcquireDataDirLockExisting(layout.TargetDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	defer func() { _ = lock.Release() }()
	layout.TargetDir = lock.CanonicalDir()
	return RecoverInterruptedRestoreLockedWithOptions(ctx, lock, RecoveryOptions{
		Layout:     layout,
		BackupDir:  canonBackup,
		ScratchDir: opts.ScratchDir,
		Hooks:      opts.Hooks,
	})
}

func validateRecoveryScratch(scratchDir string, layout TargetLayout) error {
	if strings.TrimSpace(scratchDir) != "" {
		if _, err := ValidateScratchDir(scratchDir, layout.ReceiptsPath(), layout.ConfigPath()); err != nil {
			return err
		}
	}
	if envScratch := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR")); envScratch != "" {
		if _, err := ValidateScratchDir(envScratch, layout.ReceiptsPath(), layout.ConfigPath()); err != nil {
			return err
		}
	}
	return nil
}

// RecoverInterruptedRestoreLocked performs recovery using DefaultTargetLayout when caller holds lock.
func RecoverInterruptedRestoreLocked(ctx context.Context, targetDir string) (string, error) {
	layout, err := DefaultTargetLayout(targetDir)
	if err != nil {
		return "", err
	}
	layout, err = validateAndCanonicalizeLayout(layout)
	if err != nil {
		return "", err
	}
	canonBackup, protectTop, err := ValidateBackupDirForLayout(layout, "")
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(layout.TargetDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	res, err := recoverRestoreLockedRoot(ctx, root, layout, protectTop, canonBackup, "", nil)
	return res.Action, err
}

// RecoverInterruptedRestoreLockedWithLayout performs recovery under caller's DataDirLock with explicit TargetLayout.
func RecoverInterruptedRestoreLockedWithLayout(ctx context.Context, lock *DataDirLock, layout TargetLayout, scratchDir string, hooks *RecoveryHooks) (RecoveryResult, error) {
	return RecoverInterruptedRestoreLockedWithOptions(ctx, lock, RecoveryOptions{Layout: layout, ScratchDir: scratchDir, Hooks: hooks})
}

// RecoverInterruptedRestoreLockedWithOptions performs recovery under caller's DataDirLock after
// validating all layout, backup root, and scratch paths (M-05/M-06).
func RecoverInterruptedRestoreLockedWithOptions(ctx context.Context, lock *DataDirLock, opts RecoveryOptions) (RecoveryResult, error) {
	if lock == nil || lock.Root() == nil {
		return RecoveryResult{}, fmt.Errorf("valid DataDirLock required")
	}
	// F4 / L-21a: Direct WithLayout API calls MUST NEVER bypass TargetLayout name or path validation!
	layout := opts.Layout
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return RecoveryResult{}, err
	}
	if strings.TrimSpace(layout.TargetDir) != "" {
		canonDir, err := canonicalizeExistingOrParentDir(layout.TargetDir)
		if err != nil {
			return RecoveryResult{}, err
		}
		if !sameCanonicalDirPath(canonDir, lock.CanonicalDir()) {
			return RecoveryResult{}, domain.ValidationError("INVALID_TARGET_DIR", "layout.TargetDir disagrees with held DataDirLock directory")
		}
	}
	layout.TargetDir = lock.CanonicalDir()
	canonBackup, protectTop, err := ValidateBackupDirForLayout(layout, opts.BackupDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	if err := validateRecoveryScratch(opts.ScratchDir, layout); err != nil {
		return RecoveryResult{}, err
	}
	return recoverRestoreLockedRoot(ctx, lock.Root(), layout, protectTop, canonBackup, opts.ScratchDir, opts.Hooks)
}

func recoverRestoreLockedRoot(ctx context.Context, targetRoot *os.Root, layout TargetLayout, protectedBackupTopSeg, protectedBackupDir, scratchDir string, hooks *RecoveryHooks) (RecoveryResult, error) {
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return RecoveryResult{}, err
	}
	ioH := ioHooksFromRecovery(hooks)
	inv, err := scanTargetRestoreArtifacts(targetRoot, layout.TargetDir)
	if err != nil {
		return RecoveryResult{}, err
	}

	// S7: Coexistence of legacy artifacts & v3 TX or any non-L0 legacy artifact -> FAIL-CLOSED (D-09, 0 mutations)!
	if len(inv.legacyJournals) > 0 || len(inv.legacyPrevDirs) > 0 {
		return RecoveryResult{}, domain.ConflictError("LEGACY_RESTORE_ARTIFACTS_DETECTED",
			"legacy restore journal or .restore-prev-* artifacts detected (fail-closed, 0 files modified); run 'openportfolio recover-restore --legacy' for diagnosis and manual recovery instructions")
	}

	// M-06: Validate ALL cleanup candidates (stale scratch, prep, legacy stage) against the central
	// ownership/bundle-preservation guard BEFORE deleting ANY artifact. Ambiguous or bundle-containing
	// artifacts fail closed with zero mutations.
	cleanupG := cleanupGuard{
		layout:           layout,
		protectedTopSegs: []string{protectedBackupTopSeg},
		protectedPaths:   []string{protectedBackupDir},
		io:               ioH,
	}
	scratchNames, err := listStaleTargetScratchDirs(layout.TargetDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	if err := cleanupG.validateAll(targetRoot, layout.TargetDir, cleanupVerifyScratch, scratchNames); err != nil {
		return RecoveryResult{}, err
	}
	if err := cleanupG.validateAll(targetRoot, layout.TargetDir, cleanupPrep, inv.prepDirs); err != nil {
		return RecoveryResult{}, err
	}
	if err := cleanupG.validateAll(targetRoot, layout.TargetDir, cleanupLegacyStage, inv.legacyStageDirs); err != nil {
		return RecoveryResult{}, err
	}

	// L-19: Reclaim validated stale non-authoritative target .verify-scratch-* directories BEFORE
	// recovery/DONE verification so repeated recovery crashes remain bounded O(1) in disk usage.
	for _, name := range scratchNames {
		_ = targetRoot.RemoveAll(name)
	}

	// Clean validated non-authoritative .restore-prep-* and safe L0 .restore-stage-* dirs.
	cleanedStage := false
	var stageCleanupWarn string
	for _, prep := range inv.prepDirs {
		if err := targetRoot.RemoveAll(prep); err != nil {
			stageCleanupWarn = fmt.Sprintf("cleanup prep %s: %v", prep, err)
		} else {
			cleanedStage = true
		}
	}
	for _, st := range inv.legacyStageDirs {
		if err := targetRoot.RemoveAll(st); err != nil {
			stageCleanupWarn = fmt.Sprintf("cleanup legacy stage %s: %v", st, err)
		} else {
			cleanedStage = true
		}
	}
	if cleanedStage {
		_ = syncDirPlatform(layout.TargetDir, ioH)
	}

	if len(inv.txDirs) > 1 {
		return RecoveryResult{}, domain.ConflictError("MULTIPLE_RESTORE_TRANSACTIONS",
			fmt.Sprintf("found %d .restore-tx-* directories (fail-closed, 0 files deleted)", len(inv.txDirs)))
	}
	if len(inv.txDirs) == 0 {
		if cleanedStage {
			return RecoveryResult{Action: "CLEANED_STAGE", CleanupPending: stageCleanupWarn != "", CleanupWarning: stageCleanupWarn}, nil
		}
		if stageCleanupWarn != "" {
			return RecoveryResult{Action: "NONE", CleanupPending: true, CleanupWarning: stageCleanupWarn}, nil
		}
		return RecoveryResult{Action: "NONE"}, nil
	}

	return recoverSingleTXLocked(ctx, targetRoot, layout, inv.txDirs[0], scratchDir, hooks, ioH)
}

func recoverSingleTXLocked(ctx context.Context, targetRoot *os.Root, layout TargetLayout, txName, scratchDir string, hooks *RecoveryHooks, ioH fsIOHooks) (RecoveryResult, error) {
	opID := strings.TrimPrefix(txName, txPrefix)
	if err := ValidateOpID(opID); err != nil {
		return RecoveryResult{}, domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("invalid tx directory name %q", txName))
	}
	txAbs := filepath.Join(layout.TargetDir, txName)

	// Inspect entries inside txDir against strict whitelist (P11, B-15).
	entries, err := os.ReadDir(txAbs)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("read tx dir: %w", err)
	}
	if len(entries) == 0 {
		// P10: Empty TX dir (crash after removing 02-done.json, before removing txDir).
		if err := targetRoot.Remove(txName); err != nil {
			return RecoveryResult{Action: "CLEANED_EMPTY_TX", CleanupPending: true, CleanupWarning: err.Error()}, nil
		}
		_ = syncDirPlatform(layout.TargetDir, ioH)
		return RecoveryResult{Action: "CLEANED_EMPTY_TX"}, nil
	}

	var hasApplying, hasDone bool
	var hasBarrier1Residues bool
	for _, e := range entries {
		name := e.Name()
		if !isAllowedTXEntry(name) {
			return RecoveryResult{}, domain.ValidationError("UNEXPECTED_TX_ARTIFACT",
				fmt.Sprintf("unknown artifact %q inside %s (fail-closed, 0 files deleted)", name, txName))
		}
		switch name {
		case applyingMarkerFilename:
			hasApplying = true
		case doneMarkerFilename:
			hasDone = true
		default:
			hasBarrier1Residues = true
		}
	}

	// B-01 / P15: ANY non-empty TX directory lacking BOTH 01-applying.json AND 02-done.json is unconditional FAIL-CLOSED!
	if !hasApplying && !hasDone {
		return RecoveryResult{}, domain.ValidationError("MISSING_TX_MARKERS",
			fmt.Sprintf("non-empty %s lacks both 01-applying.json and 02-done.json (fail-closed, 0 files deleted)", txName))
	}

	txRoot, err := targetRoot.OpenRoot(txName)
	if err != nil {
		return RecoveryResult{}, fmt.Errorf("open tx root: %w", err)
	}

	var applying ApplyingMarker
	if hasApplying {
		raw01, rErr := readRegularFileFromRootSafe(txRoot, txAbs, applyingMarkerFilename, maxMarkerJSONBytes)
		if rErr != nil {
			_ = txRoot.Close()
			return RecoveryResult{}, fmt.Errorf("read 01-applying.json (fail-closed): %w", rErr)
		}
		if uErr := decodeStrictJSON(raw01, &applying); uErr != nil {
			_ = txRoot.Close()
			return RecoveryResult{}, domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("corrupt 01-applying.json (fail-closed): %v", uErr))
		}
		if vErr := validateApplyingMarker(applying, opID, layout); vErr != nil {
			_ = txRoot.Close()
			return RecoveryResult{}, vErr
		}
	}

	// Case 1: 02-done.json exists (DONE: COMMITTED or ROLLED_BACK).
	// CRITICAL: If 02-done.json exists and is corrupt -> FAIL-CLOSED, NEVER roll back!
	if hasDone {
		raw02, rErr := readRegularFileFromRootSafe(txRoot, txAbs, doneMarkerFilename, maxMarkerJSONBytes)
		_ = txRoot.Close()
		if rErr != nil {
			return RecoveryResult{}, fmt.Errorf("read 02-done.json (fail-closed, no rollback): %w", rErr)
		}
		var done DoneMarker
		if uErr := decodeStrictJSON(raw02, &done); uErr != nil {
			return RecoveryResult{}, domain.ValidationError("CORRUPT_DONE_MARKER", fmt.Sprintf("corrupt 02-done.json (fail-closed, no rollback): %v", uErr))
		}
		if vErr := validateDoneMarker(done, opID, layout); vErr != nil {
			return RecoveryResult{}, vErr
		}
		if hasApplying {
			if cErr := crossCheckApplyingAndDone(applying, done); cErr != nil {
				return RecoveryResult{}, cErr
			}
		} else if hasBarrier1Residues {
			// P9 / D-02: 01 is gone while Barrier-1 residues (prev/new/discard/verify/*.tmp) still exist -> Fail-Closed!
			return RecoveryResult{}, domain.ValidationError("INCONSISTENT_TX_CLEANUP_STATE",
				"01-applying.json missing while payload/scratch residues still exist alongside 02-done.json (fail-closed)")
		}

		// Verify self-contained DONE evidence against active generation (D-02, B-06, live-write safe!).
		if evErr := verifyDoneActiveEvidence(ctx, targetRoot, layout, done, txAbs, scratchDir, ioH); evErr != nil {
			return RecoveryResult{}, evErr
		}

		// Ensure durable quarantine marker exists BEFORE deleting TX if preExistingDbCorrupt==true (D-03)!
		if done.PreExistingDBCorrupt {
			if qErr := ensureQuarantineMarker(targetRoot, layout.TargetDir, layout,
				done.ActiveEvidence.DBSHA256, done.ActiveEvidence.WALSHA256, done.ActiveEvidence.JournalSHA256,
				"PRE_EXISTING_DB_CORRUPT", ioH); qErr != nil {
				return RecoveryResult{}, fmt.Errorf("persist quarantine marker: %w", qErr)
			}
		} else if done.Outcome == "COMMITTED" {
			// B2 / L-01: Retry clearing any prior quarantine marker AND finalizing missing/corrupt installation marker
			// AFTER verified COMMITTED DONE evidence and BEFORE removing 02-done.json!
			if qErr := clearQuarantineMarker(targetRoot, layout.TargetDir, ioH); qErr != nil {
				return RecoveryResult{
					Action:         doneActionName(done),
					CleanupPending: true,
					CleanupWarning: qErr.Error(),
				}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: clear quarantine marker failed: %w", qErr)
			}
			im := inspectInstallationMarker(targetRoot, layout.TargetDir, layout, ioH)
			if im.LayoutMismatch {
				return RecoveryResult{}, im.Err
			}
			if im.IOErr {
				return RecoveryResult{
					Action:         doneActionName(done),
					CleanupPending: true,
					CleanupWarning: im.Err.Error(),
				}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: inspect installation marker failed: %w", im.Err)
			}
			if im.Corrupt {
				if _, mErr := replaceCorruptInstallationMarkerWithID(targetRoot, layout.TargetDir, layout, done.InstallID, ioH); mErr != nil {
					return RecoveryResult{
						Action:         doneActionName(done),
						CleanupPending: true,
						CleanupWarning: mErr.Error(),
					}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: repair corrupt installation marker failed: %w", mErr)
				}
			} else if !im.Exists {
				if _, mErr := writeInstallationMarkerWithIDNoReplace(targetRoot, layout.TargetDir, layout, done.InstallID, ioH); mErr != nil && !errors.Is(mErr, ErrTargetAlreadyExists) {
					return RecoveryResult{
						Action:         doneActionName(done),
						CleanupPending: true,
						CleanupWarning: mErr.Error(),
					}, fmt.Errorf("POST_COMMIT_FINALIZATION_PENDING: write installation marker failed: %w", mErr)
				}
			}
		}

		// Confirm 02 durability (re-sync txDir in case prior process crashed right after 02 rename, D-13).
		if err := syncDirPlatform(txAbs, ioH); err != nil {
			return RecoveryResult{
				Action:         doneActionName(done),
				CleanupPending: true,
				CleanupWarning: fmt.Sprintf("syncDir txDir before cleanup: %v", err),
				Quarantined:    done.PreExistingDBCorrupt,
			}, nil
		}

		if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.BeforeCleanup }); err != nil {
			return RecoveryResult{}, err
		}

		clHooks := cleanupBarrierHooks{
			afterSubdirs:  func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupSubdirs }) },
			afterApplying: func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupApplying }) },
			afterDone:     func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupDone }) },
		}
		if clErr := cleanupDoneTXReverseOrder(targetRoot, layout.TargetDir, txName, clHooks, ioH); clErr != nil {
			if errors.Is(clErr, ErrSimulatedCrash) {
				return RecoveryResult{}, clErr
			}
			slog.Warn("done restore transaction cleanup pending", "opId", opID, "outcome", done.Outcome, "error", clErr.Error())
			return RecoveryResult{
				Action:         doneActionName(done),
				CleanupPending: true,
				CleanupWarning: clErr.Error(),
				Quarantined:    done.PreExistingDBCorrupt,
			}, nil
		}
		return RecoveryResult{
			Action:         doneActionName(done),
			CleanupPending: false,
			Quarantined:    done.PreExistingDBCorrupt,
		}, nil
	}

	_ = txRoot.Close()

	// Case 2: Only 01-applying.json exists (APPLYING) -> Direct repeatable rollback from immutable prev/!
	return executeDirectRollbackLocked(ctx, targetRoot, layout, txName, applying, hooks, ioH)
}

func doneActionName(d DoneMarker) string {
	if d.Outcome == "COMMITTED" {
		return "FINALIZED_COMMIT"
	}
	if d.PreExistingDBCorrupt {
		return "ROLLED_BACK_PREEXISTING_CORRUPT"
	}
	return "ROLLED_BACK"
}

// executeDirectRollbackLocked implements the stateless, O(1)-space direct rollback from immutable prev/ (no rb-*, D-05!).
func executeDirectRollbackLocked(
	ctx context.Context,
	targetRoot *os.Root,
	layout TargetLayout,
	txName string,
	applying ApplyingMarker,
	hooks *RecoveryHooks,
	ioH fsIOHooks,
) (RecoveryResult, error) {
	txAbs := filepath.Join(layout.TargetDir, txName)
	txRoot, err := targetRoot.OpenRoot(txName)
	if err != nil {
		return RecoveryResult{}, err
	}

	// Step 1: Pre-validate immutable prev/ completely BEFORE mutating a single active path (N-16, I-3)!
	prevRoot, err := txRoot.OpenRoot("prev")
	if err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("open prev/: %v", err))
	}
	prevAbs := filepath.Join(txAbs, "prev")
	prevBytes, prevSQLiteBytes, err := validatePrevDirectoryComplete(ctx, prevRoot, prevAbs, txAbs, layout, applying.Prev, ioH)
	_ = prevRoot.Close()
	if err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}
	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterPrevValidated }); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}

	// Step 2 (D-05): Clean up any old non-authoritative residues (discard-*, verify-*, *.tmp) inside txDir
	// BEFORE moving/copying so repeated rollback crashes NEVER accumulate unbounded disk space!
	// prev/ and 01-applying.json are NEVER touched!
	if err := cleanNonAuthoritativeTXResidues(txRoot, txAbs, ioH); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, fmt.Errorf("clean prior rollback residues: %w", err)
	}
	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterResidueCleanup }); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}

	// Step 3 (B3 / L-04 / D-05): Free-space check against S_prev + S_scratch + 8 MiB BEFORE moving/copying active files!
	minMargin := uint64(8 << 20)
	if err := checkFreeSpaceWithHooks(layout.TargetDir, prevBytes+prevSQLiteBytes+minMargin, ioH); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, domain.PreconditionError("ROLLBACK_INSUFFICIENT_SPACE",
			fmt.Sprintf("insufficient disk space for rollback (prev/ preserved intact; free space and retry recover-restore): %v", err))
	}

	// Step 4: Move any currently active artifacts into a single fresh discard-<nonce>/ directory.
	nonce, err := newNonce()
	if err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}
	discardName := "discard-" + nonce
	discardAbs := filepath.Join(txAbs, discardName)
	if err := txRoot.Mkdir(discardName, 0o700); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}
	_ = txRoot.Close()
	if err := syncDirPlatform(txAbs, ioH); err != nil {
		return RecoveryResult{}, err
	}

	for _, item := range []struct {
		name  string
		isDir bool
	}{
		{layout.DBFile, false},
		{layout.WALFile(), false},
		{layout.SHMFile(), false},
		{layout.JournalFile(), false},
		{layout.ReceiptsDir, true},
		{layout.ConfigDir, true},
	} {
		info, exists, stErr := statStrictRoot(targetRoot, layout.TargetDir, item.name, ioH)
		if stErr != nil {
			return RecoveryResult{}, stErr
		}
		if !exists {
			continue
		}
		if err := renameAcrossDirsNoReplacePlatform(layout.TargetDir, item.name, discardAbs, item.name, info.IsDir(), ioH); err != nil {
			return RecoveryResult{}, fmt.Errorf("discard active %s during rollback: %w", item.name, err)
		}
	}
	// Verify all active target paths are absent before direct No-Replace copy from prev/.
	for _, name := range []string{layout.DBFile, layout.WALFile(), layout.SHMFile(), layout.JournalFile(), layout.ReceiptsDir, layout.ConfigDir} {
		if _, exists, stErr := statStrictRoot(targetRoot, layout.TargetDir, name, ioH); stErr != nil {
			return RecoveryResult{}, stErr
		} else if exists {
			return RecoveryResult{}, fmt.Errorf("active %s still present after discard", name)
		}
	}
	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterDiscardActive }); err != nil {
		return RecoveryResult{}, err
	}

	// Step 5: Direct copy from immutable prev/ -> active target paths (NO rb-* intermediate directory!).
	txRoot, err = targetRoot.OpenRoot(txName)
	if err != nil {
		return RecoveryResult{}, err
	}
	prevRoot, err = txRoot.OpenRoot("prev")
	if err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}

	copyRollbackFile := func(rel, expectedSHA string, afterHook func(*RecoveryHooks) func() error) error {
		got, err := copyFileExclusiveWithHash(prevRoot, prevAbs, rel, targetRoot, layout.TargetDir, rel, 0o640, ioH)
		if err != nil {
			if isOutOfSpaceError(err) {
				return domain.PreconditionError("ROLLBACK_INSUFFICIENT_SPACE", fmt.Sprintf("rollback copy %s ran out of disk space: %v", rel, err))
			}
			return fmt.Errorf("rollback copy %s: %w", rel, err)
		}
		if got != expectedSHA {
			return domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("rollback checksum mismatch for %s", rel))
		}
		if err := syncDirPlatform(layout.TargetDir, ioH); err != nil {
			if isOutOfSpaceError(err) {
				return domain.PreconditionError("ROLLBACK_INSUFFICIENT_SPACE", fmt.Sprintf("rollback syncDir ran out of disk space: %v", err))
			}
			return err
		}
		return runRecoveryHook(hooks, afterHook)
	}

	if applying.Prev.HadDB {
		if err := copyRollbackFile(layout.DBFile, applying.Prev.DBSHA256, func(h *RecoveryHooks) func() error { return h.AfterRestoreDB }); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
	}
	if applying.Prev.HadWAL {
		if err := copyRollbackFile(layout.WALFile(), applying.Prev.WALSHA256, func(h *RecoveryHooks) func() error { return h.AfterRestoreWAL }); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
	}
	if applying.Prev.HadJournal {
		if err := copyRollbackFile(layout.JournalFile(), applying.Prev.JournalSHA256, func(h *RecoveryHooks) func() error { return nil }); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
	}
	if applying.Prev.HadReceiptsDir {
		if err := targetRoot.Mkdir(layout.ReceiptsDir, 0o750); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, fmt.Errorf("recreate active receipts dir: %w", err)
		}
		for rel, expSHA := range applying.Prev.ReceiptFiles {
			got, err := copyFileExclusiveWithHash(prevRoot, prevAbs, layout.ReceiptsDir+"/"+rel, targetRoot, layout.TargetDir, layout.ReceiptsDir+"/"+rel, 0o640, ioH)
			if err != nil {
				_ = prevRoot.Close()
				_ = txRoot.Close()
				return RecoveryResult{}, fmt.Errorf("rollback copy receipt %s: %w", rel, err)
			}
			if got != expSHA {
				_ = prevRoot.Close()
				_ = txRoot.Close()
				return RecoveryResult{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("rollback receipt checksum mismatch for %s", rel))
			}
		}
		if err := syncDirTree(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
		if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterRestoreReceipts }); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
	}
	if applying.Prev.HadConfigDir {
		if err := targetRoot.Mkdir(layout.ConfigDir, 0o750); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, fmt.Errorf("recreate active config dir: %w", err)
		}
		for rel, expSHA := range applying.Prev.ConfigFiles {
			got, err := copyFileExclusiveWithHash(prevRoot, prevAbs, layout.ConfigDir+"/"+rel, targetRoot, layout.TargetDir, layout.ConfigDir+"/"+rel, 0o640, ioH)
			if err != nil {
				_ = prevRoot.Close()
				_ = txRoot.Close()
				return RecoveryResult{}, fmt.Errorf("rollback copy config %s: %w", rel, err)
			}
			if got != expSHA {
				_ = prevRoot.Close()
				_ = txRoot.Close()
				return RecoveryResult{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("rollback config checksum mismatch for %s", rel))
			}
		}
		if err := syncDirTree(targetRoot, layout.TargetDir, layout.ConfigDir, ioH); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
		if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterRestoreConfig }); err != nil {
			_ = prevRoot.Close()
			_ = txRoot.Close()
			return RecoveryResult{}, err
		}
	}
	_ = prevRoot.Close()

	if err := syncDirPlatform(layout.TargetDir, ioH); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}

	// Step 6: Non-destructive post-rollback verification (exact hashes + Scratch-only SQLite; active WAL untouched!).
	if err := verifyActiveRolledBackGeneration(ctx, targetRoot, layout, applying.Prev, txAbs, ioH); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, fmt.Errorf("post-rollback verification failed: %w", err)
	}
	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterPostVerify }); err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}

	// Step 7: If prev was pre-existing CORRUPT, persist durable quarantine marker BEFORE publishing 02-done.json (D-03)!
	preCorrupt := applying.Prev.HadDB && applying.Prev.SQLiteHealth == SQLiteHealthCorrupt
	if preCorrupt {
		if err := ensureQuarantineMarker(targetRoot, layout.TargetDir, layout,
			applying.Prev.DBSHA256, applying.Prev.WALSHA256, applying.Prev.JournalSHA256,
			"PRE_EXISTING_DB_CORRUPT", ioH); err != nil {
			_ = txRoot.Close()
			return RecoveryResult{}, fmt.Errorf("write quarantine marker before rollback done: %w", err)
		}
	}

	// Step 8: Write-Once self-contained 02-done.json (ROLLED_BACK) per No-Replace!
	done := DoneMarker{
		SchemaVersion:        txMarkerSchemaVersion,
		OpID:                 applying.OpID,
		State:                "DONE",
		Outcome:              "ROLLED_BACK",
		PreExistingDBCorrupt: preCorrupt,
		Layout:               TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		PrevInstallID:        applying.PrevInstallID,
		InstallID:            applying.PrevInstallID,
		ExpectActiveDB:       applying.Prev.HadDB,
		ActiveEvidence: ActiveGenerationEvidence{
			DBSHA256:            applying.Prev.DBSHA256,
			WALSHA256:           applying.Prev.WALSHA256,
			JournalSHA256:       applying.Prev.JournalSHA256,
			MinLedgerEventCount: applying.Prev.LedgerEventCount,
			MinInputRevision:    applying.Prev.InputRevision,
			MigrationCount:      applying.Prev.MigrationCount,
			MaxMigrationVersion: applying.Prev.MaxMigrationVersion,
			ExpectReceiptsDir:   applying.Prev.HadReceiptsDir,
			ReceiptFiles:        filterNonTempFiles(applying.Prev.ReceiptFiles),
			ExpectConfigDir:     applying.Prev.HadConfigDir,
			ConfigFiles:         nonEmptyMap(applying.Prev.ConfigFiles),
			ConfigFileCount:     len(applying.Prev.ConfigFiles),
		},
		CompletedAtUTC: time.Now().UTC().Format(time.RFC3339Nano),
	}
	doneBytes, err := json.MarshalIndent(done, "", "  ")
	if err != nil {
		_ = txRoot.Close()
		return RecoveryResult{}, err
	}
	pubErr := publishBytesNoReplace(txRoot, txAbs, doneMarkerFilename, doneBytes, 0o640, ioH)
	_ = txRoot.Close()
	if pubErr != nil {
		if errors.Is(pubErr, ErrPublishedSyncFailed) {
			return RecoveryResult{
				Action:         doneActionName(done),
				CleanupPending: true,
				CleanupWarning: pubErr.Error(),
				Quarantined:    preCorrupt,
			}, nil
		}
		return RecoveryResult{}, fmt.Errorf("publish rollback 02-done.json: %w", pubErr)
	}

	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.BeforeCleanup }); err != nil {
		return RecoveryResult{}, err
	}

	// Step 9: Reverse-Order Cleanup with 4 POSIX Fsync barriers.
	clHooks := cleanupBarrierHooks{
		afterSubdirs:  func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupSubdirs }) },
		afterApplying: func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupApplying }) },
		afterDone:     func() error { return runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.AfterCleanupDone }) },
	}
	if clErr := cleanupDoneTXReverseOrder(targetRoot, layout.TargetDir, txName, clHooks, ioH); clErr != nil {
		if errors.Is(clErr, ErrSimulatedCrash) {
			return RecoveryResult{}, clErr
		}
		slog.Warn("rollback complete but cleanup pending", "opId", applying.OpID, "error", clErr.Error())
		return RecoveryResult{
			Action:         doneActionName(done),
			CleanupPending: true,
			CleanupWarning: clErr.Error(),
			Quarantined:    preCorrupt,
		}, nil
	}

	return RecoveryResult{
		Action:         doneActionName(done),
		CleanupPending: false,
		Quarantined:    preCorrupt,
	}, nil
}

func validatePrevDirectoryComplete(
	ctx context.Context,
	prevRoot *os.Root,
	absPrevDir string,
	scratchParent string,
	layout TargetLayout,
	exp PrevGenerationManifest,
	ioH fsIOHooks,
) (totalBytes uint64, sqliteBytes uint64, err error) {
	checkFile := func(name string, required bool, expHash string) error {
		info, exists, stErr := statStrictRoot(prevRoot, absPrevDir, name, ioH)
		if stErr != nil {
			return domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("stat prev/%s: %v", name, stErr))
		}
		if !required {
			if exists {
				return domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("unexpected prev/%s", name))
			}
			return nil
		}
		if !exists || !isRegularSafeMode(info.Mode()) {
			return domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("missing prev/%s", name))
		}
		h, hErr := hashRegularFileFromRootSafe(prevRoot, absPrevDir, name, ioH)
		if hErr != nil || h != expHash {
			return domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("checksum mismatch for prev/%s", name))
		}
		sz := uint64(info.Size())
		totalBytes += sz
		sqliteBytes += sz
		return nil
	}
	if err := checkFile(layout.DBFile, exp.HadDB, exp.DBSHA256); err != nil {
		return 0, 0, err
	}
	if err := checkFile(layout.WALFile(), exp.HadWAL, exp.WALSHA256); err != nil {
		return 0, 0, err
	}
	if err := checkFile(layout.JournalFile(), exp.HadJournal, exp.JournalSHA256); err != nil {
		return 0, 0, err
	}

	hadRec, gotRec, recBytes, err := scanDirInventoryStrict(prevRoot, absPrevDir, layout.ReceiptsDir, ioH)
	if err != nil {
		return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("inspect prev receipts: %v", err))
	}
	if hadRec != exp.HadReceiptsDir || !mapsEqualString(gotRec, exp.ReceiptFiles) {
		return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", "prev receipts inventory mismatch")
	}
	totalBytes += uint64(recBytes)

	hadCfg, gotCfg, cfgBytes, err := scanDirInventoryStrict(prevRoot, absPrevDir, layout.ConfigDir, ioH)
	if err != nil {
		return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("inspect prev config: %v", err))
	}
	if hadCfg != exp.HadConfigDir || !mapsEqualString(gotCfg, exp.ConfigFiles) {
		return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", "prev config inventory mismatch")
	}
	totalBytes += uint64(cfgBytes)

	// Reject any unexpected top-level entry in prev/!
	topEntries, err := os.ReadDir(absPrevDir)
	if err != nil {
		return 0, 0, err
	}
	allowed := map[string]bool{
		layout.DBFile:      exp.HadDB,
		layout.WALFile():   exp.HadWAL,
		layout.JournalFile(): exp.HadJournal,
		layout.ReceiptsDir: exp.HadReceiptsDir,
		layout.ConfigDir:   exp.HadConfigDir,
	}
	for _, e := range topEntries {
		if !allowed[e.Name()] {
			return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", fmt.Sprintf("unexpected extra entry %q in prev/", e.Name()))
		}
	}

	// Scratch-only SQLite check when prev was HEALTHY (L-12: verify migration counts & max version too!).
	if exp.HadDB && exp.SQLiteHealth == SQLiteHealthHealthy {
		sq := verifySQLiteOnScratch(ctx, prevRoot, absPrevDir, layout.DBFile, scratchParent, true, ioH)
		if sq.Health == SQLiteHealthIncomplete {
			if isOutOfSpaceError(sq.Err) {
				return 0, 0, domain.PreconditionError("ROLLBACK_INSUFFICIENT_SPACE",
					fmt.Sprintf("insufficient disk space for prev SQLite verification: %v", sq.Err))
			}
			return 0, 0, domain.PreconditionError("VERIFICATION_INCOMPLETE",
				fmt.Sprintf("prev SQLite scratch verification incomplete: %v", sq.Err))
		}
		if sq.Health != SQLiteHealthHealthy {
			return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED",
				fmt.Sprintf("prev SQLite scratch check returned %s: %v", sq.Health, sq.Err))
		}
		if sq.Inspection.ledgerEventCount != exp.LedgerEventCount ||
			sq.Inspection.inputRevision != exp.InputRevision ||
			sq.Inspection.migrationCount != exp.MigrationCount ||
			sq.Inspection.maxMigrationVersion != exp.MaxMigrationVersion {
			return 0, 0, domain.ValidationError("PREVIOUS_GENERATION_INTEGRITY_FAILED", "prev SQLite metadata disagrees with 01-applying.json")
		}
	}
	return totalBytes, sqliteBytes, nil
}

func verifyActiveRolledBackGeneration(ctx context.Context, targetRoot *os.Root, layout TargetLayout, exp PrevGenerationManifest, scratchParent string, ioH fsIOHooks) error {
	checkActiveFile := func(name string, required bool, expHash string) error {
		info, exists, err := statStrictRoot(targetRoot, layout.TargetDir, name, ioH)
		if err != nil {
			return err
		}
		if !required {
			if exists {
				return fmt.Errorf("unexpected active %s after rollback", name)
			}
			return nil
		}
		if !exists || !isRegularSafeMode(info.Mode()) {
			return fmt.Errorf("missing active %s after rollback", name)
		}
		h, err := hashRegularFileFromRootSafe(targetRoot, layout.TargetDir, name, ioH)
		if err != nil || h != expHash {
			return fmt.Errorf("active %s checksum mismatch after rollback", name)
		}
		return nil
	}
	if err := checkActiveFile(layout.DBFile, exp.HadDB, exp.DBSHA256); err != nil {
		return err
	}
	if err := checkActiveFile(layout.WALFile(), exp.HadWAL, exp.WALSHA256); err != nil {
		return err
	}
	if err := checkActiveFile(layout.JournalFile(), exp.HadJournal, exp.JournalSHA256); err != nil {
		return err
	}
	hadRec, gotRec, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH)
	if err != nil {
		return err
	}
	if hadRec != exp.HadReceiptsDir || !mapsEqualString(gotRec, exp.ReceiptFiles) {
		return fmt.Errorf("active receipts inventory mismatch after rollback")
	}
	hadCfg, gotCfg, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ConfigDir, ioH)
	if err != nil {
		return err
	}
	if hadCfg != exp.HadConfigDir || !mapsEqualString(gotCfg, exp.ConfigFiles) {
		return fmt.Errorf("active config inventory mismatch after rollback")
	}

	if exp.HadDB && exp.SQLiteHealth == SQLiteHealthHealthy {
		sq := verifySQLiteOnScratch(ctx, targetRoot, layout.TargetDir, layout.DBFile, scratchParent, true, ioH)
		if sq.Health == SQLiteHealthIncomplete {
			if isOutOfSpaceError(sq.Err) {
				return domain.PreconditionError("ROLLBACK_INSUFFICIENT_SPACE",
					fmt.Sprintf("post-rollback Scratch SQLite check ran out of space: %v", sq.Err))
			}
			return domain.PreconditionError("VERIFICATION_INCOMPLETE",
				fmt.Sprintf("post-rollback Scratch SQLite check incomplete: %v", sq.Err))
		}
		if sq.Health != SQLiteHealthHealthy {
			return fmt.Errorf("post-rollback Scratch SQLite check failed (%s): %v", sq.Health, sq.Err)
		}
		if sq.Inspection.ledgerEventCount != exp.LedgerEventCount ||
			sq.Inspection.inputRevision != exp.InputRevision ||
			sq.Inspection.migrationCount != exp.MigrationCount ||
			sq.Inspection.maxMigrationVersion != exp.MaxMigrationVersion {
			return fmt.Errorf("post-rollback SQLite metadata disagrees with 01-applying.json")
		}
	}
	return nil
}

// verifyDoneActiveEvidence implements all three DONE-evidence cases (D-02, B-06, live-write safe!).
func verifyDoneActiveEvidence(ctx context.Context, targetRoot *os.Root, layout TargetLayout, done DoneMarker, txAbs, scratchDir string, ioH fsIOHooks) error {
	ev := done.ActiveEvidence

	// Case 3: preExistingDbCorrupt == true -> exact forensic verification of DB + WAL + Journal + Receipts + Config (D-02, L-12)!
	if done.PreExistingDBCorrupt {
		checkExact := func(name, expHash string) error {
			_, exists, stErr := statStrictRoot(targetRoot, layout.TargetDir, name, ioH)
			if stErr != nil {
				return stErr
			}
			if expHash == "" {
				if exists {
					return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", fmt.Sprintf("unexpected extra active %s in corrupt forensic state", name))
				}
				return nil
			}
			if !exists {
				return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", fmt.Sprintf("missing corrupt forensic active %s", name))
			}
			h, err := hashRegularFileFromRootSafe(targetRoot, layout.TargetDir, name, ioH)
			if err != nil || h != expHash {
				return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", fmt.Sprintf("forensic mismatch for corrupt active %s", name))
			}
			return nil
		}
		if err := checkExact(layout.DBFile, ev.DBSHA256); err != nil {
			return err
		}
		if err := checkExact(layout.WALFile(), ev.WALSHA256); err != nil {
			return err
		}
		if err := checkExact(layout.JournalFile(), ev.JournalSHA256); err != nil {
			return err
		}
		hadRec, gotRec, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH)
		if err != nil {
			return err
		}
		if hadRec != ev.ExpectReceiptsDir || !mapsEqualString(filterNonTempFiles(gotRec), ev.ReceiptFiles) {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "corrupt rollback forensic receipts inventory mismatch")
		}
		hadCfg, gotCfg, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ConfigDir, ioH)
		if err != nil {
			return err
		}
		if hadCfg != ev.ExpectConfigDir || !mapsEqualString(gotCfg, ev.ConfigFiles) {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "corrupt rollback forensic config inventory mismatch")
		}
		return nil
	}

	// Verify committed non-temp receipts (append-only, content-addressed!) & config presence for BOTH Case 1 & Case 2 (D-02)!
	if ev.ExpectReceiptsDir || len(ev.ReceiptFiles) > 0 {
		hadRec, gotRec, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH)
		if err != nil {
			return err
		}
		if !hadRec {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "expected active receipts directory missing")
		}
		for rel, expH := range ev.ReceiptFiles {
			if gotRec[rel] != expH {
				return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", fmt.Sprintf("committed receipt %s missing or checksum mismatch", rel))
			}
		}
	}
	if ev.ExpectConfigDir || len(ev.ConfigFiles) > 0 {
		hadCfg, gotCfg, _, err := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ConfigDir, ioH)
		if err != nil {
			return err
		}
		if !hadCfg {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "expected active config directory missing")
		}
		if len(ev.ConfigFiles) > 0 && len(gotCfg) == 0 {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "expected active config directory is empty")
		}
	}

	// Case 2: expectActiveDb == false (ROLLED_BACK on fresh target).
	if !done.ExpectActiveDB {
		_, dbExists, err := statStrictRoot(targetRoot, layout.TargetDir, layout.DBFile, ioH)
		if err != nil {
			return err
		}
		if !dbExists {
			// Ensure no orphan sidecars exist (including -shm per L-12)!
			for _, sc := range []string{layout.WALFile(), layout.JournalFile(), layout.SHMFile()} {
				if _, scExists, sErr := statStrictRoot(targetRoot, layout.TargetDir, sc, ioH); sErr != nil {
					return sErr
				} else if scExists {
					return domain.ValidationError("ORPHAN_SQLITE_SIDECAR", fmt.Sprintf("orphan sidecar %s without db", sc))
				}
			}
			return nil
		}
		// Active DB exists despite expectActiveDb=false: valid ONLY if freshly initialized after rollback:
		// (a) valid installation marker whose installId differs from done.PrevInstallID (D-02, no clock heuristic!) + HEALTHY SQLite, OR
		// (b) B2/L-13(b): fresh target (done.PrevInstallID == "") where server crashed right after db.Open before writing marker ->
		//     verify HEALTHY SQLite on external scratch and safely adopt a fresh installation marker!
		im := inspectInstallationMarker(targetRoot, layout.TargetDir, layout, ioH)
		if im.IOErr || im.Corrupt || im.LayoutMismatch {
			return im.Err
		}
		if im.Exists && (im.Marker.InstallID == "" || im.Marker.InstallID == done.PrevInstallID) {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "unexpected active db with invalid or stale installation marker for expectActiveDb=false")
		}
		if !im.Exists && done.PrevInstallID != "" {
			return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "unexpected active db without valid new installation marker for expectActiveDb=false")
		}
		scratchParent, cleanScratch, err := resolveDoneScratchParent(scratchDir, txAbs, layout.TargetDir)
		if err != nil {
			return err
		}
		if cleanScratch {
			defer func() { _ = os.RemoveAll(scratchParent) }()
		}
		sq := verifySQLiteOnScratch(ctx, targetRoot, layout.TargetDir, layout.DBFile, scratchParent, true, ioH)
		if sq.Health != SQLiteHealthHealthy {
			return fmt.Errorf("DONE_ACTIVE_EVIDENCE_MISMATCH: active db verification failed (%s): %v", sq.Health, sq.Err)
		}
		if !im.Exists && done.PrevInstallID == "" {
			// L-18: Fresh-Case-2 marker adoption without a marker is valid ONLY for a newly initialized empty DB
			// (0 ledger_events, 0 import_documents, and 0 unmanifested active receipts) — NEVER adopt a foreign populated DB!
			if sq.Inspection.ledgerEventCount != 0 || len(sq.Inspection.importDocuments) != 0 {
				return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH",
					"refusing to adopt non-empty database without installation marker for expectActiveDb=false")
			}
			if !ev.ExpectReceiptsDir && len(ev.ReceiptFiles) == 0 {
				_, activeRecFiles, _, rErr := scanDirInventoryStrict(targetRoot, layout.TargetDir, layout.ReceiptsDir, ioH)
				if rErr != nil {
					return rErr
				}
				if len(activeRecFiles) > 0 {
					return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH",
						"refusing to adopt database without installation marker while active receipt files exist")
				}
			}
			if _, wErr := writeInstallationMarkerNoReplace(targetRoot, layout.TargetDir, layout, ioH); wErr != nil && !errors.Is(wErr, ErrTargetAlreadyExists) {
				return fmt.Errorf("adopt installation marker for fresh post-rollback db: %w", wErr)
			}
		}
		return nil
	}

	// Case 1: expectActiveDb == true && !preExistingDbCorrupt (live-write safe monotonic verification, B-06!).
	_, dbExists, err := statStrictRoot(targetRoot, layout.TargetDir, layout.DBFile, ioH)
	if err != nil {
		return err
	}
	if !dbExists {
		return domain.ValidationError("DONE_MISSING_ACTIVE_DB", "active database missing for DONE restore transaction")
	}

	scratchParent, cleanScratch, err := resolveDoneScratchParent(scratchDir, txAbs, layout.TargetDir)
	if err != nil {
		return err
	}
	if cleanScratch {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	sq := verifySQLiteOnScratch(ctx, targetRoot, layout.TargetDir, layout.DBFile, scratchParent, true, ioH)
	if sq.Health == SQLiteHealthIncomplete {
		return domain.PreconditionError("VERIFICATION_INCOMPLETE", fmt.Sprintf("DONE active DB scratch verification incomplete: %v", sq.Err))
	}
	if sq.Health != SQLiteHealthHealthy {
		return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", fmt.Sprintf("DONE active DB unhealthy (%s): %v", sq.Health, sq.Err))
	}
	if sq.Inspection.migrationCount < ev.MigrationCount || sq.Inspection.maxMigrationVersion < ev.MaxMigrationVersion {
		return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH", "active DB migration metadata regressed below committed DONE evidence")
	}
	if sq.Inspection.ledgerEventCount < ev.MinLedgerEventCount {
		return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH",
			fmt.Sprintf("active DB has %d ledger events, below DONE minimum %d", sq.Inspection.ledgerEventCount, ev.MinLedgerEventCount))
	}
	if sq.Inspection.inputRevision < ev.MinInputRevision {
		return domain.ValidationError("DONE_ACTIVE_EVIDENCE_MISMATCH",
			fmt.Sprintf("active DB has input_revision %d, below DONE minimum %d", sq.Inspection.inputRevision, ev.MinInputRevision))
	}
	return nil
}

// resolveDoneScratchParent ALWAYS allocates DONE-evidence verification scratch OUTSIDE txDir (B2 / M-02)!
// Never writes verify-* inside txAbs so repeated hard-exit crashes during DONE-only verification
// can NEVER pollute txDir or trigger Barrier-1 INCONSISTENT_TX_CLEANUP_STATE!
func resolveDoneScratchParent(preferred, txAbs, targetDir string) (string, bool, error) {
	if strings.TrimSpace(preferred) != "" {
		return resolveVerifyScratchParent(preferred, txAbs)
	}
	if strings.TrimSpace(targetDir) != "" {
		// Allocate <targetDir>/.verify-scratch-<nonce> (clearly distinct from txDir, cleaned immediately & on startup).
		return resolveVerifyScratchParent(targetDir, txAbs)
	}
	return resolveVerifyScratchParent("", txAbs)
}

func cleanNonAuthoritativeTXResidues(txRoot *os.Root, txAbs string, ioH fsIOHooks) error {
	entries, err := os.ReadDir(txAbs)
	if err != nil {
		return err
	}
	removedAny := false
	for _, e := range entries {
		name := e.Name()
		if name == applyingMarkerFilename || name == doneMarkerFilename || name == "prev" || name == "new" {
			continue
		}
		if !isAllowedTXEntry(name) {
			return domain.ValidationError("UNEXPECTED_TX_ARTIFACT", fmt.Sprintf("unknown artifact %q in txDir", name))
		}
		if ioH.onCleanup != nil {
			if err := ioH.onCleanup(filepath.Join(txAbs, name)); err != nil {
				return err
			}
		}
		if err := txRoot.RemoveAll(name); err != nil {
			return err
		}
		removedAny = true
	}
	if removedAny {
		return syncDirPlatform(txAbs, ioH)
	}
	return nil
}

type cleanupBarrierHooks struct {
	afterSubdirs  func() error
	afterApplying func() error
	afterDone     func() error
}

// cleanupDoneTXReverseOrder executes the exact 4-barrier Reverse-Order-Cleanup (B-14, B-15):
// 1. Remove ONLY whitelisted subdirs & temps (prev/, new/, discard-*, verify-*, *.tmp) -> syncDir(txDir) [Barrier 1]
// 2. Remove 01-applying.json -> syncDir(txDir) [Barrier 2]
// 3. Remove 02-done.json -> syncDir(txDir) [Barrier 3]
// 4. Confirm txDir has 0 entries -> Remove(txDir) -> syncDir(targetDir) [Barrier 4]
// Unknown entries are NEVER deleted!
func cleanupDoneTXReverseOrder(targetRoot *os.Root, absTargetDir, txName string, hooks cleanupBarrierHooks, ioH fsIOHooks) error {
	txAbs := filepath.Join(absTargetDir, txName)
	txRoot, err := targetRoot.OpenRoot(txName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := os.ReadDir(txAbs)
	if err != nil {
		_ = txRoot.Close()
		return err
	}

	// Whitelist check before touching anything.
	for _, e := range entries {
		if !isAllowedTXEntry(e.Name()) {
			_ = txRoot.Close()
			return domain.ValidationError("UNEXPECTED_TX_ARTIFACT", fmt.Sprintf("refusing cleanup of unknown entry %q in %s", e.Name(), txName))
		}
	}

	// Step 1: Remove all payload/scratch subdirs and *.tmp files.
	for _, e := range entries {
		name := e.Name()
		if name == applyingMarkerFilename || name == doneMarkerFilename {
			continue
		}
		full := filepath.Join(txAbs, name)
		if ioH.onCleanup != nil {
			if err := ioH.onCleanup(full); err != nil {
				_ = txRoot.Close()
				return fmt.Errorf("cleanup %s: %w", name, err)
			}
		}
		if err := txRoot.RemoveAll(name); err != nil {
			_ = txRoot.Close()
			return fmt.Errorf("cleanup %s: %w", name, err)
		}
	}
	// Barrier 1: syncDir(txDir) BEFORE deleting 01-applying.json!
	if err := syncDirPlatform(txAbs, ioH); err != nil {
		_ = txRoot.Close()
		return fmt.Errorf("cleanup barrier 1 syncDir(txDir): %w", err)
	}
	if hooks.afterSubdirs != nil {
		if err := hooks.afterSubdirs(); err != nil {
			_ = txRoot.Close()
			return err
		}
	}

	// Step 2: Remove 01-applying.json.
	if _, exists, stErr := statStrictRoot(txRoot, txAbs, applyingMarkerFilename, ioH); stErr != nil {
		_ = txRoot.Close()
		return stErr
	} else if exists {
		full01 := filepath.Join(txAbs, applyingMarkerFilename)
		if ioH.onCleanup != nil {
			if err := ioH.onCleanup(full01); err != nil {
				_ = txRoot.Close()
				return fmt.Errorf("cleanup 01-applying.json: %w", err)
			}
		}
		if err := txRoot.Remove(applyingMarkerFilename); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = txRoot.Close()
			return fmt.Errorf("cleanup 01-applying.json: %w", err)
		}
		// Barrier 2: syncDir(txDir) BEFORE deleting 02-done.json!
		if err := syncDirPlatform(txAbs, ioH); err != nil {
			_ = txRoot.Close()
			return fmt.Errorf("cleanup barrier 2 syncDir(txDir): %w", err)
		}
	}
	if hooks.afterApplying != nil {
		if err := hooks.afterApplying(); err != nil {
			_ = txRoot.Close()
			return err
		}
	}

	// Step 3: Remove 02-done.json.
	if _, exists, stErr := statStrictRoot(txRoot, txAbs, doneMarkerFilename, ioH); stErr != nil {
		_ = txRoot.Close()
		return stErr
	} else if exists {
		full02 := filepath.Join(txAbs, doneMarkerFilename)
		if ioH.onCleanup != nil {
			if err := ioH.onCleanup(full02); err != nil {
				_ = txRoot.Close()
				return fmt.Errorf("cleanup 02-done.json: %w", err)
			}
		}
		if err := txRoot.Remove(doneMarkerFilename); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = txRoot.Close()
			return fmt.Errorf("cleanup 02-done.json: %w", err)
		}
		// Barrier 3: syncDir(txDir) after removing 02-done.json!
		if err := syncDirPlatform(txAbs, ioH); err != nil {
			_ = txRoot.Close()
			return fmt.Errorf("cleanup barrier 3 syncDir(txDir): %w", err)
		}
	}
	_ = txRoot.Close()
	if hooks.afterDone != nil {
		if err := hooks.afterDone(); err != nil {
			return err
		}
	}

	// Step 4: Verify txDir is empty and remove it + Barrier 4 syncDir(targetDir).
	rem, err := os.ReadDir(txAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(rem) > 0 {
		return domain.ValidationError("UNEXPECTED_TX_ARTIFACT", fmt.Sprintf("txDir %s not empty after cleanup", txName))
	}
	if ioH.onCleanup != nil {
		if err := ioH.onCleanup(txAbs); err != nil {
			return fmt.Errorf("cleanup txDir: %w", err)
		}
	}
	if err := targetRoot.Remove(txName); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty txDir: %w", err)
	}
	return syncDirPlatform(absTargetDir, ioH)
}

// PrepareDataDirForStartup executes the complete 7-state Startup Guard (S1–S7) under an existing DataDirLock
// BEFORE db.Open is called (B-07, D-03, D-04, D-07, D-09):
// Precedence: S7 > S6 > S5/S4 > S3 (-> re-evaluate S6/S2/S1!) > S2 (Scratch health check!) > S1 (fresh).
func PrepareDataDirForStartup(ctx context.Context, lock *DataDirLock, opts StartupOptions) (RecoveryResult, error) {
	if lock == nil || lock.Root() == nil {
		return RecoveryResult{}, fmt.Errorf("valid DataDirLock required for startup")
	}
	// Step 0 (B1, M-03, M-04, F4): Complete path validation BEFORE ANY recovery, cleanup, or mutation!
	layout := opts.Layout
	if strings.TrimSpace(layout.TargetDir) != "" {
		canonTarget, err := canonicalizeExistingOrParentDir(layout.TargetDir)
		if err != nil {
			return RecoveryResult{}, err
		}
		if !sameCanonicalDirPath(canonTarget, lock.CanonicalDir()) {
			return RecoveryResult{}, domain.ValidationError("INVALID_TARGET_DIR", "layout.TargetDir disagrees with held DataDirLock directory")
		}
	}
	layout.TargetDir = lock.CanonicalDir()
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return RecoveryResult{}, err
	}
	canonBackupDir, protectedBackupTopSeg, err := ValidateBackupDirForLayout(layout, opts.BackupDir)
	if err != nil {
		return RecoveryResult{}, err
	}
	scratchCfg := strings.TrimSpace(opts.ScratchDir)
	if scratchCfg == "" {
		scratchCfg = strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"))
	}
	if scratchCfg != "" {
		if _, sErr := ValidateScratchDir(scratchCfg, layout.ReceiptsPath(), layout.ConfigPath()); sErr != nil {
			return RecoveryResult{}, sErr
		}
	}

	root := lock.Root()
	ioH := ioHooksFromRecovery(opts.Hooks)

	// Step 1: Run recovery first (handles S7, L-19 stale scratch cleanup, S5/S4 DONE, S3 APPLYING rollback, L0 stage, Prep cleanup).
	recRes, err := recoverRestoreLockedRoot(ctx, root, layout, protectedBackupTopSeg, canonBackupDir, opts.ScratchDir, opts.Hooks)
	if err != nil {
		return recRes, err
	}

	// Step 2: Re-evaluate S6 guards unconditionally AFTER recovery (D-03 precedence: S3/S4/S5 can NEVER bypass S6!).
	// 2a. Durable quarantine marker -> S6 Fail-Closed!
	if q := inspectQuarantineMarker(root, layout.TargetDir, layout, ioH); q.Exists {
		if q.Corrupt {
			return recRes, q.Err
		}
		return recRes, domain.ConflictError("DB_QUARANTINED_CORRUPT",
			fmt.Sprintf("database is quarantined as pre-existing corrupt (%s); restore a verified backup before starting", q.Marker.Reason))
	}

	// 2b. Installation marker check -> S6 if corrupt, I/O error, or layout mismatch!
	im := inspectInstallationMarker(root, layout.TargetDir, layout, ioH)
	if im.IOErr || im.Corrupt || im.LayoutMismatch {
		return recRes, im.Err
	}

	// 2c. Check DB and sidecar presence strictly (D-07).
	dbInfo, dbExists, err := statStrictRoot(root, layout.TargetDir, layout.DBFile, ioH)
	if err != nil {
		return recRes, fmt.Errorf("stat active db: %w", err)
	}
	_, walExists, err := statStrictRoot(root, layout.TargetDir, layout.WALFile(), ioH)
	if err != nil {
		return recRes, err
	}
	_, jrnExists, err := statStrictRoot(root, layout.TargetDir, layout.JournalFile(), ioH)
	if err != nil {
		return recRes, err
	}
	_, shmExists, err := statStrictRoot(root, layout.TargetDir, layout.SHMFile(), ioH)
	if err != nil {
		return recRes, err
	}

	// Check receipt files & backup bundles (excluding known .staging-* / .verify-scratch-* prefixes, D-07).
	_, recFiles, _, err := scanDirInventoryStrict(root, layout.TargetDir, layout.ReceiptsDir, ioH)
	if err != nil {
		return recRes, err
	}
	hasBackupBundles, err := hasRealBackupBundles(canonBackupDir)
	if err != nil {
		return recRes, err
	}

	// B1/M-01/M-03 & L-16: Safely clean orphaned non-authoritative .verify-scratch-* directories & marker *.tmp files
	// across ALL states (S1/S2/S6) after full layout & backupDir validation. M-06: guarded fail-closed.
	if err := cleanStaleTargetScratchDirs(root, layout, protectedBackupTopSeg, canonBackupDir, ioH); err != nil {
		return recRes, err
	}
	cleanOrphanedMarkerTemps(root, layout.TargetDir, ioH)

	if !dbExists {
		// Orphan sidecar without DB -> S6 Fail-Closed (D-07)!
		if walExists || jrnExists || shmExists {
			return recRes, domain.ConflictError("ORPHAN_SQLITE_SIDECAR",
				"orphan SQLite sidecar (-wal/-journal/-shm) found without active database (fail-closed)")
		}
		// Installation marker exists without DB -> S6(a) Fail-Closed!
		if im.Exists {
			return recRes, domain.ConflictError("DAMAGED_INSTALLATION_MISSING_DB",
				"installation marker exists but active database is missing; restore from a verified backup")
		}
		// Receipt files or backup bundles exist without DB -> S6(c) Fail-Closed!
		if len(recFiles) > 0 || hasBackupBundles {
			return recRes, domain.ConflictError("DAMAGED_INSTALLATION_ORPHAN_DATA",
				"active database is missing while original receipts or backup bundles exist; restore from a verified backup")
		}
		// S1: Intentionally fresh installation (config files, empty dirs, lock allowed)!
		return recRes, nil
	}

	if !isRegularSafeMode(dbInfo.Mode()) {
		return recRes, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "active database path is not a regular file")
	}

	// 0-byte DB check (D-03): ONLY allowed as interrupted first init if zero marker, zero receipts, zero backups, zero sidecars!
	if dbInfo.Size() == 0 {
		if im.Exists || len(recFiles) > 0 || hasBackupBundles || walExists || jrnExists || shmExists {
			return recRes, domain.ConflictError("CORRUPT_ZERO_BYTE_DB",
				"active database is 0 bytes on an existing installation; refusing to initialize empty database")
		}
		return recRes, nil
	}

	// S2: Existing non-empty DB -> mandatory Scratch-only health check BEFORE db.Open (D-03, closes P-V2-7)!
	// Place scratch on the same persistent volume (layout.TargetDir) unless caller explicitly configured ScratchDir
	// or OPENPORTFOLIO_VERIFY_SCRATCH_DIR, avoiding the 64 MiB /tmp tmpfs limit in hardened Docker containers.
	scratchParent, cleanScratch, err := resolveVerifyScratchParent(opts.ScratchDir, filepath.Join(layout.TargetDir, layout.DBFile))
	if err != nil {
		return recRes, domain.PreconditionError("STARTUP_VERIFICATION_INCOMPLETE", fmt.Sprintf("cannot allocate scratch for startup db check: %v", err))
	}
	if cleanScratch {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	sq := verifySQLiteOnScratch(ctx, root, layout.TargetDir, layout.DBFile, scratchParent, true, ioH)
	switch sq.Health {
	case SQLiteHealthHealthy:
		return recRes, nil
	case SQLiteHealthUninitializedBootstrap:
		// B2 / L-13(a) / B2-NEW-01: Allow resuming an interrupted first-time bootstrap when zero marker,
		// zero receipts, and zero backups exist. Authentic WAL hard crashes can leave a valid bootstrap
		// DB with -wal/-shm/-journal sidecars; verifySQLiteOnScratch above already replayed and validated
		// them consistently. Existing installations (marker/receipts/backups) stay fail-closed.
		if !im.Exists && len(recFiles) == 0 && !hasBackupBundles {
			return recRes, nil
		}
		return recRes, domain.ConflictError("DAMAGED_INSTALLATION_CORRUPT_DB",
			"active database is uninitialized on an existing installation; refusing to initialize empty database")
	case SQLiteHealthSchemaTooNew:
		return recRes, sq.Err
	case SQLiteHealthCorrupt:
		return recRes, domain.ConflictError("DAMAGED_INSTALLATION_CORRUPT_DB",
			fmt.Sprintf("active database failed pre-open integrity check (%s); refusing to open or mutate corrupt database", sq.Reason))
	default:
		return recRes, domain.PreconditionError("STARTUP_VERIFICATION_INCOMPLETE",
			fmt.Sprintf("active database pre-open check incomplete (%s): %v", sq.Reason, sq.Err))
	}
}

// listStaleTargetScratchDirs returns top-level target directory entries carrying the internal
// verify-scratch prefix (generated names are lowercase 16-hex suffixes).
func listStaleTargetScratchDirs(absTargetDir string) ([]string, error) {
	topEntries, err := os.ReadDir(absTargetDir)
	if err != nil {
		return nil, fmt.Errorf("read target dir for stale scratch scan: %w", err)
	}
	var names []string
	for _, e := range topEntries {
		name := e.Name()
		if strings.HasPrefix(name, verifyScratchPrefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// cleanStaleTargetScratchDirs removes ONLY provably internal .verify-scratch-* directories after
// validating ALL candidates with the central cleanup guard (M-01, M-03, M-06). Ambiguous or
// bundle-containing candidates fail closed and are preserved.
func cleanStaleTargetScratchDirs(root *os.Root, layout TargetLayout, protectedBackupTopSeg, protectedBackupDir string, ioH fsIOHooks) error {
	names, err := listStaleTargetScratchDirs(layout.TargetDir)
	if err != nil {
		return err
	}
	guard := cleanupGuard{
		layout:           layout,
		protectedTopSegs: []string{protectedBackupTopSeg},
		protectedPaths:   []string{protectedBackupDir},
		io:               ioH,
	}
	if err := guard.validateAll(root, layout.TargetDir, cleanupVerifyScratch, names); err != nil {
		return err
	}
	for _, name := range names {
		_ = root.RemoveAll(name)
	}
	return nil
}

// hasRealBackupBundles inspects backupDir safely via full ancestor reparse/symlink validation + os.Root (B1 / L-02, M-04, L-10):
// - Rejects any symlink/junction/reparse ancestor or leaf fail-closed (NEVER traverses or deletes outside authorized dir!).
// - Cleans ONLY verified non-reparse directories matching .staging-* / .verify-scratch-* via os.Root.
// - Counts ONLY non-temp real directories as backup bundles per D-07 (ignoring stray regular files like README.txt).
func hasRealBackupBundles(backupDir string) (bool, error) {
	if strings.TrimSpace(backupDir) == "" {
		return false, nil
	}
	if err := validateRawPathSegments(backupDir, "backupDir"); err != nil {
		return false, err
	}
	absBackupDir, err := filepath.Abs(backupDir)
	if err != nil {
		return false, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("cannot resolve backup dir %q", backupDir))
	}
	absBackupDir = filepath.Clean(absBackupDir)
	// M-04: Check EVERY existing ancestor AND leaf component before any Lstat/ReadDir/OpenRoot!
	if err := validatePathChainSafe(absBackupDir, true, "UNSAFE_FILESYSTEM_ENTRY"); err != nil {
		return false, err
	}
	info, err := os.Lstat(absBackupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat backup dir %s: %w", absBackupDir, err)
	}
	if !info.IsDir() || !isDirSafeMode(info.Mode()) {
		return false, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY",
			fmt.Sprintf("backup directory %q is a symlink, junction, or non-directory (fail-closed)", backupDir))
	}
	backupRoot, err := os.OpenRoot(absBackupDir)
	if err != nil {
		return false, fmt.Errorf("open backup dir root %s: %w", absBackupDir, err)
	}
	defer backupRoot.Close()

	entries, err := os.ReadDir(absBackupDir)
	if err != nil {
		return false, fmt.Errorf("read backup dir %s: %w", absBackupDir, err)
	}
	hasBundle := false
	type tempCandidate struct {
		name string
		kind cleanupKind
	}
	var tempCandidates []tempCandidate
	for _, e := range entries {
		name := e.Name()
		eInfo, exists, stErr := statStrictRoot(backupRoot, absBackupDir, name, fsIOHooks{})
		if stErr != nil {
			// Reparse/unsafe entry inside backupDir -> fail-closed!
			return false, stErr
		}
		if !exists {
			continue
		}
		if strings.HasPrefix(name, backupStagePrefix) || strings.HasPrefix(name, verifyScratchPrefix) {
			if eInfo.IsDir() && isDirSafeMode(eInfo.Mode()) {
				kind := cleanupVerifyScratch
				if strings.HasPrefix(name, backupStagePrefix) {
					kind = cleanupBackupStage
				}
				tempCandidates = append(tempCandidates, tempCandidate{name: name, kind: kind})
			}
			continue
		}
		// D-07 / L-10: Only real directories count as backup bundles.
		if eInfo.IsDir() && isDirSafeMode(eInfo.Mode()) {
			hasBundle = true
		}
	}
	// M-06: Validate ALL temp candidates before deleting ANY. Deletable only when provably
	// internal with no backup bundle evidence; otherwise preserve and fail closed.
	guard := cleanupGuard{}
	for _, c := range tempCandidates {
		if vErr := guard.validateCandidate(backupRoot, absBackupDir, c.kind, c.name); vErr != nil {
			return false, vErr
		}
	}
	for _, c := range tempCandidates {
		_ = backupRoot.RemoveAll(c.name)
	}
	return hasBundle, nil
}

// InspectLegacyRestoreArtifacts implements D-09 with default layout.
func InspectLegacyRestoreArtifacts(ctx context.Context, targetDir string, cleanSafeStage bool) (LegacyInspectionReport, error) {
	layout, err := DefaultTargetLayout(targetDir)
	if err != nil {
		return LegacyInspectionReport{}, err
	}
	return InspectLegacyRestoreArtifactsWithLayout(ctx, layout, cleanSafeStage)
}

// LegacyInspectionOptions configures InspectLegacyRestoreArtifactsWithOptions.
type LegacyInspectionOptions struct {
	Layout         TargetLayout
	BackupDir      string
	CleanSafeStage bool
}

// InspectLegacyRestoreArtifactsWithLayout implements D-09 honoring custom TargetLayout (L-16):
// strictly minimal, non-destructive fail-closed diagnosis for M4.1e/M4.2 legacy restore artifacts.
// Only safe L0 (.restore-stage-* without journal/prev/tx) may be cleaned when cleanSafeStage is true;
// ALL journal/.restore-prev-* states are left 100% untouched with clear manual steps.
func InspectLegacyRestoreArtifactsWithLayout(ctx context.Context, layout TargetLayout, cleanSafeStage bool) (LegacyInspectionReport, error) {
	return InspectLegacyRestoreArtifactsWithOptions(ctx, LegacyInspectionOptions{
		Layout:         layout,
		CleanSafeStage: cleanSafeStage,
	})
}

// InspectLegacyRestoreArtifactsWithOptions validates layout, backup root, and every legacy stage
// candidate BEFORE cleaning anything. M-06: stage dirs containing backup bundle evidence or
// ambiguous content are preserved and reported as requiring manual recovery.
func InspectLegacyRestoreArtifactsWithOptions(ctx context.Context, opts LegacyInspectionOptions) (LegacyInspectionReport, error) {
	layout, err := validateAndCanonicalizeLayout(opts.Layout)
	if err != nil {
		return LegacyInspectionReport{}, err
	}
	canonBackup, protectTop, err := ValidateBackupDirForLayout(layout, opts.BackupDir)
	if err != nil {
		return LegacyInspectionReport{}, err
	}
	canonDir := layout.TargetDir
	lock, err := AcquireDataDirLockExisting(canonDir)
	if err != nil {
		return LegacyInspectionReport{}, err
	}
	defer func() { _ = lock.Release() }()
	root := lock.Root()
	layout.TargetDir = lock.CanonicalDir()
	canonDir = layout.TargetDir

	inv, err := scanTargetRestoreArtifacts(root, canonDir)
	if err != nil {
		return LegacyInspectionReport{}, err
	}

	report := LegacyInspectionReport{
		TargetDir:       canonDir,
		LegacyJournals:  inv.legacyJournals,
		LegacyPrevDirs:  inv.legacyPrevDirs,
		LegacyStageDirs: inv.legacyStageDirs,
		V3TXDirs:        inv.txDirs,
	}
	_, report.ActiveDBPresent, _ = statStrictRoot(root, canonDir, layout.DBFile, fsIOHooks{})
	_, report.ActiveWALPresent, _ = statStrictRoot(root, canonDir, layout.WALFile(), fsIOHooks{})

	// Parse legacy journal read-only for operator diagnostics only (never mutates anything).
	if raw, err := readRegularFileFromRootSafe(root, canonDir, ".restore-journal.json", maxMarkerJSONBytes); err == nil {
		var probe struct {
			State string `json:"state"`
		}
		if json.Unmarshal(raw, &probe) == nil {
			report.ParsedJournalState = probe.State
		}
	}

	hasLegacy := len(inv.legacyJournals) > 0 || len(inv.legacyPrevDirs) > 0 || len(inv.legacyStageDirs) > 0
	report.HasLegacyArtifacts = hasLegacy
	onlyL0Structure := len(inv.legacyStageDirs) > 0 && len(inv.legacyJournals) == 0 && len(inv.legacyPrevDirs) == 0 && len(inv.txDirs) == 0
	onlyL0 := false
	if onlyL0Structure {
		guard := cleanupGuard{
			layout:           layout,
			protectedTopSegs: []string{protectTop},
			protectedPaths:   []string{canonBackup},
			io:               fsIOHooks{},
		}
		if vErr := guard.validateAll(root, canonDir, cleanupLegacyStage, inv.legacyStageDirs); vErr == nil {
			onlyL0 = true
		}
	}
	report.OnlySafeStageDirs = onlyL0

	if onlyL0 && opts.CleanSafeStage {
		for _, st := range inv.legacyStageDirs {
			if err := root.RemoveAll(st); err != nil {
				return report, fmt.Errorf("clean safe legacy stage %s: %w", st, err)
			}
			report.CleanedStageDirs = append(report.CleanedStageDirs, st)
		}
		_ = syncDirPlatform(canonDir, fsIOHooks{})
		return report, nil
	}

	if hasLegacy && !onlyL0 {
		report.ManualRecoverySteps = []string{
			"1. Stop all OpenPortfolio processes and verify no process holds files in targetDir.",
			"2. Create a full offline copy (backup) of the ENTIRE targetDir including openportfolio.sqlite*, receipts/, config/, .restore-journal.json, and .restore-prev-* before changing any file.",
			"3. Inspect openportfolio.sqlite (with any -wal/-journal) and .restore-prev-*/ on an isolated copy using PRAGMA integrity_check, PRAGMA foreign_key_check, and ledger_events count.",
			"4. Prefer restoring from the latest verified backup bundle into a clean target directory.",
			"5. Only after confirming full financial consistency on the isolated copy, move legacy .restore-* artifacts out of targetDir into an archive directory.",
		}
		return report, domain.ConflictError("LEGACY_RESTORE_MANUAL_RECOVERY_REQUIRED",
			"unresolved legacy restore artifacts detected; all files preserved untouched — follow manualRecoverySteps after taking a full offline copy")
	}

	return report, nil
}

// ============================================================================
// Hook conversion & small utilities
// ============================================================================

func ioHooksFromRestore(h *RestoreHooks) fsIOHooks {
	if h == nil {
		return fsIOHooks{}
	}
	return fsIOHooks{
		onRename:          h.OnRename,
		onRenameNoReplace: h.OnRenameNoReplace,
		onSyncDir:         h.OnSyncDir,
		onCleanup:         h.OnCleanup,
		onStat:            h.OnStat,
		onFreeSpace:       h.OnFreeSpace,
		onCopyFile:        h.OnCopyFile,
		onAfterLink:       h.OnAfterLink,
	}
}

func ioHooksFromRecovery(h *RecoveryHooks) fsIOHooks {
	if h == nil {
		return fsIOHooks{}
	}
	return fsIOHooks{
		onRename:          h.OnRename,
		onRenameNoReplace: h.OnRenameNoReplace,
		onSyncDir:         h.OnSyncDir,
		onCleanup:         h.OnCleanup,
		onStat:            h.OnStat,
		onFreeSpace:       h.OnFreeSpace,
		onCopyFile:        h.OnCopyFile,
		onAfterLink:       h.OnAfterLink,
	}
}

func runRestoreHook(hooks *RestoreHooks, sel func(*RestoreHooks) func() error) error {
	if hooks == nil {
		return nil
	}
	fn := sel(hooks)
	if fn == nil {
		return nil
	}
	return fn()
}

func runRecoveryHook(hooks *RecoveryHooks, sel func(*RecoveryHooks) func() error) error {
	if hooks == nil {
		return nil
	}
	fn := sel(hooks)
	if fn == nil {
		return nil
	}
	return fn()
}

func nonEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}
