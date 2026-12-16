package account

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

type Provider string

const (
	ProviderFlatex   Provider = "FLATEX"
	ProviderCoinbase Provider = "COINBASE"
	ProviderManual   Provider = "MANUAL"
)

type AccountType string

const (
	AccountTypeDepot          AccountType = "DEPOT"
	AccountTypeCrypto         AccountType = "CRYPTO"
	AccountTypeCash           AccountType = "CASH"
	AccountTypeCreditFacility AccountType = "CREDIT_FACILITY"
)

type AssetClass string

const (
	AssetClassETF            AssetClass = "ETF"
	AssetClassEquity         AssetClass = "EQUITY"
	AssetClassETC            AssetClass = "ETC"
	AssetClassBond           AssetClass = "BOND"
	AssetClassCrypto         AssetClass = "CRYPTO"
	AssetClassCashEquivalent AssetClass = "CASH_EQUIVALENT"
	AssetClassOther          AssetClass = "OTHER"
)

type Portfolio struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	BaseCurrency string   `json:"baseCurrency"`
	Archived     bool     `json:"archived"`
	Version      int64    `json:"version"`
	AccountIDs   []string `json:"accountIds"`
	CreatedAt    string   `json:"createdAt"`
	UpdatedAt    string   `json:"updatedAt"`
}

type Account struct {
	ID                 string      `json:"id"`
	Name               string      `json:"name"`
	Provider           Provider    `json:"provider"`
	AccountType        AccountType `json:"accountType"`
	ExternalID         *string     `json:"externalId,omitempty"`
	Currency           string      `json:"currency"`
	CollateralEligible bool        `json:"collateralEligible"`
	OpenedOn           *string     `json:"openedOn,omitempty"`
	Archived           bool        `json:"archived"`
	Version            int64       `json:"version"`
	CreatedAt          string      `json:"createdAt"`
	UpdatedAt          string      `json:"updatedAt"`
}

type SavedView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	FilterJSON *string  `json:"filterJson,omitempty"`
	AccountIDs []string `json:"accountIds"`
	Version    int64    `json:"version"`
	CreatedAt  string   `json:"createdAt"`
	UpdatedAt  string   `json:"updatedAt"`
}

type Instrument struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	AssetClass    AssetClass `json:"assetClass"`
	ISIN          *string    `json:"isin,omitempty"`
	WKN           *string    `json:"wkn,omitempty"`
	CryptoNetwork *string    `json:"cryptoNetwork,omitempty"`
	CryptoAssetID *string    `json:"cryptoAssetId,omitempty"`
	QuantityScale int        `json:"quantityScale"`
	CreatedAt     string     `json:"createdAt"`
}

type CreditFacility struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	CreditAccountID      string   `json:"creditAccountId"`
	Provider             Provider `json:"provider"`
	ContractCurrency     string   `json:"contractCurrency"`
	CreditLimit          string   `json:"creditLimit"`
	RuleVersion          string   `json:"ruleVersion"`
	CollateralAccountIDs []string `json:"collateralAccountIds"`
	Version              int64    `json:"version"`
	CreatedAt            string   `json:"createdAt"`
	UpdatedAt            string   `json:"updatedAt"`
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

type CreateAccountInput struct {
	Name               string      `json:"name"`
	Provider           Provider    `json:"provider"`
	AccountType        AccountType `json:"accountType"`
	ExternalID         *string     `json:"externalId,omitempty"`
	Currency           string      `json:"currency"`
	CollateralEligible bool        `json:"collateralEligible"`
	OpenedOn           *string     `json:"openedOn,omitempty"`
}

func (s *Service) CreateAccount(ctx context.Context, in CreateAccountInput) (Account, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Account{}, domain.ValidationError("INVALID_ACCOUNT_NAME", "account name is required")
	}
	ccy := strings.ToUpper(strings.TrimSpace(in.Currency))
	if len(ccy) != 3 {
		return Account{}, domain.ValidationError("INVALID_CURRENCY", "currency must be a 3-letter ISO code")
	}
	if in.Provider != ProviderFlatex && in.Provider != ProviderCoinbase && in.Provider != ProviderManual {
		return Account{}, domain.ValidationError("INVALID_PROVIDER", "provider must be FLATEX, COINBASE, or MANUAL")
	}
	if in.AccountType != AccountTypeDepot && in.AccountType != AccountTypeCrypto &&
		in.AccountType != AccountTypeCash && in.AccountType != AccountTypeCreditFacility {
		return Account{}, domain.ValidationError("INVALID_ACCOUNT_TYPE", "invalid accountType")
	}
	// Domain rule (also enforced by SQLite CHECK constraints): Coinbase can NEVER be collateral-eligible.
	if in.Provider == ProviderCoinbase && in.CollateralEligible {
		return Account{}, domain.ValidationError("COINBASE_COLLATERAL_FORBIDDEN", "Coinbase accounts and cash can never be eligible as Flatex credit collateral")
	}
	if (in.AccountType == AccountTypeCrypto || in.AccountType == AccountTypeCreditFacility) && in.CollateralEligible {
		return Account{}, domain.ValidationError("ACCOUNT_TYPE_COLLATERAL_FORBIDDEN", "CRYPTO and CREDIT_FACILITY accounts cannot be collateral-eligible")
	}

	if in.OpenedOn != nil && strings.TrimSpace(*in.OpenedOn) != "" {
		tOpened, err := domain.ParseISODate(*in.OpenedOn)
		if err != nil {
			return Account{}, err
		}
		normOpened := tOpened.Format("2006-01-02")
		in.OpenedOn = &normOpened
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	acct := Account{
		ID:                 uuid.NewString(),
		Name:               name,
		Provider:           in.Provider,
		AccountType:        in.AccountType,
		ExternalID:         in.ExternalID,
		Currency:           ccy,
		CollateralEligible: in.CollateralEligible,
		OpenedOn:           in.OpenedOn,
		Archived:           false,
		Version:            0,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO accounts (id, name, provider, account_type, external_id, currency, collateral_eligible, opened_on, archived, version, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?)
		`, acct.ID, acct.Name, string(acct.Provider), string(acct.AccountType), acct.ExternalID, acct.Currency, boolToInt(acct.CollateralEligible), acct.OpenedOn, acct.CreatedAt, acct.UpdatedAt)
		if err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return Account{}, fmt.Errorf("create account: %w", err)
	}
	return acct, nil
}

func (s *Service) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, provider, account_type, external_id, currency, collateral_eligible, opened_on, archived, version, created_at, updated_at
		FROM accounts
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) GetAccount(ctx context.Context, id string) (Account, error) {
	row := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, provider, account_type, external_id, currency, collateral_eligible, opened_on, archived, version, created_at, updated_at
		FROM accounts WHERE id = ?
	`, id)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, domain.NotFoundError("ACCOUNT_NOT_FOUND", "account not found")
	}
	return a, err
}

type CreatePortfolioInput struct {
	Name         string   `json:"name"`
	BaseCurrency string   `json:"baseCurrency"`
	AccountIDs   []string `json:"accountIds"`
}

func (s *Service) CreatePortfolio(ctx context.Context, in CreatePortfolioInput) (Portfolio, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Portfolio{}, domain.ValidationError("INVALID_PORTFOLIO_NAME", "portfolio name is required")
	}
	ccy := strings.ToUpper(strings.TrimSpace(in.BaseCurrency))
	if ccy == "" {
		ccy = "EUR"
	}
	if len(ccy) != 3 {
		return Portfolio{}, domain.ValidationError("INVALID_CURRENCY", "baseCurrency must be 3-letter ISO code")
	}
	uniqueIDs := dedupeStrings(in.AccountIDs)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	today := time.Now().UTC().Format("2006-01-02")

	p := Portfolio{
		ID:           uuid.NewString(),
		Name:         name,
		BaseCurrency: ccy,
		Archived:     false,
		Version:      0,
		AccountIDs:   uniqueIDs,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO portfolios (id, name, base_currency, archived, version, created_at, updated_at)
			VALUES (?, ?, ?, 0, 0, ?, ?)
		`, p.ID, p.Name, p.BaseCurrency, p.CreatedAt, p.UpdatedAt); err != nil {
			return err
		}
		for _, acctID := range uniqueIDs {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO portfolio_accounts (portfolio_id, account_id, valid_from)
				VALUES (?, ?, ?)
			`, p.ID, acctID, today); err != nil {
				return domain.ValidationError("INVALID_ACCOUNT_REFERENCE", "referenced account does not exist")
			}
		}
		_, err := db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return Portfolio{}, err
	}
	return p, nil
}

func (s *Service) ListPortfolios(ctx context.Context) ([]Portfolio, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, base_currency, archived, version, created_at, updated_at
		FROM portfolios ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Portfolio
	for rows.Next() {
		var p Portfolio
		var archived int
		if err := rows.Scan(&p.ID, &p.Name, &p.BaseCurrency, &archived, &p.Version, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Archived = archived == 1
		ids, err := s.listPortfolioAccountIDs(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		p.AccountIDs = ids
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) listPortfolioAccountIDs(ctx context.Context, portfolioID string) ([]string, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT account_id FROM portfolio_accounts WHERE portfolio_id = ? ORDER BY account_id ASC
	`, portfolioID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type UpdatePortfolioInput struct {
	Name       *string  `json:"name,omitempty"`
	Archived   *bool    `json:"archived,omitempty"`
	AccountIDs []string `json:"accountIds,omitempty"`
}

func (s *Service) UpdatePortfolio(ctx context.Context, id string, expectedVersion int64, in UpdatePortfolioInput) (Portfolio, error) {
	var updated Portfolio
	now := time.Now().UTC().Format(time.RFC3339Nano)
	today := time.Now().UTC().Format("2006-01-02")

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var cur Portfolio
		var archived int
		err := tx.QueryRowContext(ctx, `
			SELECT id, name, base_currency, archived, version, created_at, updated_at
			FROM portfolios WHERE id = ?
		`, id).Scan(&cur.ID, &cur.Name, &cur.BaseCurrency, &archived, &cur.Version, &cur.CreatedAt, &cur.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFoundError("PORTFOLIO_NOT_FOUND", "portfolio not found")
		}
		if err != nil {
			return err
		}
		if cur.Version != expectedVersion {
			return domain.PreconditionError("VERSION_MISMATCH", fmt.Sprintf("expected version %d, current version %d", expectedVersion, cur.Version))
		}
		cur.Archived = archived == 1
		if in.Name != nil {
			trimmed := strings.TrimSpace(*in.Name)
			if trimmed == "" {
				return domain.ValidationError("INVALID_PORTFOLIO_NAME", "portfolio name cannot be empty")
			}
			cur.Name = trimmed
		}
		if in.Archived != nil {
			cur.Archived = *in.Archived
		}
		cur.Version++
		cur.UpdatedAt = now

		if _, err := tx.ExecContext(ctx, `
			UPDATE portfolios SET name = ?, archived = ?, version = ?, updated_at = ?
			WHERE id = ? AND version = ?
		`, cur.Name, boolToInt(cur.Archived), cur.Version, cur.UpdatedAt, cur.ID, expectedVersion); err != nil {
			return err
		}

		if in.AccountIDs != nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM portfolio_accounts WHERE portfolio_id = ?`, cur.ID); err != nil {
				return err
			}
			uniqueIDs := dedupeStrings(in.AccountIDs)
			for _, acctID := range uniqueIDs {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO portfolio_accounts (portfolio_id, account_id, valid_from) VALUES (?, ?, ?)
				`, cur.ID, acctID, today); err != nil {
					return domain.ValidationError("INVALID_ACCOUNT_REFERENCE", "referenced account does not exist")
				}
			}
			cur.AccountIDs = uniqueIDs
		}
		if _, err := db.BumpInputRevisionTx(ctx, tx); err != nil {
			return err
		}
		updated = cur
		return nil
	})
	if err != nil {
		return Portfolio{}, err
	}
	if updated.AccountIDs == nil {
		ids, err := s.listPortfolioAccountIDs(ctx, updated.ID)
		if err != nil {
			return Portfolio{}, err
		}
		updated.AccountIDs = ids
	}
	return updated, nil
}

type CreateSavedViewInput struct {
	Name       string   `json:"name"`
	AccountIDs []string `json:"accountIds"`
	FilterJSON *string  `json:"filterJson,omitempty"`
}

func (s *Service) CreateSavedView(ctx context.Context, in CreateSavedViewInput) (SavedView, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return SavedView{}, domain.ValidationError("INVALID_VIEW_NAME", "view name is required")
	}
	// Union / deduplicate overlapping account selections per domain model.
	uniqueIDs := dedupeStrings(in.AccountIDs)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	v := SavedView{
		ID:         uuid.NewString(),
		Name:       name,
		FilterJSON: in.FilterJSON,
		AccountIDs: uniqueIDs,
		Version:    0,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO saved_views (id, name, filter_json, version, created_at, updated_at)
			VALUES (?, ?, ?, 0, ?, ?)
		`, v.ID, v.Name, v.FilterJSON, v.CreatedAt, v.UpdatedAt); err != nil {
			return err
		}
		for _, acctID := range uniqueIDs {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO saved_view_accounts (view_id, account_id) VALUES (?, ?)
			`, v.ID, acctID); err != nil {
				return domain.ValidationError("INVALID_ACCOUNT_REFERENCE", "referenced account does not exist")
			}
		}
		_, err := db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return SavedView{}, err
	}
	return v, nil
}

func (s *Service) ListSavedViews(ctx context.Context) ([]SavedView, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, filter_json, version, created_at, updated_at FROM saved_views ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SavedView
	for rows.Next() {
		var v SavedView
		if err := rows.Scan(&v.ID, &v.Name, &v.FilterJSON, &v.Version, &v.CreatedAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		ids, err := s.listSavedViewAccountIDs(ctx, v.ID)
		if err != nil {
			return nil, err
		}
		v.AccountIDs = ids
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) GetSavedView(ctx context.Context, id string) (SavedView, error) {
	var v SavedView
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, filter_json, version, created_at, updated_at FROM saved_views WHERE id = ?
	`, id).Scan(&v.ID, &v.Name, &v.FilterJSON, &v.Version, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedView{}, domain.NotFoundError("VIEW_NOT_FOUND", "saved portfolio view not found")
	}
	if err != nil {
		return SavedView{}, err
	}
	ids, err := s.listSavedViewAccountIDs(ctx, v.ID)
	if err != nil {
		return SavedView{}, err
	}
	v.AccountIDs = ids
	return v, nil
}

type UpdateSavedViewInput struct {
	Name       *string  `json:"name,omitempty"`
	AccountIDs []string `json:"accountIds,omitempty"`
	FilterJSON *string  `json:"filterJson,omitempty"`
}

func (s *Service) UpdateSavedView(ctx context.Context, id string, expectedVersion int64, in UpdateSavedViewInput) (SavedView, error) {
	if expectedVersion < 0 {
		return SavedView{}, domain.PreconditionError("MISSING_IF_MATCH", "If-Match header with current version is required")
	}
	var updated SavedView
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var cur SavedView
		err := tx.QueryRowContext(ctx, `
			SELECT id, name, filter_json, version, created_at, updated_at FROM saved_views WHERE id = ?
		`, id).Scan(&cur.ID, &cur.Name, &cur.FilterJSON, &cur.Version, &cur.CreatedAt, &cur.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFoundError("VIEW_NOT_FOUND", "saved portfolio view not found")
		}
		if err != nil {
			return err
		}
		if cur.Version != expectedVersion {
			return domain.PreconditionError("VERSION_MISMATCH", fmt.Sprintf("expected version %d, current version %d", expectedVersion, cur.Version))
		}
		if in.Name != nil {
			trimmed := strings.TrimSpace(*in.Name)
			if trimmed == "" {
				return domain.ValidationError("INVALID_VIEW_NAME", "view name cannot be empty")
			}
			cur.Name = trimmed
		}
		if in.FilterJSON != nil {
			cur.FilterJSON = in.FilterJSON
		}
		cur.Version++
		cur.UpdatedAt = now
		res, err := tx.ExecContext(ctx, `
			UPDATE saved_views SET name = ?, filter_json = ?, version = ?, updated_at = ?
			WHERE id = ? AND version = ?
		`, cur.Name, cur.FilterJSON, cur.Version, cur.UpdatedAt, cur.ID, expectedVersion)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return domain.PreconditionError("VERSION_MISMATCH", "saved view version changed concurrently")
		}
		if in.AccountIDs != nil {
			uniqueIDs := dedupeStrings(in.AccountIDs)
			if len(uniqueIDs) == 0 {
				return domain.ValidationError("EMPTY_VIEW_ACCOUNTS", "a saved view must select at least one account")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM saved_view_accounts WHERE view_id = ?`, cur.ID); err != nil {
				return err
			}
			for _, aid := range uniqueIDs {
				if _, err := tx.ExecContext(ctx, `INSERT INTO saved_view_accounts (view_id, account_id) VALUES (?, ?)`, cur.ID, aid); err != nil {
					return domain.ValidationError("INVALID_ACCOUNT_REFERENCE", "referenced account does not exist")
				}
			}
			cur.AccountIDs = uniqueIDs
		}
		// Invalidate any cached valuation snapshots for this custom view scope and bump input revision.
		_, _ = tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE scope_key = ? AND valid = 1`, "view:"+cur.ID)
		if _, err := db.BumpInputRevisionTx(ctx, tx); err != nil {
			return err
		}
		updated = cur
		return nil
	})
	if err != nil {
		return SavedView{}, err
	}
	if updated.AccountIDs == nil {
		ids, err := s.listSavedViewAccountIDs(ctx, updated.ID)
		if err != nil {
			return SavedView{}, err
		}
		updated.AccountIDs = ids
	}
	return updated, nil
}

func (s *Service) DeleteSavedView(ctx context.Context, id string, expectedVersion int64) error {
	if expectedVersion < 0 {
		return domain.PreconditionError("MISSING_IF_MATCH", "If-Match header with current version is required")
	}
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var curVersion int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM saved_views WHERE id = ?`, id).Scan(&curVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFoundError("VIEW_NOT_FOUND", "saved portfolio view not found")
		}
		if err != nil {
			return err
		}
		if curVersion != expectedVersion {
			return domain.PreconditionError("VERSION_MISMATCH", fmt.Sprintf("expected version %d, current version %d", expectedVersion, curVersion))
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM saved_views WHERE id = ? AND version = ?`, id, expectedVersion)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return domain.PreconditionError("VERSION_MISMATCH", "saved view version changed concurrently")
		}
		_, _ = tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE scope_key = ? AND valid = 1`, "view:"+id)
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
}

func (s *Service) listSavedViewAccountIDs(ctx context.Context, viewID string) ([]string, error) {
	acctRows, err := s.store.ReadDB().QueryContext(ctx, `SELECT account_id FROM saved_view_accounts WHERE view_id = ? ORDER BY account_id ASC`, viewID)
	if err != nil {
		return nil, err
	}
	defer acctRows.Close()
	ids := []string{}
	for acctRows.Next() {
		var aid string
		if err := acctRows.Scan(&aid); err != nil {
			return nil, err
		}
		ids = append(ids, aid)
	}
	return ids, acctRows.Err()
}

func (s *Service) GetInstrument(ctx context.Context, id string) (Instrument, error) {
	var inst Instrument
	var ac string
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments WHERE id = ?
	`, id).Scan(&inst.ID, &inst.Name, &ac, &inst.ISIN, &inst.WKN, &inst.CryptoNetwork, &inst.CryptoAssetID, &inst.QuantityScale, &inst.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Instrument{}, domain.NotFoundError("INSTRUMENT_NOT_FOUND", "instrument not found")
	}
	if err != nil {
		return Instrument{}, err
	}
	inst.AssetClass = AssetClass(ac)
	return inst, nil
}

type CreateInstrumentInput struct {
	Name          string     `json:"name"`
	AssetClass    AssetClass `json:"assetClass"`
	ISIN          *string    `json:"isin,omitempty"`
	WKN           *string    `json:"wkn,omitempty"`
	CryptoNetwork *string    `json:"cryptoNetwork,omitempty"`
	CryptoAssetID *string    `json:"cryptoAssetId,omitempty"`
	QuantityScale int        `json:"quantityScale"`
}

func (s *Service) UpsertInstrumentByISIN(ctx context.Context, tx *sql.Tx, isin, name string, assetClass AssetClass) (Instrument, error) {
	normISIN := strings.ToUpper(strings.TrimSpace(isin))
	if normISIN == "" {
		return Instrument{}, domain.ValidationError("MISSING_ISIN", "ISIN is required")
	}
	var inst Instrument
	err := tx.QueryRowContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments WHERE isin = ?
	`, normISIN).Scan(&inst.ID, &inst.Name, &inst.AssetClass, &inst.ISIN, &inst.WKN, &inst.CryptoNetwork, &inst.CryptoAssetID, &inst.QuantityScale, &inst.CreatedAt)
	if err == nil {
		return inst, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Instrument{}, err
	}
	if assetClass == "" {
		assetClass = AssetClassOther
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	inst = Instrument{
		ID:            uuid.NewString(),
		Name:          strings.TrimSpace(name),
		AssetClass:    assetClass,
		ISIN:          &normISIN,
		QuantityScale: 6,
		CreatedAt:     now,
	}
	if inst.Name == "" {
		inst.Name = normISIN
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO instruments (id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at)
		VALUES (?, ?, ?, ?, NULL, NULL, NULL, ?, ?)
	`, inst.ID, inst.Name, string(inst.AssetClass), inst.ISIN, inst.QuantityScale, inst.CreatedAt)
	if err != nil {
		return Instrument{}, err
	}
	return inst, nil
}

func (s *Service) CreateInstrument(ctx context.Context, in CreateInstrumentInput) (Instrument, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return Instrument{}, domain.ValidationError("INVALID_INSTRUMENT_NAME", "instrument name is required")
	}
	scale := in.QuantityScale
	if scale == 0 {
		scale = 6
	}
	if scale < 0 || scale > 12 {
		return Instrument{}, domain.ValidationError("INVALID_QUANTITY_SCALE", "quantityScale must be between 0 and 12")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	inst := Instrument{
		ID:            uuid.NewString(),
		Name:          name,
		AssetClass:    in.AssetClass,
		ISIN:          normalizeOptUpper(in.ISIN),
		WKN:           normalizeOptUpper(in.WKN),
		CryptoNetwork: normalizeOptUpper(in.CryptoNetwork),
		CryptoAssetID: normalizeOptUpper(in.CryptoAssetID),
		QuantityScale: scale,
		CreatedAt:     now,
	}
	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO instruments (id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, inst.ID, inst.Name, string(inst.AssetClass), inst.ISIN, inst.WKN, inst.CryptoNetwork, inst.CryptoAssetID, inst.QuantityScale, inst.CreatedAt)
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique") {
			return domain.ConflictError("INSTRUMENT_ALREADY_EXISTS", "instrument with same ISIN or crypto identifier already exists")
		}
		return err
	})
	if err != nil {
		return Instrument{}, err
	}
	return inst, nil
}

func (s *Service) ListInstruments(ctx context.Context) ([]Instrument, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instrument
	for rows.Next() {
		var i Instrument
		if err := rows.Scan(&i.ID, &i.Name, &i.AssetClass, &i.ISIN, &i.WKN, &i.CryptoNetwork, &i.CryptoAssetID, &i.QuantityScale, &i.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

type CreateCreditFacilityInput struct {
	Name                 string   `json:"name"`
	CreditAccountID      string   `json:"creditAccountId"`
	ContractCurrency     string   `json:"contractCurrency"`
	CreditLimit          string   `json:"creditLimit"`
	RuleVersion          string   `json:"ruleVersion"`
	CollateralAccountIDs []string `json:"collateralAccountIds"`
}

func (s *Service) CreateCreditFacility(ctx context.Context, in CreateCreditFacilityInput) (CreditFacility, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return CreditFacility{}, domain.ValidationError("INVALID_FACILITY_NAME", "credit facility name is required")
	}
	limitDec, err := money.ParseMaxScale(in.CreditLimit, 4)
	if err != nil || limitDec.IsNegative() {
		return CreditFacility{}, domain.ValidationError("INVALID_CREDIT_LIMIT", "creditLimit must be a non-negative decimal string with at most 4 decimal places")
	}
	limitStr, err := limitDec.FormatAmount4()
	if err != nil {
		return CreditFacility{}, domain.ValidationError("INVALID_CREDIT_LIMIT", err.Error())
	}
	ccy := strings.ToUpper(strings.TrimSpace(in.ContractCurrency))
	if ccy == "" {
		ccy = "EUR"
	}
	if ccy != "EUR" {
		return CreditFacility{}, domain.ValidationError("UNSUPPORTED_CONTRACT_CURRENCY", "credit facility contractCurrency must be EUR")
	}
	ruleVer := strings.TrimSpace(in.RuleVersion)
	if ruleVer == "" {
		ruleVer = "SYNTHETIC_M1_V1"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	uniqueCollateral := dedupeStrings(in.CollateralAccountIDs)

	cf := CreditFacility{
		ID:                   uuid.NewString(),
		Name:                 name,
		CreditAccountID:      in.CreditAccountID,
		Provider:             ProviderFlatex,
		ContractCurrency:     ccy,
		CreditLimit:          limitStr,
		RuleVersion:          ruleVer,
		CollateralAccountIDs: uniqueCollateral,
		Version:              0,
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var creditProv, creditType string
		if err := tx.QueryRowContext(ctx, `SELECT provider, account_type FROM accounts WHERE id = ?`, in.CreditAccountID).Scan(&creditProv, &creditType); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFoundError("CREDIT_ACCOUNT_NOT_FOUND", "credit account not found")
			}
			return err
		}
		if Provider(creditProv) != ProviderFlatex || AccountType(creditType) != AccountTypeCreditFacility {
			return domain.ValidationError("INVALID_CREDIT_ACCOUNT", "credit facility requires a FLATEX CREDIT_FACILITY account")
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO credit_facilities (id, name, credit_account_id, provider, contract_currency, credit_limit, rule_version, version, created_at, updated_at)
			VALUES (?, ?, ?, 'FLATEX', ?, ?, ?, 0, ?, ?)
		`, cf.ID, cf.Name, cf.CreditAccountID, cf.ContractCurrency, cf.CreditLimit, cf.RuleVersion, cf.CreatedAt, cf.UpdatedAt); err != nil {
			return err
		}
		for _, colID := range uniqueCollateral {
			if err := assignCollateralAccountTx(ctx, tx, cf.ID, colID, now); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		_, err := db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return CreditFacility{}, err
	}
	return cf, nil
}

func (s *Service) AssignCollateralAccount(ctx context.Context, facilityID, accountID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM credit_facilities WHERE id = ?`, facilityID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFoundError("FACILITY_NOT_FOUND", "credit facility not found")
			}
			return err
		}
		if err := assignCollateralAccountTx(ctx, tx, facilityID, accountID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		_, err := db.BumpInputRevisionTx(ctx, tx)
		return err
	})
}

func assignCollateralAccountTx(ctx context.Context, tx *sql.Tx, facilityID, accountID, now string) error {
	var prov, acctType string
	var eligible int
	err := tx.QueryRowContext(ctx, `SELECT provider, account_type, collateral_eligible FROM accounts WHERE id = ?`, accountID).Scan(&prov, &acctType, &eligible)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFoundError("COLLATERAL_ACCOUNT_NOT_FOUND", "collateral account not found")
	}
	if err != nil {
		return err
	}
	// Strict Flatex-only collateral boundary (backed additionally by SQLite trigger).
	if Provider(prov) == ProviderCoinbase {
		return domain.ValidationError("COINBASE_COLLATERAL_FORBIDDEN", "Coinbase assets and cash are strictly excluded from Flatex credit facility collateral")
	}
	if Provider(prov) != ProviderFlatex || eligible != 1 || (AccountType(acctType) != AccountTypeDepot && AccountType(acctType) != AccountTypeCash) {
		return domain.ValidationError("ACCOUNT_NOT_COLLATERAL_ELIGIBLE", "only collateral-eligible Flatex DEPOT/CASH accounts may secure a Flatex credit facility")
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO credit_facility_collateral_accounts (facility_id, account_id, created_at)
		VALUES (?, ?, ?)
	`, facilityID, accountID, now)
	return err
}

func (s *Service) GetCreditFacility(ctx context.Context, id string) (CreditFacility, error) {
	var cf CreditFacility
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, credit_account_id, provider, contract_currency, credit_limit, rule_version, version, created_at, updated_at
		FROM credit_facilities WHERE id = ?
	`, id).Scan(&cf.ID, &cf.Name, &cf.CreditAccountID, &cf.Provider, &cf.ContractCurrency, &cf.CreditLimit, &cf.RuleVersion, &cf.Version, &cf.CreatedAt, &cf.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return CreditFacility{}, domain.NotFoundError("FACILITY_NOT_FOUND", "credit facility not found")
	}
	if err != nil {
		return CreditFacility{}, err
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT account_id FROM credit_facility_collateral_accounts WHERE facility_id = ? ORDER BY account_id ASC
	`, cf.ID)
	if err != nil {
		return CreditFacility{}, err
	}
	defer rows.Close()
	cf.CollateralAccountIDs = []string{}
	for rows.Next() {
		var aid string
		if err := rows.Scan(&aid); err != nil {
			return CreditFacility{}, err
		}
		cf.CollateralAccountIDs = append(cf.CollateralAccountIDs, aid)
	}
	return cf, rows.Err()
}

// ListCreditFacilities returns all configured credit facilities in deterministic order,
// including each facility's assigned collateral account IDs.
func (s *Service) ListCreditFacilities(ctx context.Context) ([]CreditFacility, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, credit_account_id, provider, contract_currency, credit_limit, rule_version, version, created_at, updated_at
		FROM credit_facilities
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	facilities := []CreditFacility{}
	for rows.Next() {
		var cf CreditFacility
		if err := rows.Scan(&cf.ID, &cf.Name, &cf.CreditAccountID, &cf.Provider, &cf.ContractCurrency, &cf.CreditLimit, &cf.RuleVersion, &cf.Version, &cf.CreatedAt, &cf.UpdatedAt); err != nil {
			return nil, err
		}
		cf.CollateralAccountIDs = []string{}
		facilities = append(facilities, cf)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(facilities) == 0 {
		return facilities, nil
	}

	colRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT facility_id, account_id
		FROM credit_facility_collateral_accounts
		ORDER BY facility_id ASC, account_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer colRows.Close()

	colByFac := make(map[string][]string, len(facilities))
	for colRows.Next() {
		var fid, aid string
		if err := colRows.Scan(&fid, &aid); err != nil {
			return nil, err
		}
		colByFac[fid] = append(colByFac[fid], aid)
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}
	for i := range facilities {
		if ids, ok := colByFac[facilities[i].ID]; ok {
			facilities[i].CollateralAccountIDs = ids
		}
	}
	return facilities, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAccount(r rowScanner) (Account, error) {
	var a Account
	var prov, acctType string
	var eligible, archived int
	if err := r.Scan(&a.ID, &a.Name, &prov, &acctType, &a.ExternalID, &a.Currency, &eligible, &a.OpenedOn, &archived, &a.Version, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return Account{}, err
	}
	a.Provider = Provider(prov)
	a.AccountType = AccountType(acctType)
	a.CollateralEligible = eligible == 1
	a.Archived = archived == 1
	return a, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; !ok {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func normalizeOptUpper(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.ToUpper(strings.TrimSpace(*s))
	if t == "" {
		return nil
	}
	return &t
}
