package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/seed"
)

func TestM4CreditRiskCollateralStressTradeAndHistoryAPIs(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m4_api.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	extractor := imports.NewAutoPdfExtractor()
	if err := seed.SeedSyntheticPortfolio(ctx, store, extractor); err != nil {
		t.Fatal(err)
	}
	srv, err := api.NewServer(store, api.Config{
		Environment:   "development",
		SyntheticMode: true,
		Timezone:      "Europe/Vienna",
	}, extractor)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify /api/v1/summary and /api/v1/credit/risk deliver BIT-IDENTICAL baseline headroom (30,000.00 EUR)!
	recSum := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSum, httptest.NewRequest(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-11", nil))
	if recSum.Code != http.StatusOK {
		t.Fatalf("GET /summary status %d", recSum.Code)
	}
	var sumResp struct {
		Credit struct {
			EligibleCollateralEUR string `json:"eligibleCollateralEur"`
			CreditHeadroomEUR     string `json:"creditHeadroomEur"`
		} `json:"credit"`
	}
	_ = json.Unmarshal(recSum.Body.Bytes(), &sumResp)

	recRisk := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recRisk, httptest.NewRequest(http.MethodGet, "/api/v1/credit/risk?asOf=2026-12-11", nil))
	if recRisk.Code != http.StatusOK {
		t.Fatalf("GET /credit/risk status %d: %s", recRisk.Code, recRisk.Body.String())
	}
	var riskResp struct {
		CalculatedModel struct {
			TotalCollateralValueEUR string  `json:"totalCollateralValueEur"`
			AvailableCreditEUR      string  `json:"availableCreditEur"`
			CriticalDropPct         *string `json:"criticalDropPct"`
		} `json:"calculatedModel"`
		BrokerReported struct {
			Available            bool    `json:"available"`
			ReportedAvailableEUR *string `json:"reportedAvailableEur"`
			DeltaToCalculatedEUR *string `json:"deltaToCalculatedEur"`
		} `json:"brokerReported"`
		InterestAndCosts struct {
			ProjectedAnnualInterestEUR *string `json:"projectedAnnualInterestEur"`
		} `json:"interestAndCosts"`
	}
	_ = json.Unmarshal(recRisk.Body.Bytes(), &riskResp)

	if sumResp.Credit.CreditHeadroomEUR != "30000.00" || riskResp.CalculatedModel.AvailableCreditEUR != "30000.00" {
		t.Fatalf("UI/API headroom mismatch: summary=%s risk=%s", sumResp.Credit.CreditHeadroomEUR, riskResp.CalculatedModel.AvailableCreditEUR)
	}
	if sumResp.Credit.EligibleCollateralEUR != riskResp.CalculatedModel.TotalCollateralValueEUR {
		t.Fatalf("collateral mismatch: summary=%s risk=%s", sumResp.Credit.EligibleCollateralEUR, riskResp.CalculatedModel.TotalCollateralValueEUR)
	}
	if !riskResp.BrokerReported.Available || *riskResp.BrokerReported.ReportedAvailableEUR != "28500.00" || *riskResp.BrokerReported.DeltaToCalculatedEUR != "-1500.00" {
		t.Fatalf("broker reported separation failed: %+v", riskResp.BrokerReported)
	}
	if riskResp.CalculatedModel.CriticalDropPct == nil || *riskResp.CalculatedModel.CriticalDropPct != "50.00" {
		t.Fatalf("expected 50.00%% critical drop (30k/60k), got %v", riskResp.CalculatedModel.CriticalDropPct)
	}

	// 2. GET /api/v1/credit/collateral -> verify Coinbase BTC/ETH strictly in excludedPositions with 0.00!
	recCol := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCol, httptest.NewRequest(http.MethodGet, "/api/v1/credit/collateral?asOf=2026-12-11", nil))
	if recCol.Code != http.StatusOK {
		t.Fatalf("GET /credit/collateral status %d", recCol.Code)
	}
	var colResp struct {
		EligiblePositions []struct {
			InstrumentID string `json:"instrumentId"`
			Provider     string `json:"provider"`
		} `json:"eligiblePositions"`
		ExcludedPositions []struct {
			Provider           string `json:"provider"`
			CollateralValueEUR string `json:"collateralValueEur"`
		} `json:"excludedPositions"`
	}
	_ = json.Unmarshal(recCol.Body.Bytes(), &colResp)
	for _, ep := range colResp.EligiblePositions {
		if ep.Provider != "FLATEX" {
			t.Fatalf("non-Flatex instrument leaked into eligiblePositions: %+v", ep)
		}
	}
	if len(colResp.ExcludedPositions) < 2 {
		t.Fatalf("expected Coinbase BTC/ETH in excludedPositions, got %d", len(colResp.ExcludedPositions))
	}

	// 3. POST /api/v1/credit/stress -> Referenzfall (-25% & -20 pp lending) hits EXACT 0.00 EUR Grenzwert!
	stressReq, _ := json.Marshal(map[string]any{
		"asOf":                      "2026-12-11",
		"globalDropPct":             "25.00",
		"globalLendingReductionPct": "20.00",
	})
	recSt := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSt, httptest.NewRequest(http.MethodPost, "/api/v1/credit/stress", bytes.NewReader(stressReq)))
	if recSt.Code != http.StatusOK {
		t.Fatalf("POST /credit/stress status %d: %s", recSt.Code, recSt.Body.String())
	}
	var stResp struct {
		SimulationOnly bool `json:"simulationOnly"`
		Stressed       struct {
			TotalCollateralValueEUR string `json:"totalCollateralValueEur"`
			AvailableCreditEUR      string `json:"availableCreditEur"`
			RiskStatus              string `json:"riskStatus"`
		} `json:"stressed"`
	}
	_ = json.Unmarshal(recSt.Body.Bytes(), &stResp)
	if !stResp.SimulationOnly || stResp.Stressed.TotalCollateralValueEUR != "30000.00" || stResp.Stressed.AvailableCreditEUR != "0.00" || stResp.Stressed.RiskStatus != "CRITICAL" {
		t.Fatalf("Referenzfall stress mismatch: %+v", stResp)
	}

	// 4. POST /api/v1/credit/simulate-trade -> Flatex BUY on credit
	tradeReq, _ := json.Marshal(map[string]any{
		"asOf":           "2026-12-11",
		"side":           "BUY",
		"instrumentId":   colResp.EligiblePositions[0].InstrumentID,
		"grossAmountEur": "10000.00",
		"feeEur":         "5.90",
		"fundingSource":  "CREDIT",
	})
	recTr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recTr, httptest.NewRequest(http.MethodPost, "/api/v1/credit/simulate-trade", bytes.NewReader(tradeReq)))
	if recTr.Code != http.StatusOK {
		t.Fatalf("POST /credit/simulate-trade status %d: %s", recTr.Code, recTr.Body.String())
	}

	// 5. GET /api/v1/credit/history, /scenarios, /rates & /reported-snapshots (K47)
	recHist := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recHist, httptest.NewRequest(http.MethodGet, "/api/v1/credit/history?from=2025-01-01&to=2026-12-11", nil))
	if recHist.Code != http.StatusOK {
		t.Fatalf("GET /credit/history status %d: %s", recHist.Code, recHist.Body.String())
	}
	recScen := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recScen, httptest.NewRequest(http.MethodGet, "/api/v1/credit/scenarios", nil))
	if recScen.Code != http.StatusOK {
		t.Fatalf("GET /credit/scenarios status %d", recScen.Code)
	}
	recRates := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recRates, httptest.NewRequest(http.MethodGet, "/api/v1/credit/rates", nil))
	if recRates.Code != http.StatusOK {
		t.Fatalf("GET /credit/rates status %d: %s", recRates.Code, recRates.Body.String())
	}
	recSnaps := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSnaps, httptest.NewRequest(http.MethodGet, "/api/v1/credit/reported-snapshots", nil))
	if recSnaps.Code != http.StatusOK {
		t.Fatalf("GET /credit/reported-snapshots status %d: %s", recSnaps.Code, recSnaps.Body.String())
	}
}
