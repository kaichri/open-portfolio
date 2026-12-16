package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"dev.openportfolio/app/internal/domain"
)

const planSchemaVersion = 1

// Blocker codes for RestorePlan (N-09, B-09, D-04).
const (
	BlockerIncompleteBackupBundle            = "INCOMPLETE_BACKUP_BUNDLE"
	BlockerTargetReceiptsRemoved             = "TARGET_RECEIPTS_WOULD_BE_REMOVED"
	BlockerTargetContainsMissingOriginals    = "TARGET_CONTAINS_MISSING_ORIGINAL_RECEIPTS"
	BlockerTargetReceiptsReplaced            = "TARGET_RECEIPTS_WOULD_BE_REPLACED"
	BlockerTargetConfigRemoved               = "TARGET_CONFIG_WOULD_BE_REMOVED"
	BlockerTargetConfigReplaced              = "TARGET_CONFIG_WOULD_BE_REPLACED"
	BlockerCorruptInstallationMarker         = "CORRUPT_INSTALLATION_MARKER"
)

// FileDiffEntry represents a removed, replaced, or added file in a restore plan.
type FileDiffEntry struct {
	Path         string `json:"path"`
	TargetSHA256 string `json:"targetSha256,omitempty"`
	BundleSHA256 string `json:"bundleSha256,omitempty"`
}

// ArtifactSetDiff holds exact set differences between target inventory T and bundle inventory B (B-09).
type ArtifactSetDiff struct {
	Removed        []FileDiffEntry `json:"removed"`
	Replaced       []FileDiffEntry `json:"replaced"`
	Added          []FileDiffEntry `json:"added"`
	UnchangedCount int             `json:"unchangedCount"`
}

// MissingOriginalMatch identifies a receipt file present in target that matches an import_document
// whose original file is missing from the backup bundle (B-09, D-12: hash-matched across ALL T_R paths!).
type MissingOriginalMatch struct {
	DocumentID string `json:"documentId"`
	SHA256     string `json:"sha256"`
	TargetPath string `json:"targetPath"`
}

// RestorePlan is the complete, deterministic pre-flight plan produced by PlanRestore / --dry-run (B-09, D-04, D-12).
type RestorePlan struct {
	PlanSchemaVersion                    int                    `json:"planSchemaVersion"`
	PlanDigest                           string                 `json:"planDigest"`
	RestoreAllowed                       bool                   `json:"restoreAllowed"`
	BundleSchemaVersion                  string                 `json:"bundleSchemaVersion"`
	BundleManifestSHA256                 string                 `json:"bundleManifestSha256"`
	BundleDatabaseSHA256                 string                 `json:"bundleDatabaseSha256"`
	BundleComplete                       bool                   `json:"bundleComplete"`
	MissingReceiptCount                  int                    `json:"missingReceiptCount"`
	MissingReceiptDocuments              []string               `json:"missingReceiptDocuments"`
	TargetLayout                         TargetLayout           `json:"targetLayout"`
	TargetInstallID                      string                 `json:"targetInstallId"`
	TargetInstallMarkerCorrupt           bool                   `json:"targetInstallMarkerCorrupt"`
	TargetDBPresent                      bool                   `json:"targetDbPresent"`
	TargetDBSHA256                       string                 `json:"targetDbSha256"`
	TargetWALSHA256                      string                 `json:"targetWalSha256"`
	TargetJournalSHA256                  string                 `json:"targetJournalSha256"`
	ReceiptsDiff                         ArtifactSetDiff        `json:"receiptsDiff"`
	ConfigDiff                           ArtifactSetDiff        `json:"configDiff"`
	TargetOriginalsMatchingMissingDocs   []MissingOriginalMatch `json:"targetOriginalsMatchingMissingDocs"`
	BlockingReasons                      []string               `json:"blockingReasons"`
	RequiredAcknowledgements             []string               `json:"requiredAcknowledgements"`
}

// canonicalPlanPayload is the exact deterministic structure hashed into PlanDigest (D-04, D-12).
// Contains NO timestamps, NO opId, and NO hostnames.
type canonicalPlanPayload struct {
	PlanSchemaVersion                  int                    `json:"planSchemaVersion"`
	BundleManifestSHA256               string                 `json:"bundleManifestSha256"`
	BundleDatabaseSHA256               string                 `json:"bundleDatabaseSha256"`
	BundleComplete                     bool                   `json:"bundleComplete"`
	MissingReceiptDocuments            []string               `json:"missingReceiptDocuments"`
	TargetLayout                       TargetLayout           `json:"targetLayout"`
	TargetInstallID                    string                 `json:"targetInstallId"`
	TargetInstallMarkerCorrupt         bool                   `json:"targetInstallMarkerCorrupt"`
	TargetDBPresent                    bool                   `json:"targetDbPresent"`
	TargetDBSHA256                     string                 `json:"targetDbSha256"`
	TargetWALSHA256                    string                 `json:"targetWalSha256"`
	TargetJournalSHA256                string                 `json:"targetJournalSha256"`
	ReceiptsDiff                       ArtifactSetDiff        `json:"receiptsDiff"`
	ConfigDiff                         ArtifactSetDiff        `json:"configDiff"`
	TargetOriginalsMatchingMissingDocs []MissingOriginalMatch `json:"targetOriginalsMatchingMissingDocs"`
	BlockingReasons                    []string               `json:"blockingReasons"`
}

func computeCanonicalPlanDigest(p RestorePlan) (string, error) {
	normSliceStr := func(s []string) []string {
		if len(s) == 0 {
			return []string{}
		}
		cp := append([]string(nil), s...)
		sort.Strings(cp)
		return cp
	}
	normDiff := func(d ArtifactSetDiff) ArtifactSetDiff {
		normEntries := func(e []FileDiffEntry) []FileDiffEntry {
			if len(e) == 0 {
				return []FileDiffEntry{}
			}
			cp := append([]FileDiffEntry(nil), e...)
			sort.Slice(cp, func(i, j int) bool { return cp[i].Path < cp[j].Path })
			return cp
		}
		return ArtifactSetDiff{
			Removed:        normEntries(d.Removed),
			Replaced:       normEntries(d.Replaced),
			Added:          normEntries(d.Added),
			UnchangedCount: d.UnchangedCount,
		}
	}
	matches := make([]MissingOriginalMatch, len(p.TargetOriginalsMatchingMissingDocs))
	copy(matches, p.TargetOriginalsMatchingMissingDocs)
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].DocumentID != matches[j].DocumentID {
			return matches[i].DocumentID < matches[j].DocumentID
		}
		return matches[i].TargetPath < matches[j].TargetPath
	})

	payload := canonicalPlanPayload{
		PlanSchemaVersion:                  planSchemaVersion,
		BundleManifestSHA256:               p.BundleManifestSHA256,
		BundleDatabaseSHA256:               p.BundleDatabaseSHA256,
		BundleComplete:                     p.BundleComplete,
		MissingReceiptDocuments:            normSliceStr(p.MissingReceiptDocuments),
		TargetLayout:                       TargetLayout{DBFile: p.TargetLayout.DBFile, ReceiptsDir: p.TargetLayout.ReceiptsDir, ConfigDir: p.TargetLayout.ConfigDir},
		TargetInstallID:                    p.TargetInstallID,
		TargetInstallMarkerCorrupt:         p.TargetInstallMarkerCorrupt,
		TargetDBPresent:                    p.TargetDBPresent,
		TargetDBSHA256:                     p.TargetDBSHA256,
		TargetWALSHA256:                    p.TargetWALSHA256,
		TargetJournalSHA256:                p.TargetJournalSHA256,
		ReceiptsDiff:                       normDiff(p.ReceiptsDiff),
		ConfigDiff:                         normDiff(p.ConfigDiff),
		TargetOriginalsMatchingMissingDocs: matches,
		BlockingReasons:                    normSliceStr(p.BlockingReasons),
	}
	// Go's encoding/json serializes struct fields in deterministic declaration order with sorted slices.
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return domain.SHA256Hex(raw), nil
}

// PlanRestore inspects the backup bundle (full Manifest 2.1 + Scratch-only SQLite verification)
// and the target directory WITHOUT modifying targetDir or backupDir (never calls MkdirAll,
// never creates .openportfolio.lock; scratch runs outside target/bundle per D-12).
func PlanRestore(ctx context.Context, opts RestoreOptions) (RestorePlan, error) {
	layout, err := ResolveTargetLayout(opts.TargetDBPath, opts.TargetReceiptsDir, opts.TargetConfigDir)
	if err != nil {
		return RestorePlan{}, err
	}
	ioH := ioHooksFromRestore(opts.Hooks)
	// L-11: When PlanRestore/--dry-run has no explicit ScratchDir/env, prefer os.TempDir() if it has ample space
	// (avoiding even transient .verify-scratch-* inside <targetDir>/backups during read-only planning),
	// falling back to bundle parent automatically for very large DBs in tight tmpfs containers.
	planScratch := opts.ScratchDir
	if strings.TrimSpace(planScratch) == "" && strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR")) == "" {
		if avail, aErr := availableDiskSpace(os.TempDir()); aErr == nil && avail >= (32<<20) {
			planScratch = os.TempDir()
		}
	}
	_, details, err := verifyBackupDetailed(ctx, opts.BackupDir, VerifyOptions{ScratchDir: planScratch, ioHooks: ioH})
	if err != nil {
		return RestorePlan{}, fmt.Errorf("verify backup for restore plan: %w", err)
	}

	// Read target directory read-only if it already exists.
	st, statErr := os.Lstat(layout.TargetDir)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return buildRestorePlanFromInventories(layout, details, targetInventorySnapshot{}, opts)
		}
		return RestorePlan{}, fmt.Errorf("stat targetDir: %w", statErr)
	}
	unsafe, uErr := isReparseOrUnsafePath(layout.TargetDir)
	if uErr != nil || unsafe || !isDirSafeMode(st.Mode()) {
		return RestorePlan{}, domain.ValidationError("UNSAFE_TARGET_DIR", "target directory must be a regular non-symlink directory")
	}

	root, err := os.OpenRoot(layout.TargetDir)
	if err != nil {
		return RestorePlan{}, fmt.Errorf("open target root for plan: %w", err)
	}
	defer root.Close()

	snap, err := captureTargetInventoryReadOnly(root, layout.TargetDir, layout, ioH)
	if err != nil {
		return RestorePlan{}, err
	}
	return buildRestorePlanFromInventories(layout, details, snap, opts)
}

type targetInventorySnapshot struct {
	installID            string
	installMarkerCorrupt bool
	hadDB                bool
	dbSHA256             string
	hadWAL               bool
	walSHA256            string
	hadJournal           bool
	journalSHA256        string
	hadReceiptsDir       bool
	receiptFiles         map[string]string
	receiptBytes         int64
	hadConfigDir         bool
	configFiles          map[string]string
	configBytes          int64
	dbBytes              int64
	walBytes             int64
	journalBytes         int64
}

func captureTargetInventoryReadOnly(root *os.Root, absDir string, layout TargetLayout, ioH fsIOHooks) (targetInventorySnapshot, error) {
	var snap targetInventorySnapshot

	// Installation marker (D-04, L-21b: stat/read I/O errors fail closed instead of folding into corrupt!).
	im := inspectInstallationMarker(root, absDir, layout, ioH)
	if im.Valid {
		snap.installID = im.Marker.InstallID
	} else if im.IOErr || im.LayoutMismatch {
		return targetInventorySnapshot{}, im.Err
	} else if im.Corrupt {
		snap.installMarkerCorrupt = true
	}

	// Authoritative SQLite files (strict stat: only ErrNotExist => absent, B-04!).
	dbInfo, hadDB, err := statStrictRoot(root, absDir, layout.DBFile, ioH)
	if err != nil {
		return targetInventorySnapshot{}, fmt.Errorf("stat target db: %w", err)
	}
	if hadDB {
		if !isRegularSafeMode(dbInfo.Mode()) {
			return targetInventorySnapshot{}, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "target db is not a regular file")
		}
		h, err := hashRegularFileFromRootSafe(root, absDir, layout.DBFile, ioH)
		if err != nil {
			return targetInventorySnapshot{}, fmt.Errorf("hash target db: %w", err)
		}
		snap.hadDB = true
		snap.dbSHA256 = h
		snap.dbBytes = dbInfo.Size()
	}

	walInfo, hadWAL, err := statStrictRoot(root, absDir, layout.WALFile(), ioH)
	if err != nil {
		return targetInventorySnapshot{}, fmt.Errorf("stat target wal: %w", err)
	}
	if hadWAL {
		if !hadDB {
			return targetInventorySnapshot{}, domain.ConflictError("ORPHAN_SQLITE_SIDECAR", "orphan -wal file exists without active database")
		}
		if !isRegularSafeMode(walInfo.Mode()) {
			return targetInventorySnapshot{}, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "target wal is not a regular file")
		}
		h, err := hashRegularFileFromRootSafe(root, absDir, layout.WALFile(), ioH)
		if err != nil {
			return targetInventorySnapshot{}, fmt.Errorf("hash target wal: %w", err)
		}
		snap.hadWAL = true
		snap.walSHA256 = h
		snap.walBytes = walInfo.Size()
	}

	jrnInfo, hadJrn, err := statStrictRoot(root, absDir, layout.JournalFile(), ioH)
	if err != nil {
		return targetInventorySnapshot{}, fmt.Errorf("stat target journal: %w", err)
	}
	if hadJrn {
		if !hadDB {
			return targetInventorySnapshot{}, domain.ConflictError("ORPHAN_SQLITE_SIDECAR", "orphan -journal file exists without active database")
		}
		if !isRegularSafeMode(jrnInfo.Mode()) {
			return targetInventorySnapshot{}, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "target journal is not a regular file")
		}
		h, err := hashRegularFileFromRootSafe(root, absDir, layout.JournalFile(), ioH)
		if err != nil {
			return targetInventorySnapshot{}, fmt.Errorf("hash target journal: %w", err)
		}
		snap.hadJournal = true
		snap.journalSHA256 = h
		snap.journalBytes = jrnInfo.Size()
	}

	// Recursive regular file inventory of target receipts/ and config/ (including dotfiles; symlinks/junctions fail-closed!).
	hadRec, recFiles, recBytes, err := scanDirInventoryStrict(root, absDir, layout.ReceiptsDir, ioH)
	if err != nil {
		return targetInventorySnapshot{}, fmt.Errorf("inventory target receipts: %w", err)
	}
	snap.hadReceiptsDir = hadRec
	snap.receiptFiles = recFiles
	snap.receiptBytes = recBytes

	hadCfg, cfgFiles, cfgBytes, err := scanDirInventoryStrict(root, absDir, layout.ConfigDir, ioH)
	if err != nil {
		return targetInventorySnapshot{}, fmt.Errorf("inventory target config: %w", err)
	}
	snap.hadConfigDir = hadCfg
	snap.configFiles = cfgFiles
	snap.configBytes = cfgBytes

	return snap, nil
}

// scanDirInventoryStrict recursively inventories every regular file under root/relDir (including dotfiles)
// and rejects any symlink, Windows junction/reparse point, or non-regular entry (B-02, B-09).
func scanDirInventoryStrict(root *os.Root, absBase, relDir string, ioH fsIOHooks) (exists bool, files map[string]string, totalBytes int64, err error) {
	info, ok, err := statStrictRoot(root, absBase, relDir, ioH)
	if err != nil {
		return false, nil, 0, err
	}
	if !ok {
		return false, map[string]string{}, 0, nil
	}
	if !isDirSafeMode(info.Mode()) {
		return false, nil, 0, domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("%s is not a regular directory", relDir))
	}
	files = map[string]string{}
	subRoot, err := root.OpenRoot(relDir)
	if err != nil {
		return false, nil, 0, err
	}
	defer subRoot.Close()
	absSub := filepath.Join(absBase, filepath.FromSlash(relDir))

	err = fs.WalkDir(subRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		st, stExists, stErr := statStrictRoot(subRoot, absSub, p, ioH)
		if stErr != nil {
			return stErr
		}
		if !stExists {
			return fmt.Errorf("entry disappeared during inventory walk: %s", p)
		}
		if st.IsDir() {
			return nil
		}
		if !isRegularSafeMode(st.Mode()) {
			return domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("non-regular file rejected: %s/%s", relDir, p))
		}
		h, err := hashRegularFileFromRootSafe(subRoot, absSub, p, ioH)
		if err != nil {
			return err
		}
		files[p] = h
		totalBytes += st.Size()
		return nil
	})
	if err != nil {
		return false, nil, 0, err
	}
	return true, files, totalBytes, nil
}

func computeArtifactSetDiff(targetFiles, bundleFiles map[string]string) ArtifactSetDiff {
	diff := ArtifactSetDiff{
		Removed:  []FileDiffEntry{},
		Replaced: []FileDiffEntry{},
		Added:    []FileDiffEntry{},
	}
	for p, tHash := range targetFiles {
		if bHash, ok := bundleFiles[p]; !ok {
			diff.Removed = append(diff.Removed, FileDiffEntry{Path: p, TargetSHA256: tHash})
		} else if tHash != bHash {
			diff.Replaced = append(diff.Replaced, FileDiffEntry{Path: p, TargetSHA256: tHash, BundleSHA256: bHash})
		} else {
			diff.UnchangedCount++
		}
	}
	for p, bHash := range bundleFiles {
		if _, ok := targetFiles[p]; !ok {
			diff.Added = append(diff.Added, FileDiffEntry{Path: p, BundleSHA256: bHash})
		}
	}
	sort.Slice(diff.Removed, func(i, j int) bool { return diff.Removed[i].Path < diff.Removed[j].Path })
	sort.Slice(diff.Replaced, func(i, j int) bool { return diff.Replaced[i].Path < diff.Replaced[j].Path })
	sort.Slice(diff.Added, func(i, j int) bool { return diff.Added[i].Path < diff.Added[j].Path })
	return diff
}

func buildRestorePlanFromInventories(layout TargetLayout, details verifiedBundleDetails, snap targetInventorySnapshot, opts RestoreOptions) (RestorePlan, error) {
	m := details.Manifest
	recDiff := computeArtifactSetDiff(snap.receiptFiles, m.ReceiptFiles)
	cfgDiff := computeArtifactSetDiff(snap.configFiles, m.ConfigFiles)

	// Hash-based matching across ALL target receipt paths T_R for missing bundle originals (D-12)!
	targetByHash := map[string][]string{}
	for rel, h := range snap.receiptFiles {
		targetByHash[h] = append(targetByHash[h], rel)
	}
	for h := range targetByHash {
		sort.Strings(targetByHash[h])
	}
	missingMatches := []MissingOriginalMatch{}
	for _, docID := range m.MissingReceiptDocuments {
		docSHA := details.Inspection.importDocuments[docID]
		if paths, ok := targetByHash[docSHA]; ok {
			for _, tp := range paths {
				missingMatches = append(missingMatches, MissingOriginalMatch{
					DocumentID: docID,
					SHA256:     docSHA,
					TargetPath: tp,
				})
			}
		}
	}
	sort.Slice(missingMatches, func(i, j int) bool {
		if missingMatches[i].DocumentID != missingMatches[j].DocumentID {
			return missingMatches[i].DocumentID < missingMatches[j].DocumentID
		}
		return missingMatches[i].TargetPath < missingMatches[j].TargetPath
	})

	blockers := []string{}
	ackSet := map[string]bool{}
	addAck := func(a string) { ackSet[a] = true }

	if !m.BundleComplete {
		blockers = append(blockers, BlockerIncompleteBackupBundle)
		addAck("AllowIncompleteRestore")
	}
	if len(recDiff.Removed) > 0 {
		blockers = append(blockers, BlockerTargetReceiptsRemoved)
		addAck("AllowRemoveTargetReceipts")
	}
	if len(missingMatches) > 0 {
		blockers = append(blockers, BlockerTargetContainsMissingOriginals)
		// Shares AllowRemoveTargetReceipts (explicitly documented per D-12 since these files are in Removed).
		addAck("AllowRemoveTargetReceipts")
	}
	if len(recDiff.Replaced) > 0 {
		blockers = append(blockers, BlockerTargetReceiptsReplaced)
		addAck("AllowReplaceTargetReceipts")
	}
	if len(cfgDiff.Removed) > 0 {
		blockers = append(blockers, BlockerTargetConfigRemoved)
		addAck("AllowRemoveTargetConfig")
	}
	if len(cfgDiff.Replaced) > 0 {
		blockers = append(blockers, BlockerTargetConfigReplaced)
		addAck("AllowReplaceTargetConfig")
	}
	if snap.installMarkerCorrupt {
		blockers = append(blockers, BlockerCorruptInstallationMarker)
		addAck("AllowRepairCorruptInstallMarker")
	}
	sort.Strings(blockers)

	reqAcks := make([]string, 0, len(ackSet))
	for a := range ackSet {
		reqAcks = append(reqAcks, a)
	}
	sort.Strings(reqAcks)

	missingDocs := append([]string{}, m.MissingReceiptDocuments...)
	if missingDocs == nil {
		missingDocs = []string{}
	}
	installID := snap.installID
	if installID == "" && !snap.installMarkerCorrupt {
		installID = "NONE"
	}

	plan := RestorePlan{
		PlanSchemaVersion:                  planSchemaVersion,
		BundleSchemaVersion:                m.SchemaVersion,
		BundleManifestSHA256:               details.ManifestSHA256,
		BundleDatabaseSHA256:               m.DatabaseSHA256,
		BundleComplete:                     m.BundleComplete,
		MissingReceiptCount:                m.MissingReceiptCount,
		MissingReceiptDocuments:            missingDocs,
		TargetLayout:                       TargetLayout{DBFile: layout.DBFile, ReceiptsDir: layout.ReceiptsDir, ConfigDir: layout.ConfigDir},
		TargetInstallID:                    installID,
		TargetInstallMarkerCorrupt:         snap.installMarkerCorrupt,
		TargetDBPresent:                    snap.hadDB,
		TargetDBSHA256:                     snap.dbSHA256,
		TargetWALSHA256:                    snap.walSHA256,
		TargetJournalSHA256:                snap.journalSHA256,
		ReceiptsDiff:                       recDiff,
		ConfigDiff:                         cfgDiff,
		TargetOriginalsMatchingMissingDocs: missingMatches,
		BlockingReasons:                    blockers,
		RequiredAcknowledgements:           reqAcks,
	}
	digest, err := computeCanonicalPlanDigest(plan)
	if err != nil {
		return RestorePlan{}, err
	}
	plan.PlanDigest = digest
	plan.RestoreAllowed = isRestoreAuthorizedByOptions(plan, opts) == nil
	return plan, nil
}

// isRestoreAuthorizedByOptions enforces B-09:
// - Zero blockers => allowed without extra flags.
// - ANY blocker => EVERY required individual acknowledgement flag MUST be set AND ExpectedPlanDigest MUST match PlanDigest!
// - AllowIncompleteRestore NEVER implicitly grants permission to remove/replace target receipts or config!
func isRestoreAuthorizedByOptions(plan RestorePlan, opts RestoreOptions) error {
	if len(plan.BlockingReasons) == 0 {
		if strings.TrimSpace(opts.ExpectedPlanDigest) != "" && strings.TrimSpace(opts.ExpectedPlanDigest) != plan.PlanDigest {
			return domain.ConflictError("RESTORE_PLAN_DIGEST_MISMATCH",
				fmt.Sprintf("confirmed planDigest %q disagrees with current planDigest %q", opts.ExpectedPlanDigest, plan.PlanDigest))
		}
		return nil
	}

	var missingFlags []string
	for _, ack := range plan.RequiredAcknowledgements {
		switch ack {
		case "AllowIncompleteRestore":
			if !opts.AllowIncompleteRestore {
				missingFlags = append(missingFlags, "--allow-incomplete-bundle")
			}
		case "AllowRemoveTargetReceipts":
			if !opts.AllowRemoveTargetReceipts {
				missingFlags = append(missingFlags, "--allow-remove-target-receipts")
			}
		case "AllowReplaceTargetReceipts":
			if !opts.AllowReplaceTargetReceipts {
				missingFlags = append(missingFlags, "--allow-replace-target-receipts")
			}
		case "AllowRemoveTargetConfig":
			if !opts.AllowRemoveTargetConfig {
				missingFlags = append(missingFlags, "--allow-remove-target-config")
			}
		case "AllowReplaceTargetConfig":
			if !opts.AllowReplaceTargetConfig {
				missingFlags = append(missingFlags, "--allow-replace-target-config")
			}
		case "AllowRepairCorruptInstallMarker":
			if !opts.AllowRepairCorruptInstallMarker {
				missingFlags = append(missingFlags, "--repair-install-marker")
			}
		}
	}
	if len(missingFlags) > 0 {
		return domain.PreconditionError("RESTORE_BLOCKED_CONFIRMATION_REQUIRED",
			fmt.Sprintf("restore blocked (%s); missing required acknowledgements: %s; planDigest=%s; missingReceipts=%v; removedReceipts=%d; replacedReceipts=%d; removedConfig=%d; replacedConfig=%d",
				strings.Join(plan.BlockingReasons, ","),
				strings.Join(missingFlags, ","),
				plan.PlanDigest,
				plan.MissingReceiptDocuments,
				len(plan.ReceiptsDiff.Removed),
				len(plan.ReceiptsDiff.Replaced),
				len(plan.ConfigDiff.Removed),
				len(plan.ConfigDiff.Replaced),
			))
	}
	if strings.TrimSpace(opts.ExpectedPlanDigest) == "" {
		return domain.PreconditionError("RESTORE_PLAN_CONFIRMATION_REQUIRED",
			fmt.Sprintf("overriding restore blockers (%s) requires --confirm-plan %s (ExpectedPlanDigest)",
				strings.Join(plan.BlockingReasons, ","), plan.PlanDigest))
	}
	if strings.TrimSpace(opts.ExpectedPlanDigest) != plan.PlanDigest {
		return domain.ConflictError("RESTORE_PLAN_DIGEST_MISMATCH",
			fmt.Sprintf("confirmed planDigest %q disagrees with current planDigest %q (source or target changed since dry-run)",
				opts.ExpectedPlanDigest, plan.PlanDigest))
	}
	return nil
}
