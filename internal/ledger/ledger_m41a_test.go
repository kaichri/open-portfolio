package ledger_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/money"
)

func setupM41aLedgerFixture(t *testing.T) (*db.Store, *account.Service, *ledger.Service, *costbasis.Service, account.Account, account.Account, account.Account, account.Account, account.Account, account.Instrument) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m41a.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	accSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)

	cashA, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash A", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create cashA: %v", err)
	}
	cashB, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash B", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create cashB: %v", err)
	}
	depotA, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot A", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create depotA: %v", err)
	}
	depotB, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot B", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create depotB: %v", err)
	}
	creditAcct, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Credit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create creditAcct: %v", err)
	}
	isin := "DE000M41A001"
	inst, err := accSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		ISIN: &isin, Name: "M4.1a Synthetic ETF", AssetClass: account.AssetClassETF,
	})
	if err != nil {
		t.Fatalf("create inst: %v", err)
	}
	return store, accSvc, ledSvc, cbSvc, cashA, cashB, depotA, depotB, creditAcct, inst
}

// K05, K41, K46 / R5: Closed event validation matrix + persisted 4-decimal settlement invariant.
func TestK05K46R5LedgerInvariantsAndPersistedPrecision(t *testing.T) {
	ctx := context.Background()
	_, _, ledSvc, _, cashA, cashB, depotA, _, creditAcct, inst := setupM41aLedgerFixture(t)

	// 1. Negative DEPOSIT (-25) must be rejected with 422
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-01-02", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-25.00", Currency: "EUR"}},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: negative DEPOSIT (-25) was accepted")
	}

	// 2. Positive WITHDRAWAL (+25) must be rejected with 422
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventWithdrawal, TradeDate: "2025-01-02", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "25.00", Currency: "EUR"}},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: positive WITHDRAWAL (+25) was accepted")
	}

	// 3. CREDIT_DRAW between two CASH accounts (+80 / -80) must be rejected with 422
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2025-01-02", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "80.00", Currency: "EUR"},
			{AccountID: cashB.ID, LegRole: ledger.LegCash, Amount: "-80.00", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: CREDIT_DRAW between two CASH accounts was accepted")
	}

	// 4. Inverted CREDIT_REPAY (-70 on credit, +70 on cash) must be rejected with 422
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditRepay, TradeDate: "2025-01-02", PrimaryAccountID: creditAcct.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: creditAcct.ID, LegRole: ledger.LegCash, Amount: "-70.00", Currency: "EUR"},
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "70.00", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: inverted CREDIT_REPAY (-70 credit / +70 cash) was accepted")
	}

	// 5. Mixed-currency BUY (100 USD position, -100 EUR cash, no FX) must be rejected with 422
	qty1 := "1"
	p100 := "100.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: depotA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotA.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qty1, UnitPrice: &p100, Amount: "100.00", Currency: "USD"},
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-100.00", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: mixed-currency BUY (USD position / EUR cash without FX) was accepted")
	}

	// 6. Unknown EventType must return domain ValidationError (422), NOT raw SQLite CHECK error (500)
	_, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventType("UNKNOWN_BOGUS"), TradeDate: "2025-01-02", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "10.00", Currency: "EUR"}},
	}, "")
	if de, ok := domain.AsDomainError(err); !ok || de.Kind != domain.ErrKindValidation {
		t.Errorf("K05 FAIL: unknown event type returned %v (domain=%v), want ValidationError", err, ok)
	}

	// 7. K41: Invalid calendar date 2025-02-31 must be rejected with ValidationError
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-02-31", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "10.00", Currency: "EUR"}},
	}, ""); err == nil {
		t.Errorf("K41 FAIL: invalid tradeDate 2025-02-31 was accepted")
	}

	// 8. K46 / R5: 10.00004 + 0.00004 vs -10.00008 would persist 10.0000 + 0.0000 != 10.0001 -> MUST be rejected!
	pPrec := "10.00004"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: depotA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotA.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qty1, UnitPrice: &pPrec, Amount: "10.00004", Currency: "EUR"},
			{AccountID: cashA.ID, LegRole: ledger.LegFee, Amount: "0.00004", Currency: "EUR"},
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-10.00008", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K46 FAIL (R5): BUY with 5-decimal rounding discrepancy (10.00004 + 0.00004 vs -10.00008) was accepted")
	}
	// 9. K05 / R5: Valid CREDIT_DRAW (+80 cash, -80 credit), valid CREDIT_REPAY (-70 cash, +70 credit), and over-repayment rejected
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2025-01-03", PrimaryAccountID: creditAcct.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "80.00", Currency: "EUR"},
			{AccountID: creditAcct.ID, LegRole: ledger.LegCash, Amount: "-80.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Errorf("K05 FAIL: valid CREDIT_DRAW (+80/-80) was rejected: %v", err)
	}
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditRepay, TradeDate: "2025-01-04", PrimaryAccountID: creditAcct.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-70.00", Currency: "EUR"},
			{AccountID: creditAcct.ID, LegRole: ledger.LegCash, Amount: "70.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Errorf("K05 FAIL: valid CREDIT_REPAY (-70/+70) was rejected: %v", err)
	}
	// Remaining debt is -10.00 -> repaying +20.00 would push credit balance positive (+10.00) -> MUST be rejected!
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditRepay, TradeDate: "2025-01-05", PrimaryAccountID: creditAcct.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-20.00", Currency: "EUR"},
			{AccountID: creditAcct.ID, LegRole: ledger.LegCash, Amount: "20.00", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K05 FAIL: CREDIT_REPAY over-repayment beyond booked credit debt was accepted")
	}

	// 10. K20: SPLIT must be explicitly rejected with 422 instead of silent no-op
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSplit, TradeDate: "2025-01-06", PrimaryAccountID: depotA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotA.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qty1, Amount: "0.00", Currency: "EUR"},
		},
	}, ""); err == nil {
		t.Errorf("K20 FAIL: unsupported SPLIT event was silently accepted instead of controlled 422 rejection")
	}
}

// K02 / R2: Single-leg reversal of a paired transfer MUST be rejected; atomic group cancel/replace/concurrency preserve total = 800.
func TestK02R2SingleLegTransferReversalRejected(t *testing.T) {
	ctx := context.Background()

	assertBalances := func(t *testing.T, ledSvc *ledger.Service, cashA, cashB, wantA, wantB string) {
		t.Helper()
		balA, _ := ledSvc.GetAccountBalance(ctx, cashA)
		balB, _ := ledSvc.GetAccountBalance(ctx, cashB)
		if balA.CashByCcy["EUR"] != wantA || balB.CashByCcy["EUR"] != wantB {
			t.Fatalf("K02 FAIL (R2): got A=%s B=%s, want A=%s B=%s", balA.CashByCcy["EUR"], balB.CashByCcy["EUR"], wantA, wantB)
		}
	}

	t.Run("single_leg_rejected_and_group_cancel_and_replace", func(t *testing.T) {
		_, _, ledSvc, _, cashA, cashB, _, _, _, _ := setupM41aLedgerFixture(t)
		_, _, _ = ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "800.00", Currency: "EUR"}},
		}, "")
		tr, err := ledSvc.PostTransfer(ctx, ledger.TransferInput{
			TradeDate: "2025-01-02", FromAccountID: cashA.ID, ToAccountID: cashB.ID, Amount: "125.00", Currency: "EUR",
		})
		if err != nil {
			t.Fatalf("PostTransfer: %v", err)
		}

		if _, _, err := ledSvc.ReverseAndReplace(ctx, tr.OutgoingEvent.ID, ledger.RevisionInput{Reason: "half cancel"}, ""); err == nil {
			t.Errorf("K02 FAIL (R2): single-leg reversal of TRANSFER_OUT was allowed")
		}
		if _, _, err := ledSvc.ReverseAndReplace(ctx, tr.IncomingEvent.ID, ledger.RevisionInput{Reason: "half cancel in"}, ""); err == nil {
			t.Errorf("K02 FAIL (R2): single-leg reversal of TRANSFER_IN was allowed")
		}
		assertBalances(t, ledSvc, cashA.ID, cashB.ID, "675.00", "125.00")

		// Atomic group replace: 125 -> 50 => A=750, B=50
		repIn := ledger.TransferGroupRevisionInput{
			Reason: "correct amount 125->50",
			Replacement: &ledger.TransferInput{
				TradeDate: "2025-01-02", FromAccountID: cashA.ID, ToAccountID: cashB.ID, Amount: "50.00", Currency: "EUR",
			},
		}
		repRes, replayed, err := ledSvc.ReverseOrReplaceTransferGroup(ctx, tr.TransferGroupID, repIn, "grp-rev-1")
		if err != nil || replayed || repRes.ReplacementTransfer == nil {
			t.Fatalf("group replace failed: err=%v replayed=%v res=%+v", err, replayed, repRes)
		}
		assertBalances(t, ledSvc, cashA.ID, cashB.ID, "750.00", "50.00")

		// Retry with same Idempotency-Key replays cleanly
		repRes2, replayed2, err := ledSvc.ReverseOrReplaceTransferGroup(ctx, tr.TransferGroupID, repIn, "grp-rev-1")
		if err != nil || !replayed2 || repRes2.ReplacementTransfer.TransferGroupID != repRes.ReplacementTransfer.TransferGroupID {
			t.Fatalf("group replace idempotent replay failed: err=%v replayed=%v", err, replayed2)
		}
		assertBalances(t, ledSvc, cashA.ID, cashB.ID, "750.00", "50.00")

		// Atomic group cancel of replacement (50 -> 0) => A=800, B=0
		if _, _, err := ledSvc.ReverseOrReplaceTransferGroup(ctx, repRes.ReplacementTransfer.TransferGroupID, ledger.TransferGroupRevisionInput{
			Reason: "full cancel",
		}, "grp-cancel-2"); err != nil {
			t.Fatalf("group cancel failed: %v", err)
		}
		assertBalances(t, ledSvc, cashA.ID, cashB.ID, "800.00", "0.00")
	})

	t.Run("concurrent_group_revisions_at_most_one_active_replacement", func(t *testing.T) {
		_, _, ledSvc, _, cashA, cashB, _, _, _, _ := setupM41aLedgerFixture(t)
		_, _, _ = ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: cashA.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "800.00", Currency: "EUR"}},
		}, "")
		tr, err := ledSvc.PostTransfer(ctx, ledger.TransferInput{
			TradeDate: "2025-01-02", FromAccountID: cashA.ID, ToAccountID: cashB.ID, Amount: "125.00", Currency: "EUR",
		})
		if err != nil {
			t.Fatalf("PostTransfer: %v", err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		var mu sync.Mutex
		successes := 0
		for i, amt := range []string{"50.00", "60.00"} {
			wg.Add(1)
			go func(idx int, amount string) {
				defer wg.Done()
				<-start
				_, _, err := ledSvc.ReverseOrReplaceTransferGroup(ctx, tr.TransferGroupID, ledger.TransferGroupRevisionInput{
					Reason: "concurrent replace",
					Replacement: &ledger.TransferInput{
						TradeDate: "2025-01-02", FromAccountID: cashA.ID, ToAccountID: cashB.ID, Amount: amount, Currency: "EUR",
					},
				}, "conc-key-"+amount)
				if err == nil {
					mu.Lock()
					successes++
					mu.Unlock()
				}
			}(i, amt)
		}
		close(start)
		wg.Wait()

		if successes != 1 {
			t.Fatalf("K02 FAIL (R2 concurrency): expected exactly 1 winning group replacement, got %d", successes)
		}
		balA, _ := ledSvc.GetAccountBalance(ctx, cashA.ID)
		balB, _ := ledSvc.GetAccountBalance(ctx, cashB.ID)
		aDec, _ := money.Parse(balA.CashByCcy["EUR"])
		bDec, _ := money.Parse(balB.CashByCcy["EUR"])
		total, _ := aDec.Add(bDec)
		if !total.Equal(money.MustParse("800.00")) {
			t.Fatalf("K02 FAIL (R2 concurrency): total drifted to %s (A=%s B=%s)", total.CanonicalString(), aDec.CanonicalString(), bDec.CanonicalString())
		}
	})
}

// K20 / R14: Paired position transfer of 2 of 5 shares bought at 60 (market 100) must carry over cost 120 (total 300, 0 realized gain).
func TestK20R14PositionTransferPreservesFIFOCostBasis(t *testing.T) {
	ctx := context.Background()
	store, _, ledSvc, cbSvc, cashA, _, depotA, depotB, _, inst := setupM41aLedgerFixture(t)

	// Buy 5 @ 60 = 300 on Depot A
	q5 := "5"
	p60 := "60.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: depotA.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotA.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &q5, UnitPrice: &p60, Amount: "300.00", Currency: "EUR"},
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "-300.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Fatalf("buy 5@60: %v", err)
	}

	// Transfer 2 shares from Depot A -> Depot B at current market 100 (200 EUR market value) sharing transfer_group_id
	grp := "pos-transfer-r14"
	qNeg2 := "-2"
	qPos2 := "2"
	p100 := "100.00"
	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := ledSvc.PostEventTx(ctx, tx, ledger.PostEventInput{
			EventType: ledger.EventTransferOut, TradeDate: "2025-02-01", PrimaryAccountID: depotA.ID, SourceType: "MANUAL", TransferGroupID: &grp,
			Legs: []ledger.LegInput{
				{AccountID: depotA.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qNeg2, UnitPrice: &p100, Amount: "-200.00", Currency: "EUR"},
			},
		}); err != nil {
			return err
		}
		if _, err := ledSvc.PostEventTx(ctx, tx, ledger.PostEventInput{
			EventType: ledger.EventTransferIn, TradeDate: "2025-02-01", PrimaryAccountID: depotB.ID, SourceType: "MANUAL", TransferGroupID: &grp,
			Legs: []ledger.LegInput{
				{AccountID: depotB.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qPos2, UnitPrice: &p100, Amount: "200.00", Currency: "EUR"},
			},
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("position transfer: %v", err)
	}

	posA, _ := cbSvc.ListPositions(ctx, depotA.ID)
	posB, _ := cbSvc.ListPositions(ctx, depotB.ID)
	if len(posA) != 1 || len(posB) != 1 {
		t.Fatalf("expected 1 position in each depot, got A=%d B=%d", len(posA), len(posB))
	}
	if posA[0].CostBasisEUR != "180.00" || posB[0].CostBasisEUR != "120.00" {
		t.Fatalf("K20 FAIL (R14): expected Depot A cost=180.00 and Depot B cost=120.00 (total 300.00), got A=%s B=%s",
			posA[0].CostBasisEUR, posB[0].CostBasisEUR)
	}
	// Also verify original acquisition date 2025-01-02 was carried over to Depot B lot!
	lotsB, _ := cbSvc.ListLots(ctx, depotB.ID, inst.ID)
	if len(lotsB) != 1 || lotsB[0].AcquiredDate != "2025-01-02" {
		t.Fatalf("K20 FAIL (R14): expected Depot B lot acquiredDate=2025-01-02, got %+v", lotsB)
	}

	// Follow-up sell of 2 shares on Depot B at 110 (220 proceeds) MUST realize exactly +100.00 EUR (220 - 120 carryover cost)!
	p110 := "110.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2025-03-01", PrimaryAccountID: depotB.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotB.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: &qNeg2, UnitPrice: &p110, Amount: "220.00", Currency: "EUR"},
			{AccountID: cashA.ID, LegRole: ledger.LegCash, Amount: "220.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Fatalf("follow-up sell on Depot B: %v", err)
	}
	var realizedB string
	if err := store.ReadDB().QueryRowContext(ctx, `SELECT realized_pnl_eur FROM realized_pnl_entries WHERE account_id = ? AND instrument_id = ?`, depotB.ID, inst.ID).Scan(&realizedB); err != nil {
		t.Fatalf("query realized pnl on Depot B: %v", err)
	}
	if realizedB != "100.0000" {
		t.Fatalf("K20 FAIL (R14): follow-up sell on Depot B realized %s, want 100.0000 (220 proceeds - 120 carryover cost)", realizedB)
	}
}
