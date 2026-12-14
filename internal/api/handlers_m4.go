package api

import (
	"net/http"

	"dev.openportfolio/app/internal/credit"
)

// M4 Credit, Collateral & Read-Only Stress Simulation Handlers
// Also define the canonical REST contracts for future read-only M6 MCP tools:
// - GET  /api/v1/credit/risk            -> portfolio_get_credit_risk
// - GET  /api/v1/credit/collateral      -> portfolio_get_collateral
// - POST /api/v1/credit/stress          -> portfolio_stress_test
// - POST /api/v1/credit/simulate-trade  -> portfolio_simulate_trade
// - GET  /api/v1/credit/history         -> portfolio_get_credit_history

func (s *Server) handleGetCreditRisk(w http.ResponseWriter, r *http.Request) {
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.GetCreditRiskForFacility(r.Context(), r.URL.Query().Get("facilityId"), asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetCreditCollateral(w http.ResponseWriter, r *http.Request) {
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.GetCollateralForFacility(r.Context(), r.URL.Query().Get("facilityId"), asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetCreditHistory(w http.ResponseWriter, r *http.Request) {
	from, to, err := validateOptionalRange(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.GetCreditHistoryForFacility(r.Context(), r.URL.Query().Get("facilityId"), from, to)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStressTest(w http.ResponseWriter, r *http.Request) {
	var in credit.StressRequest
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if in.AsOf != "" {
		norm, err := validateOptionalAsOf(in.AsOf)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		in.AsOf = norm
	}
	res, err := s.credit.SimulateStress(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSimulateTrade(w http.ResponseWriter, r *http.Request) {
	var in credit.TradeSimulationRequest
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if in.AsOf != "" {
		norm, err := validateOptionalAsOf(in.AsOf)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		in.AsOf = norm
	}
	res, err := s.credit.SimulateTrade(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListLendingFactors(w http.ResponseWriter, r *http.Request) {
	items, err := s.credit.ListLendingFactors(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleUpsertLendingFactor(w http.ResponseWriter, r *http.Request) {
	var in credit.UpsertLendingFactorInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.UpsertLendingFactor(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListCreditRates(w http.ResponseWriter, r *http.Request) {
	items, err := s.credit.ListInterestRates(r.Context(), r.URL.Query().Get("facilityId"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleUpsertCreditRate(w http.ResponseWriter, r *http.Request) {
	var in credit.UpsertInterestRateInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.UpsertInterestRate(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListReportedSnapshots(w http.ResponseWriter, r *http.Request) {
	items, err := s.credit.ListReportedSnapshots(r.Context(), r.URL.Query().Get("facilityId"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleUpsertReportedSnapshot(w http.ResponseWriter, r *http.Request) {
	var in credit.UpsertReportedSnapshotInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.credit.UpsertReportedSnapshot(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListStressScenarios(w http.ResponseWriter, r *http.Request) {
	items, err := s.credit.ListScenarios(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleUpsertStressScenario(w http.ResponseWriter, r *http.Request) {
	var in credit.UpsertStressScenarioInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	in.IsPreset = false // user-created scenarios are always deletable custom scenarios
	res, err := s.credit.UpsertScenario(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleDeleteStressScenario(w http.ResponseWriter, r *http.Request) {
	if err := s.credit.DeleteScenario(r.Context(), r.PathValue("id")); err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
