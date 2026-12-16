package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
)

func m43bStrPtr(s string) *string { return &s }

// TestM43b_N11_N12_MultiFacilityListAndCollateralScoping verifies:
//   - N-11: GET /api/v1/credit-facilities lists facilities deterministically with collateralAccountIds.
//   - N-12: GET /api/v1/credit?facilityId=... scopes eligiblePositions strictly to the selected facility's
//     assigned Flatex collateral accounts (matching Summary, /credit/collateral, /credit/risk, and custom views).
func TestM43b_N11_N12_MultiFacilityListAndCollateralScoping(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "m43b_credit.sqlite")

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		Timezone:    "Europe/Vienna",
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	doReq := func(method, target string, body any) *httptest.ResponseRecorder {
		var rBody *bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rBody = bytes.NewReader(b)
		} else {
			rBody = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rBody)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 1. Empty DB: GET /api/v1/credit-facilities returns 200 with empty items array.
	rrEmpty := doReq(http.MethodGet, "/api/v1/credit-facilities", nil)
	if rrEmpty.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credit-facilities (empty) status=%d body=%s", rrEmpty.Code, rrEmpty.Body.String())
	}
	var emptyList struct {
		Items []account.CreditFacility `json:"items"`
	}
	if err := json.Unmarshal(rrEmpty.Body.Bytes(), &emptyList); err != nil {
		t.Fatal(err)
	}
	if emptyList.Items == nil || len(emptyList.Items) != 0 {
		t.Fatalf("expected non-nil empty items slice, got %+v", emptyList.Items)
	}

	// 2. Seed two independent Flatex facilities (A & B), each with its own Depot and Credit account, plus Coinbase.
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	creditSvc := credit.NewService(store, acctSvc, mdSvc)

	depotA, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot A", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	depotB, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot B", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cashFlatex, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	credA, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit A", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	credB, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit B", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	cbAcct, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Spot", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}

	facA, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name:                 "Flatex Kreditlinie A",
		CreditAccountID:      credA.ID,
		ContractCurrency:     "EUR",
		CreditLimit:          "50000.00",
		CollateralAccountIDs: []string{depotA.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	facB, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name:                 "Flatex Kreditlinie B",
		CreditAccountID:      credB.ID,
		ContractCurrency:     "EUR",
		CreditLimit:          "25000.00",
		CollateralAccountIDs: []string{depotB.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	isinA := "IE00M43BETFA"
	isinB := "IE00M43BETFB"
	etfA, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "ETF Alpha", AssetClass: account.AssetClassETF, ISIN: &isinA, QuantityScale: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	etfB, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "ETF Beta", AssetClass: account.AssetClassETF, ISIN: &isinB, QuantityScale: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	btcNet := "bitcoin"
	btcID := "btc"
	btc, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Bitcoin", AssetClass: account.AssetClassCrypto, CryptoNetwork: &btcNet, CryptoAssetID: &btcID, QuantityScale: 8,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fund & buy ETF A in Depot A (10 @ 100 = 1000 EUR, 50% lending => 500.00 EUR collateral)
	// and ETF B in Depot B (10 @ 50 = 500 EUR, 60% lending => 300.00 EUR collateral),
	// plus draw 300 on Credit A and 200 on Credit B, plus 1 BTC @ 1000 EUR on Coinbase.
	post := func(ev ledger.PostEventInput, key string) {
		t.Helper()
		if _, _, err := ledgerSvc.PostEvent(ctx, ev, key); err != nil {
			t.Fatalf("PostEvent %s: %v", key, err)
		}
	}
	post(ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-02", BookingDate: "2026-01-02",
		PrimaryAccountID: cashFlatex.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cashFlatex.ID, LegRole: ledger.LegCash, Amount: "2000.00", Currency: "EUR"}},
	}, "m43b-dep")
	post(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-02", BookingDate: "2026-01-02",
		PrimaryAccountID: depotA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotA.ID, InstrumentID: &etfA.ID, LegRole: ledger.LegPosition, Quantity: m43bStrPtr("10"), UnitPrice: m43bStrPtr("100.00"), Amount: "1000.00", Currency: "EUR"},
			{AccountID: cashFlatex.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
		},
	}, "m43b-buy-a")
	post(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-02", BookingDate: "2026-01-02",
		PrimaryAccountID: depotB.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotB.ID, InstrumentID: &etfB.ID, LegRole: ledger.LegPosition, Quantity: m43bStrPtr("10"), UnitPrice: m43bStrPtr("50.00"), Amount: "500.00", Currency: "EUR"},
			{AccountID: cashFlatex.ID, LegRole: ledger.LegCash, Amount: "-500.00", Currency: "EUR"},
		},
	}, "m43b-buy-b")
	post(ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2026-01-03", BookingDate: "2026-01-03",
		PrimaryAccountID: credA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: credA.ID, LegRole: ledger.LegCash, Amount: "-300.00", Currency: "EUR"},
			{AccountID: cashFlatex.ID, LegRole: ledger.LegCash, Amount: "300.00", Currency: "EUR"},
		},
	}, "m43b-draw-a")
	post(ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2026-01-03", BookingDate: "2026-01-03",
		PrimaryAccountID: credB.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: credB.ID, LegRole: ledger.LegCash, Amount: "-200.00", Currency: "EUR"},
			{AccountID: cashFlatex.ID, LegRole: ledger.LegCash, Amount: "200.00", Currency: "EUR"},
		},
	}, "m43b-draw-b")
	post(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-02", BookingDate: "2026-01-02",
		PrimaryAccountID: cbAcct.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cbAcct.ID, InstrumentID: &btc.ID, LegRole: ledger.LegPosition, Quantity: m43bStrPtr("1"), UnitPrice: m43bStrPtr("1000.00"), Amount: "1000.00", Currency: "EUR"},
			{AccountID: cbAcct.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
		},
	}, "m43b-buy-btc")

	if err := mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: etfA.ID, Venue: "XETRA", Source: "SYNTH", QuoteDate: "2026-01-05", ObservedAt: "2026-01-05T17:00:00Z", Currency: "EUR", Price: "100.00"},
		{InstrumentID: etfB.ID, Venue: "XETRA", Source: "SYNTH", QuoteDate: "2026-01-05", ObservedAt: "2026-01-05T17:00:00Z", Currency: "EUR", Price: "50.00"},
		{InstrumentID: btc.ID, Venue: "COINBASE_SPOT", Source: "SYNTH", QuoteDate: "2026-01-05", ObservedAt: "2026-01-05T17:00:00Z", Currency: "EUR", Price: "1000.00"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: etfA.ID, LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: etfB.ID, LendingPct: "60.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. N-11: GET /api/v1/credit-facilities returns both facilities in deterministic order with collateralAccountIds.
	rrList := doReq(http.MethodGet, "/api/v1/credit-facilities", nil)
	if rrList.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credit-facilities status=%d body=%s", rrList.Code, rrList.Body.String())
	}
	var facList struct {
		Items []account.CreditFacility `json:"items"`
	}
	if err := json.Unmarshal(rrList.Body.Bytes(), &facList); err != nil {
		t.Fatal(err)
	}
	if len(facList.Items) != 2 {
		t.Fatalf("expected 2 facilities, got %d", len(facList.Items))
	}
	if facList.Items[0].ID != facA.ID || len(facList.Items[0].CollateralAccountIDs) != 1 || facList.Items[0].CollateralAccountIDs[0] != depotA.ID {
		t.Fatalf("facility 0 mismatch: %+v", facList.Items[0])
	}
	if facList.Items[1].ID != facB.ID || len(facList.Items[1].CollateralAccountIDs) != 1 || facList.Items[1].CollateralAccountIDs[0] != depotB.ID {
		t.Fatalf("facility 1 mismatch: %+v", facList.Items[1])
	}

	// 4. N-12: GET /api/v1/credit?scope=all&asOf=2026-01-05&facilityId=facA MUST list ONLY ETF Alpha (500.00 EUR), NOT ETF Beta!
	type creditDetailResp struct {
		Summary struct {
			CreditIncluded        bool   `json:"creditIncluded"`
			FacilityID            string `json:"facilityId"`
			CreditLimitEUR        string `json:"creditLimitEur"`
			CreditUsedEUR         string `json:"creditUsedEur"`
			EligibleCollateralEUR string `json:"eligibleCollateralEur"`
			CreditHeadroomEUR     string `json:"creditHeadroomEur"`
		} `json:"summary"`
		EligiblePositions []struct {
			InstrumentID       string `json:"instrumentId"`
			Name               string `json:"name"`
			AccountName        string `json:"accountName"`
			MarketValueEUR     string `json:"marketValueEur"`
			LendingRatioPct    string `json:"lendingRatioPct"`
			CollateralValueEUR string `json:"collateralValueEur"`
		} `json:"eligiblePositions"`
		ExcludedAssets []struct {
			Name string `json:"name"`
		} `json:"excludedAssets"`
	}

	rrCredA := doReq(http.MethodGet, "/api/v1/credit?scope=all&asOf=2026-01-05&facilityId="+facA.ID, nil)
	if rrCredA.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credit?facilityId=A status=%d body=%s", rrCredA.Code, rrCredA.Body.String())
	}
	var cdA creditDetailResp
	if err := json.Unmarshal(rrCredA.Body.Bytes(), &cdA); err != nil {
		t.Fatal(err)
	}
	if !cdA.Summary.CreditIncluded || cdA.Summary.FacilityID != facA.ID || cdA.Summary.EligibleCollateralEUR != "500.00" || cdA.Summary.CreditHeadroomEUR != "200.00" {
		t.Fatalf("Facility A summary mismatch: %+v", cdA.Summary)
	}
	if len(cdA.EligiblePositions) != 1 || cdA.EligiblePositions[0].InstrumentID != etfA.ID || cdA.EligiblePositions[0].AccountName != "Flatex Depot A" || cdA.EligiblePositions[0].CollateralValueEUR != "500.00" {
		t.Fatalf("N-12 Facility A eligiblePositions MUST contain only ETF Alpha (500.00 EUR), got %+v", cdA.EligiblePositions)
	}

	// Verify /credit/risk and /credit/collateral match Facility A bit-identically.
	rrRiskA := doReq(http.MethodGet, "/api/v1/credit/risk?asOf=2026-01-05&facilityId="+facA.ID, nil)
	if rrRiskA.Code != http.StatusOK || !strings.Contains(rrRiskA.Body.String(), `"totalCollateralValueEur":"500.00"`) || !strings.Contains(rrRiskA.Body.String(), `"availableCreditEur":"200.00"`) {
		t.Fatalf("Facility A /credit/risk mismatch: status=%d body=%s", rrRiskA.Code, rrRiskA.Body.String())
	}
	rrColA := doReq(http.MethodGet, "/api/v1/credit/collateral?asOf=2026-01-05&facilityId="+facA.ID, nil)
	if rrColA.Code != http.StatusOK {
		t.Fatalf("Facility A /credit/collateral status=%d body=%s", rrColA.Code, rrColA.Body.String())
	}
	var colAResp struct {
		TotalCollateralValueEUR string `json:"totalCollateralValueEur"`
		EligiblePositions       []struct {
			InstrumentID string `json:"instrumentId"`
			Name         string `json:"name"`
		} `json:"eligiblePositions"`
	}
	if err := json.Unmarshal(rrColA.Body.Bytes(), &colAResp); err != nil {
		t.Fatal(err)
	}
	if colAResp.TotalCollateralValueEUR != "500.00" || len(colAResp.EligiblePositions) != 1 || colAResp.EligiblePositions[0].InstrumentID != etfA.ID {
		t.Fatalf("Facility A /credit/collateral mismatch: %+v", colAResp)
	}

	// 5. N-12: Facility B MUST list ONLY ETF Beta (300.00 EUR).
	rrCredB := doReq(http.MethodGet, "/api/v1/credit?scope=all&asOf=2026-01-05&facilityId="+facB.ID, nil)
	if rrCredB.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credit?facilityId=B status=%d body=%s", rrCredB.Code, rrCredB.Body.String())
	}
	var cdB creditDetailResp
	if err := json.Unmarshal(rrCredB.Body.Bytes(), &cdB); err != nil {
		t.Fatal(err)
	}
	if !cdB.Summary.CreditIncluded || cdB.Summary.FacilityID != facB.ID || cdB.Summary.EligibleCollateralEUR != "300.00" || cdB.Summary.CreditHeadroomEUR != "100.00" {
		t.Fatalf("Facility B summary mismatch: %+v", cdB.Summary)
	}
	if len(cdB.EligiblePositions) != 1 || cdB.EligiblePositions[0].InstrumentID != etfB.ID || cdB.EligiblePositions[0].AccountName != "Flatex Depot B" || cdB.EligiblePositions[0].CollateralValueEUR != "300.00" {
		t.Fatalf("N-12 Facility B eligiblePositions MUST contain only ETF Beta (300.00 EUR), got %+v", cdB.EligiblePositions)
	}

	// 6. N-12 View-Scope: Saved view containing only creditAccount B (not Depot B) MUST STILL return ETF Beta in eligiblePositions
	//    so eligiblePositions is consistent with Summary.eligibleCollateralEur == 300.00!
	viewOnlyB, err := acctSvc.CreateSavedView(ctx, account.CreateSavedViewInput{
		Name:       "Nur Kredit B",
		AccountIDs: []string{credB.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	rrViewB := doReq(http.MethodGet, "/api/v1/credit?scope=view:"+viewOnlyB.ID+"&asOf=2026-01-05", nil)
	if rrViewB.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credit?scope=view:onlyB status=%d body=%s", rrViewB.Code, rrViewB.Body.String())
	}
	var cdViewB creditDetailResp
	if err := json.Unmarshal(rrViewB.Body.Bytes(), &cdViewB); err != nil {
		t.Fatal(err)
	}
	if !cdViewB.Summary.CreditIncluded || cdViewB.Summary.EligibleCollateralEUR != "300.00" {
		t.Fatalf("View onlyB summary mismatch: %+v", cdViewB.Summary)
	}
	if len(cdViewB.EligiblePositions) != 1 || cdViewB.EligiblePositions[0].InstrumentID != etfB.ID || cdViewB.EligiblePositions[0].CollateralValueEUR != "300.00" {
		t.Fatalf("N-12 View onlyB eligiblePositions must match Summary (300.00 EUR ETF Beta), got %+v", cdViewB.EligiblePositions)
	}

	// 7. Stress test with explicit facilityId=A vs facilityId=B vs implicit (409).
	rrStressAmb := doReq(http.MethodPost, "/api/v1/credit/stress", map[string]any{"asOf": "2026-01-05", "globalDropPct": "10.00"})
	if rrStressAmb.Code != http.StatusConflict || !strings.Contains(rrStressAmb.Body.String(), "AMBIGUOUS_CREDIT_FACILITY") {
		t.Fatalf("implicit stress expected 409 AMBIGUOUS_CREDIT_FACILITY, got status=%d body=%s", rrStressAmb.Code, rrStressAmb.Body.String())
	}
	rrStressA := doReq(http.MethodPost, "/api/v1/credit/stress", map[string]any{"facilityId": facA.ID, "asOf": "2026-01-05", "globalDropPct": "10.00"})
	if rrStressA.Code != http.StatusOK || !strings.Contains(rrStressA.Body.String(), `"totalCollateralValueEur":"450.00"`) {
		t.Fatalf("stress facility A expected 450.00 collateral, got status=%d body=%s", rrStressA.Code, rrStressA.Body.String())
	}
	rrStressB := doReq(http.MethodPost, "/api/v1/credit/stress", map[string]any{"facilityId": facB.ID, "asOf": "2026-01-05", "globalDropPct": "10.00"})
	if rrStressB.Code != http.StatusOK || !strings.Contains(rrStressB.Body.String(), `"totalCollateralValueEur":"270.00"`) {
		t.Fatalf("stress facility B expected 270.00 collateral, got status=%d body=%s", rrStressB.Code, rrStressB.Body.String())
	}
}
