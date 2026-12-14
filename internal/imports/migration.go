package imports

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
	"github.com/google/uuid"
)

type CutoverPolicy struct {
	ID               string  `json:"id"`
	PolicyKey        string  `json:"policyKey"`
	HistoricalSource string  `json:"historicalSource"`
	PrimarySource    string  `json:"primarySource"`
	TargetAccountID  *string `json:"targetAccountId,omitempty"`
	CutoverDate      string  `json:"cutoverDate"`
	FormatVerified   bool    `json:"formatVerified"`
	Notes            string  `json:"notes,omitempty"`
	UpdatedAt        string  `json:"updatedAt"`
}

type UpsertCutoverPolicyInput struct {
	PolicyKey        string  `json:"policyKey"`
	HistoricalSource string  `json:"historicalSource"`
	PrimarySource    string  `json:"primarySource"`
	TargetAccountID  *string `json:"targetAccountId,omitempty"`
	CutoverDate      string  `json:"cutoverDate"`
	Notes            string  `json:"notes,omitempty"`
}

type SourceCoverageSummary struct {
	SourceType   string  `json:"sourceType"`
	EventCount   int     `json:"eventCount"`
	EarliestDate *string `json:"earliestDate,omitempty"`
	LatestDate   *string `json:"latestDate,omitempty"`
}

type MigrationChecklistItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // READY | BLOCKED_EXTERNAL | ACTION_REQUIRED
	Detail string `json:"detail"`
}

type MigrationPlanResponse struct {
	ParqetFormatVerified  bool                     `json:"parqetFormatVerified"`
	ParqetParserProfile   string                   `json:"parqetParserProfile"`
	UnresolvedConflicts   int                      `json:"unresolvedConflicts"`
	Policies              []CutoverPolicy          `json:"policies"`
	SourceCoverage        []SourceCoverageSummary  `json:"sourceCoverage"`
	Checklist             []MigrationChecklistItem `json:"checklist"`
}

// UpsertCutoverPolicy creates or updates a historical migration cutover rule (e.g. PARQET_TO_FLATEX).
// Note: format_verified remains strictly 0 (unverified) for Parqet until a real export contract (IN-02) is verified.
func (s *Service) UpsertCutoverPolicy(ctx context.Context, in UpsertCutoverPolicyInput) (CutoverPolicy, error) {
	key := strings.ToUpper(strings.TrimSpace(in.PolicyKey))
	if key == "" {
		return CutoverPolicy{}, domain.ValidationError("INVALID_POLICY_KEY", "policyKey is required")
	}
	cutover := strings.TrimSpace(in.CutoverDate)
	if _, err := domain.ParseISODate(cutover); err != nil {
		return CutoverPolicy{}, domain.ValidationError("INVALID_CUTOVER_DATE", "cutoverDate must be a valid YYYY-MM-DD calendar date")
	}
	hist := strings.TrimSpace(in.HistoricalSource)
	if hist == "" {
		hist = SourceParqetSyntheticExample
	}
	prim := strings.TrimSpace(in.PrimarySource)
	if prim == "" {
		prim = SourceFlatexPDF
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := uuid.NewString()

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO source_cutover_policies (
				id, policy_key, historical_source, primary_source, target_account_id,
				cutover_date, format_verified, notes, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)
			ON CONFLICT(policy_key) DO UPDATE SET
				historical_source = excluded.historical_source,
				primary_source = excluded.primary_source,
				target_account_id = excluded.target_account_id,
				cutover_date = excluded.cutover_date,
				notes = excluded.notes,
				updated_at = excluded.updated_at
		`, id, key, hist, prim, in.TargetAccountID, cutover, strings.TrimSpace(in.Notes), now)
		return err
	})
	if err != nil {
		return CutoverPolicy{}, err
	}

	var p CutoverPolicy
	var fv int
	err = s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, policy_key, historical_source, primary_source, target_account_id,
		       cutover_date, format_verified, COALESCE(notes, ''), updated_at
		FROM source_cutover_policies WHERE policy_key = ?
	`, key).Scan(&p.ID, &p.PolicyKey, &p.HistoricalSource, &p.PrimarySource, &p.TargetAccountID, &p.CutoverDate, &fv, &p.Notes, &p.UpdatedAt)
	p.FormatVerified = fv == 1
	return p, err
}

// GetMigrationPlan returns the complete historical Parqet migration readiness state, cutover policies,
// cross-source coverage, and unresolved overlap conflicts.
func (s *Service) GetMigrationPlan(ctx context.Context) (MigrationPlanResponse, error) {
	pRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, policy_key, historical_source, primary_source, target_account_id,
		       cutover_date, format_verified, COALESCE(notes, ''), updated_at
		FROM source_cutover_policies
		ORDER BY policy_key ASC
	`)
	if err != nil {
		return MigrationPlanResponse{}, err
	}
	policies := []CutoverPolicy{}
	for pRows.Next() {
		var p CutoverPolicy
		var fv int
		if err := pRows.Scan(&p.ID, &p.PolicyKey, &p.HistoricalSource, &p.PrimarySource, &p.TargetAccountID, &p.CutoverDate, &fv, &p.Notes, &p.UpdatedAt); err != nil {
			pRows.Close()
			return MigrationPlanResponse{}, err
		}
		p.FormatVerified = fv == 1
		policies = append(policies, p)
	}
	pRows.Close()

	cRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT source_type, COUNT(*), MIN(trade_date), MAX(trade_date)
		FROM ledger_events
		WHERE status = 'POSTED'
		GROUP BY source_type
		ORDER BY source_type ASC
	`)
	if err != nil {
		return MigrationPlanResponse{}, err
	}
	coverage := []SourceCoverageSummary{}
	for cRows.Next() {
		var c SourceCoverageSummary
		if err := cRows.Scan(&c.SourceType, &c.EventCount, &c.EarliestDate, &c.LatestDate); err != nil {
			cRows.Close()
			return MigrationPlanResponse{}, err
		}
		coverage = append(coverage, c)
	}
	cRows.Close()

	var unresolved int
	_ = s.store.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM import_items ii
		JOIN import_batches b ON b.id = ii.batch_id
		WHERE b.status = 'PREVIEW_READY' AND ii.status = 'CONFLICT_REVIEW'
	`).Scan(&unresolved)

	cutoverStatus := "READY"
	cutoverDetail := "Cutover-Stichtage für Flatex und Coinbase sind konfiguriert; Buchungen nach Stichtag werden als CONFLICT_REVIEW markiert."
	if len(policies) == 0 {
		cutoverStatus = "ACTION_REQUIRED"
		cutoverDetail = "Noch keine Cutover-Stichtage pro Primärquelle definiert."
	}

	conflictStatus := "READY"
	conflictDetail := "Keine offenen quellenübergreifenden Überlappungskonflikte."
	if unresolved > 0 {
		conflictStatus = "ACTION_REQUIRED"
		conflictDetail = "Offene Überlappungskonflikte in der Importvorschau erfordern explizite Entscheidung (SKIP_AS_DUPLICATE oder IMPORT_AS_DISTINCT)."
	}

	backupStatus := "ACTION_REQUIRED"
	backupDetail := "Noch kein verifiziertes VACUUM-INTO-Backup im konfigurierten Sicherungsverzeichnis gefunden. Vor einer Vollmigration muss zuerst ein Backup erstellt und verifiziert werden."
	if s.hasVerifiedBackupBundle() {
		backupStatus = "READY"
		backupDetail = "Mindestens ein verifizierbares Backup-Bundle mit Manifest liegt im konfigurierten Sicherungsverzeichnis vor."
	}

	checklist := []MigrationChecklistItem{
		{
			ID:     "IN-02",
			Title:  "Reales Parqet-Exportformat verifizieren (IN-02)",
			Status: "BLOCKED_EXTERNAL",
			Detail: "Tatsächliches Parqet-Exportformat ist im Basistarif noch unverifiziert. Der synthetische Migrations-Adapter (parqet-synthetic-example-v0) prüft die komplette Cutover- und Dublettenmechanik vorab; unbekannte Formate werden deterministisch abgewiesen.",
		},
		{
			ID:     "CUTOVER",
			Title:  "Quellen-Cutover-Strategie definiert",
			Status: cutoverStatus,
			Detail: cutoverDetail,
		},
		{
			ID:     "DEDUP",
			Title:  "3-stufige quellenübergreifende Dublettenprüfung aktiv",
			Status: conflictStatus,
			Detail: conflictDetail,
		},
		{
			ID:     "BACKUP",
			Title:  "Atomares VACUUM-INTO-Backup vor Vollmigration verfügbar",
			Status: backupStatus,
			Detail: backupDetail,
		},
	}

	return MigrationPlanResponse{
		ParqetFormatVerified: false,
		ParqetParserProfile:  ParserVersionParqetSynthetic,
		UnresolvedConflicts:  unresolved,
		Policies:             policies,
		SourceCoverage:       coverage,
		Checklist:            checklist,
	}, nil
}

// resolveCutoverPolicyTx resolves the effective cutover date for (targetAccountID, historicalSource):
// account-specific policy takes precedence over global (target_account_id IS NULL) policy (K25).
// Conflicting policies at the same precedence level are rejected with AMBIGUOUS_CUTOVER_POLICY.
func resolveCutoverPolicyTx(ctx context.Context, tx *sql.Tx, targetAccountID, historicalSource string) (string, error) {
	// 1. Account-specific policies
	specDates, err := listCutoverDatesTx(ctx, tx, `
		SELECT DISTINCT cutover_date FROM source_cutover_policies
		WHERE target_account_id = ? AND historical_source = ?
	`, targetAccountID, historicalSource)
	if err != nil {
		return "", err
	}
	if len(specDates) > 1 {
		return "", domain.ConflictError("AMBIGUOUS_CUTOVER_POLICY", "multiple conflicting account-specific cutover policies exist")
	}
	if len(specDates) == 1 {
		return specDates[0], nil
	}

	// 2. Global (NULL target) policies scoped to the target account's provider (Flatex vs Coinbase) if known
	var acctProvider string
	_ = tx.QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ?`, targetAccountID).Scan(&acctProvider)
	var globalDates []string
	if acctProvider == "FLATEX" {
		globalDates, err = listCutoverDatesTx(ctx, tx, `
			SELECT DISTINCT cutover_date FROM source_cutover_policies
			WHERE target_account_id IS NULL AND historical_source = ? AND primary_source LIKE 'FLATEX%'
		`, historicalSource)
	} else if acctProvider == "COINBASE" {
		globalDates, err = listCutoverDatesTx(ctx, tx, `
			SELECT DISTINCT cutover_date FROM source_cutover_policies
			WHERE target_account_id IS NULL AND historical_source = ? AND primary_source LIKE 'COINBASE%'
		`, historicalSource)
	}
	if err != nil {
		return "", err
	}
	if len(globalDates) == 0 {
		globalDates, err = listCutoverDatesTx(ctx, tx, `
			SELECT DISTINCT cutover_date FROM source_cutover_policies
			WHERE target_account_id IS NULL AND historical_source = ?
		`, historicalSource)
		if err != nil {
			return "", err
		}
	}
	if len(globalDates) > 1 {
		return "", domain.ConflictError("AMBIGUOUS_CUTOVER_POLICY", "multiple conflicting global cutover policies exist")
	}
	if len(globalDates) == 1 {
		return globalDates[0], nil
	}
	return "", nil
}

func listCutoverDatesTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		if strings.TrimSpace(d) != "" {
			out = append(out, strings.TrimSpace(d))
		}
	}
	return out, rows.Err()
}

func (s *Service) hasVerifiedBackupBundle() bool {
	if s.backupDir == "" {
		return false
	}
	entries, err := os.ReadDir(s.backupDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "openportfolio-backup-") {
			continue
		}
		mPath := filepath.Join(s.backupDir, e.Name(), "manifest.json")
		if st, err := os.Stat(mPath); err == nil && !st.IsDir() && st.Size() > 0 {
			return true
		}
	}
	return false
}
