package backup

import (
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

const txMarkerSchemaVersion = 3

// PrevGenerationManifest captures the complete checksummed snapshot of the active generation before swap.
type PrevGenerationManifest struct {
	HadDB               bool              `json:"hadDb"`
	DBSHA256            string            `json:"dbSha256,omitempty"`
	HadWAL              bool              `json:"hadWal"`
	WALSHA256           string            `json:"walSha256,omitempty"`
	HadJournal          bool              `json:"hadJournal"`
	JournalSHA256       string            `json:"journalSha256,omitempty"`
	SQLiteHealth        SQLiteHealth      `json:"sqliteHealth,omitempty"`
	LedgerEventCount    int               `json:"ledgerEventCount"`
	InputRevision       int64             `json:"inputRevision"`
	MigrationCount      int               `json:"migrationCount"`
	MaxMigrationVersion int               `json:"maxMigrationVersion"`
	HadReceiptsDir      bool              `json:"hadReceiptsDir"`
	ReceiptFiles        map[string]string `json:"receiptFiles,omitempty"`
	HadConfigDir        bool              `json:"hadConfigDir"`
	ConfigFiles         map[string]string `json:"configFiles,omitempty"`
}

// NewGenerationManifest captures the verified staged backup generation.
type NewGenerationManifest struct {
	DBSHA256                string            `json:"dbSha256"`
	LedgerEventCount        int               `json:"ledgerEventCount"`
	InputRevision           int64             `json:"inputRevision"`
	MigrationCount          int               `json:"migrationCount"`
	MaxMigrationVersion     int               `json:"maxMigrationVersion"`
	HasReceiptsDir          bool              `json:"hasReceiptsDir"`
	ReceiptFiles            map[string]string `json:"receiptFiles,omitempty"`
	HasConfigDir            bool              `json:"hasConfigDir"`
	ConfigFiles             map[string]string `json:"configFiles,omitempty"`
	BundleManifestSHA256    string            `json:"bundleManifestSha256"`
	BundleComplete          bool              `json:"bundleComplete"`
	MissingReceiptDocuments []string          `json:"missingReceiptDocuments,omitempty"`
}

// ActiveGenerationEvidence makes 02-done.json completely self-contained even after 01-applying.json
// is deleted during Reverse-Order-Cleanup (B-06, D-02).
type ActiveGenerationEvidence struct {
	DBSHA256            string            `json:"dbSha256,omitempty"`
	WALSHA256           string            `json:"walSha256,omitempty"`
	JournalSHA256       string            `json:"journalSha256,omitempty"`
	MinLedgerEventCount int               `json:"minLedgerEventCount"`
	MinInputRevision    int64             `json:"minInputRevision"`
	MigrationCount      int               `json:"migrationCount"`
	MaxMigrationVersion int               `json:"maxMigrationVersion"`
	ExpectReceiptsDir   bool              `json:"expectReceiptsDir"`
	ReceiptFiles        map[string]string `json:"receiptFiles,omitempty"` // non-temp committed receipts
	ExpectConfigDir     bool              `json:"expectConfigDir"`
	ConfigFiles         map[string]string `json:"configFiles,omitempty"` // full hashes for Case 3 forensic verification
	ConfigFileCount     int               `json:"configFileCount"`
}

// ApplyingMarker is Write-Once Marker 1 (01-applying.json), created inside .restore-prep-<opID>/
// and published atomically with the directory rename to .restore-tx-<opID>/.
type ApplyingMarker struct {
	SchemaVersion int                    `json:"schemaVersion"`
	OpID          string                 `json:"opId"`
	State         string                 `json:"state"` // "APPLYING"
	Layout        TargetLayout           `json:"layout"`
	PlanDigest    string                 `json:"planDigest"`
	PrevInstallID string                 `json:"prevInstallId"` // "" if fresh
	Prev          PrevGenerationManifest `json:"prev"`
	New           NewGenerationManifest  `json:"new"`
	CreatedAtUTC  string                 `json:"createdAtUtc"`
}

// DoneMarker is Write-Once Marker 2 (02-done.json), self-contained and published ONLY after
// complete active generation verification (B-06, D-02).
type DoneMarker struct {
	SchemaVersion        int                      `json:"schemaVersion"`
	OpID                 string                   `json:"opId"`
	State                string                   `json:"state"`   // "DONE"
	Outcome              string                   `json:"outcome"` // "COMMITTED" | "ROLLED_BACK"
	PreExistingDBCorrupt bool                     `json:"preExistingDbCorrupt"`
	Layout               TargetLayout             `json:"layout"`
	PrevInstallID        string                   `json:"prevInstallId"`
	InstallID            string                   `json:"installId,omitempty"`
	ExpectActiveDB       bool                     `json:"expectActiveDb"`
	ActiveEvidence       ActiveGenerationEvidence `json:"activeEvidence"`
	CompletedAtUTC       string                   `json:"completedAtUtc"`
}

func validateApplyingMarker(m ApplyingMarker, expectedOpID string, expectedLayout TargetLayout) error {
	if m.SchemaVersion != txMarkerSchemaVersion {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("unsupported applying marker schemaVersion %d", m.SchemaVersion))
	}
	if err := ValidateOpID(m.OpID); err != nil || m.OpID != expectedOpID {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker opId mismatch")
	}
	if m.State != "APPLYING" {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("invalid applying marker state %q", m.State))
	}
	if err := ValidateTargetLayoutNames(m.Layout); err != nil {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("invalid applying marker layout: %v", err))
	}
	if !m.Layout.Equal(expectedLayout) {
		return domain.ConflictError("TX_LAYOUT_MISMATCH",
			fmt.Sprintf("tx applying marker layout (%s/%s/%s) disagrees with configured layout (%s/%s/%s)",
				m.Layout.DBFile, m.Layout.ReceiptsDir, m.Layout.ConfigDir,
				expectedLayout.DBFile, expectedLayout.ReceiptsDir, expectedLayout.ConfigDir))
	}
	if !ValidateLowerHex64(m.PlanDigest) {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid planDigest in applying marker")
	}
	if m.PrevInstallID != "" {
		if err := ValidateOpID(m.PrevInstallID); err != nil {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid prevInstallId in applying marker")
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAtUTC); err != nil {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid createdAtUtc in applying marker")
	}
	// D-07 invariant: (hadWal || hadJournal) => hadDb
	if !m.Prev.HadDB && (m.Prev.HadWAL || m.Prev.HadJournal || m.Prev.DBSHA256 != "" || m.Prev.WALSHA256 != "" || m.Prev.JournalSHA256 != "") {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker prev claims sidecars or db hash without hadDb")
	}
	if m.Prev.HadDB {
		if !ValidateLowerHex64(m.Prev.DBSHA256) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker prev missing valid dbSha256")
		}
		if m.Prev.SQLiteHealth != SQLiteHealthHealthy && m.Prev.SQLiteHealth != SQLiteHealthCorrupt {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", fmt.Sprintf("invalid prev sqliteHealth %q", m.Prev.SQLiteHealth))
		}
		if m.Prev.HadWAL && !ValidateLowerHex64(m.Prev.WALSHA256) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker prev missing valid walSha256")
		}
		if m.Prev.HadJournal && !ValidateLowerHex64(m.Prev.JournalSHA256) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker prev missing valid journalSha256")
		}
	}
	if !ValidateLowerHex64(m.New.DBSHA256) || !ValidateLowerHex64(m.New.BundleManifestSHA256) {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "applying marker new missing valid hashes")
	}
	for rel, h := range m.Prev.ReceiptFiles {
		if _, err := validateSafeRelativePath(rel, "prev.receiptFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid prev.receiptFiles entry")
		}
	}
	for rel, h := range m.Prev.ConfigFiles {
		if _, err := validateSafeRelativePath(rel, "prev.configFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid prev.configFiles entry")
		}
	}
	for rel, h := range m.New.ReceiptFiles {
		if _, err := validateSafeRelativePath(rel, "new.receiptFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid new.receiptFiles entry")
		}
	}
	for rel, h := range m.New.ConfigFiles {
		if _, err := validateSafeRelativePath(rel, "new.configFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "invalid new.configFiles entry")
		}
	}
	return nil
}

func validateDoneMarker(m DoneMarker, expectedOpID string, expectedLayout TargetLayout) error {
	if m.SchemaVersion != txMarkerSchemaVersion {
		return domain.ValidationError("CORRUPT_DONE_MARKER", fmt.Sprintf("unsupported done marker schemaVersion %d", m.SchemaVersion))
	}
	if err := ValidateOpID(m.OpID); err != nil || m.OpID != expectedOpID {
		return domain.ValidationError("CORRUPT_DONE_MARKER", "done marker opId mismatch")
	}
	if m.State != "DONE" {
		return domain.ValidationError("CORRUPT_DONE_MARKER", fmt.Sprintf("invalid done marker state %q", m.State))
	}
	if m.Outcome != "COMMITTED" && m.Outcome != "ROLLED_BACK" {
		return domain.ValidationError("CORRUPT_DONE_MARKER", fmt.Sprintf("invalid done marker outcome %q", m.Outcome))
	}
	if err := ValidateTargetLayoutNames(m.Layout); err != nil {
		return domain.ValidationError("CORRUPT_DONE_MARKER", fmt.Sprintf("invalid done marker layout: %v", err))
	}
	if !m.Layout.Equal(expectedLayout) {
		return domain.ConflictError("TX_LAYOUT_MISMATCH",
			fmt.Sprintf("tx done marker layout (%s/%s/%s) disagrees with configured layout (%s/%s/%s)",
				m.Layout.DBFile, m.Layout.ReceiptsDir, m.Layout.ConfigDir,
				expectedLayout.DBFile, expectedLayout.ReceiptsDir, expectedLayout.ConfigDir))
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CompletedAtUTC); err != nil {
		return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid completedAtUtc in done marker")
	}
	if m.PrevInstallID != "" {
		if err := ValidateOpID(m.PrevInstallID); err != nil {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid prevInstallId in done marker")
		}
	}
	if m.InstallID != "" {
		if err := ValidateOpID(m.InstallID); err != nil {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid installId in done marker")
		}
	}

	// D-02 Invariant 5 & 7:
	// COMMITTED => expectActiveDb == true && !preExistingDbCorrupt && empty WAL/Journal hashes (L-21d: enforced even when 01 is gone!)
	if m.Outcome == "COMMITTED" {
		if !m.ExpectActiveDB || m.PreExistingDBCorrupt {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "COMMITTED done marker must have expectActiveDb=true and preExistingDbCorrupt=false")
		}
		if m.ActiveEvidence.WALSHA256 != "" || m.ActiveEvidence.JournalSHA256 != "" {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "COMMITTED done marker must not declare WAL or journal hashes")
		}
	}
	// preExistingDbCorrupt => outcome == ROLLED_BACK && expectActiveDb == true
	if m.PreExistingDBCorrupt && (m.Outcome != "ROLLED_BACK" || !m.ExpectActiveDB) {
		return domain.ValidationError("CORRUPT_DONE_MARKER", "preExistingDbCorrupt=true requires outcome=ROLLED_BACK and expectActiveDb=true")
	}

	// D-02 Invariant 8:
	ev := m.ActiveEvidence
	if !m.ExpectActiveDB {
		if ev.DBSHA256 != "" || ev.WALSHA256 != "" || ev.JournalSHA256 != "" ||
			ev.MinLedgerEventCount != 0 || ev.MinInputRevision != 0 || ev.MigrationCount != 0 || ev.MaxMigrationVersion != 0 {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "expectActiveDb=false must have empty DB hashes and zero DB counters")
		}
	} else {
		if !ValidateLowerHex64(ev.DBSHA256) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "expectActiveDb=true requires valid activeEvidence.dbSha256")
		}
		if ev.WALSHA256 != "" && !ValidateLowerHex64(ev.WALSHA256) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid activeEvidence.walSha256")
		}
		if ev.JournalSHA256 != "" && !ValidateLowerHex64(ev.JournalSHA256) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid activeEvidence.journalSha256")
		}
		if !m.PreExistingDBCorrupt && (ev.MigrationCount <= 0 || ev.MaxMigrationVersion <= 0 || ev.MinLedgerEventCount < 0 || ev.MinInputRevision < 0) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "healthy expectActiveDb=true requires positive migration metadata")
		}
	}
	if ev.ConfigFileCount != len(ev.ConfigFiles) {
		return domain.ValidationError("CORRUPT_DONE_MARKER", "activeEvidence.configFileCount disagrees with configFiles map")
	}
	for rel, h := range ev.ReceiptFiles {
		if _, err := validateSafeRelativePath(rel, "activeEvidence.receiptFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid activeEvidence.receiptFiles entry")
		}
	}
	for rel, h := range ev.ConfigFiles {
		if _, err := validateSafeRelativePath(rel, "activeEvidence.configFiles"); err != nil || !ValidateLowerHex64(h) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "invalid activeEvidence.configFiles entry")
		}
	}
	return nil
}

// crossCheckApplyingAndDone enforces all D-02 invariants when both 01-applying.json and 02-done.json exist.
func crossCheckApplyingAndDone(a ApplyingMarker, d DoneMarker) error {
	if a.OpID != d.OpID || !a.Layout.Equal(d.Layout) || a.PrevInstallID != d.PrevInstallID {
		return domain.ValidationError("CORRUPT_RESTORE_JOURNAL", "01-applying.json and 02-done.json disagree on opId, layout, or prevInstallId")
	}
	switch d.Outcome {
	case "COMMITTED":
		if !d.ExpectActiveDB || d.PreExistingDBCorrupt {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "COMMITTED contradicts expectActiveDb/preExistingDbCorrupt")
		}
		if d.ActiveEvidence.WALSHA256 != "" || d.ActiveEvidence.JournalSHA256 != "" {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "COMMITTED done marker must not declare WAL or journal hashes")
		}
		if d.ActiveEvidence.ExpectReceiptsDir != a.New.HasReceiptsDir ||
			d.ActiveEvidence.ExpectConfigDir != a.New.HasConfigDir ||
			d.ActiveEvidence.ConfigFileCount != len(a.New.ConfigFiles) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json COMMITTED directory expectations disagree with 01-applying.json")
		}
		if d.ActiveEvidence.DBSHA256 != a.New.DBSHA256 ||
			d.ActiveEvidence.MinLedgerEventCount != a.New.LedgerEventCount ||
			d.ActiveEvidence.MinInputRevision != a.New.InputRevision ||
			d.ActiveEvidence.MigrationCount != a.New.MigrationCount ||
			d.ActiveEvidence.MaxMigrationVersion != a.New.MaxMigrationVersion {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json COMMITTED evidence disagrees with 01-applying.json new manifest")
		}
		if !mapsEqualString(d.ActiveEvidence.ReceiptFiles, filterNonTempFiles(a.New.ReceiptFiles)) ||
			!mapsEqualString(d.ActiveEvidence.ConfigFiles, a.New.ConfigFiles) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json COMMITTED receipt/config evidence disagrees with 01-applying.json")
		}
	case "ROLLED_BACK":
		if d.ExpectActiveDB != a.Prev.HadDB {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json ROLLED_BACK expectActiveDb disagrees with 01-applying.json prev.hadDb")
		}
		wantCorrupt := a.Prev.HadDB && a.Prev.SQLiteHealth == SQLiteHealthCorrupt
		if d.PreExistingDBCorrupt != wantCorrupt {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json preExistingDbCorrupt disagrees with 01-applying.json prev.sqliteHealth")
		}
		if d.ActiveEvidence.DBSHA256 != a.Prev.DBSHA256 ||
			d.ActiveEvidence.WALSHA256 != a.Prev.WALSHA256 ||
			d.ActiveEvidence.JournalSHA256 != a.Prev.JournalSHA256 {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json ROLLED_BACK SQLite hashes disagree with 01-applying.json prev")
		}
		if !wantCorrupt && d.ExpectActiveDB {
			if d.ActiveEvidence.MinLedgerEventCount != a.Prev.LedgerEventCount ||
				d.ActiveEvidence.MinInputRevision != a.Prev.InputRevision ||
				d.ActiveEvidence.MigrationCount != a.Prev.MigrationCount ||
				d.ActiveEvidence.MaxMigrationVersion != a.Prev.MaxMigrationVersion {
				return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json ROLLED_BACK DB counters disagree with 01-applying.json prev")
			}
		}
		if !mapsEqualString(d.ActiveEvidence.ReceiptFiles, filterNonTempFiles(a.Prev.ReceiptFiles)) ||
			!mapsEqualString(d.ActiveEvidence.ConfigFiles, a.Prev.ConfigFiles) {
			return domain.ValidationError("CORRUPT_DONE_MARKER", "02-done.json ROLLED_BACK receipt/config evidence disagrees with 01-applying.json prev")
		}
	}
	return nil
}

// isAllowedTXEntry enforces strict whitelist for .restore-tx-<opID>/ entries (B-15, P11).
// Unknown entries are NEVER blindly deleted.
func isAllowedTXEntry(name string) bool {
	switch name {
	case applyingMarkerFilename, doneMarkerFilename, "prev", "new":
		return true
	}
	if strings.HasPrefix(name, "discard-") || strings.HasPrefix(name, "verify-") {
		return true
	}
	if strings.HasSuffix(name, ".tmp") {
		return true
	}
	return false
}

func filterNonTempFiles(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for rel, h := range in {
		base := rel
		if idx := strings.LastIndexByte(rel, '/'); idx >= 0 {
			base = rel[idx+1:]
		}
		if strings.HasPrefix(base, ".") && strings.HasSuffix(base, ".tmp") {
			continue
		}
		out[rel] = h
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mapsEqualString(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}
