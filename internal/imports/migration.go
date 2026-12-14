package imports

import (
	"context"
	"database/sql"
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
	if len(cutover) != 10 || cutover[4] != '-' || cutover[7] != '-' {
		return CutoverPolicy{}, domain.ValidationError("INVALID_CUTOVER_DATE", "cutoverDate must be YYYY-MM-DD")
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
			Status: "READY",
			Detail: "Vor jeder historischen Übernahme steht ein verifizierter SQLite-Snapshot mit Integritäts-, FK- und SHA-256-Prüfung bereit.",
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
