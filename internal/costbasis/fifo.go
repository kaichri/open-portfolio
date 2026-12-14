package costbasis

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

const RuleVersionFIFO = "FIFO_V1"

type Lot struct {
	ID                string `json:"id"`
	AccountID         string `json:"accountId"`
	InstrumentID      string `json:"instrumentId"`
	SourceEventID     string `json:"sourceEventId"`
	RuleVersion       string `json:"ruleVersion"`
	AcquiredDate      string `json:"acquiredDate"`
	InitialQuantity   string `json:"initialQuantity"`
	RemainingQuantity string `json:"remainingQuantity"`
	InitialCostEUR    string `json:"initialCostEur"`
	RemainingCostEUR  string `json:"remainingCostEur"`
	UnitCostEUR       string `json:"unitCostEur"`
}

type RealizedPnL struct {
	ID             string `json:"id"`
	AccountID      string `json:"accountId"`
	InstrumentID   string `json:"instrumentId"`
	SellEventID    string `json:"sellEventId"`
	RuleVersion    string `json:"ruleVersion"`
	TradeDate      string `json:"tradeDate"`
	QuantitySold   string `json:"quantitySold"`
	NetProceedsEUR string `json:"netProceedsEur"`
	CostBasisEUR   string `json:"costBasisEur"`
	RealizedPnLEUR string `json:"realizedPnlEur"`
}

type PositionSummary struct {
	AccountID         string `json:"accountId"`
	InstrumentID      string `json:"instrumentId"`
	InstrumentName    string `json:"instrumentName"`
	ISIN              string `json:"isin,omitempty"`
	AssetClass        string `json:"assetClass"`
	Quantity          string `json:"quantity"`
	CostBasisEUR      string `json:"costBasisEur"`
	AverageUnitCost   string `json:"averageUnitCostEur"`
	RealizedPnLEUR    string `json:"realizedPnlEur"`
	RuleVersion       string `json:"ruleVersion"`
	OpenLotCount      int    `json:"openLotCount"`
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

type openLotState struct {
	id           string
	eventID      string
	acquiredDate string
	initialQty   money.Decimal
	remainingQty money.Decimal
	initialCost  money.Decimal
	remainingCst money.Decimal
	unitCost     money.Decimal
}

type activePositionEvent struct {
	eventID   string
	eventType string
	tradeDate string
	qty       money.Decimal
	grossEUR  money.Decimal
	feesEUR   money.Decimal
}

// RebuildAccountInstrumentTx deterministically rebuilds FIFO_V1 cost_basis_lots and realized_pnl_entries
// for the given (accountID, instrumentID) from all active POSTED ledger events inside the caller's transaction.
func RebuildAccountInstrumentTx(ctx context.Context, tx *sql.Tx, accountID, instrumentID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM cost_basis_lots WHERE account_id = ? AND instrument_id = ? AND rule_version = ?
	`, accountID, instrumentID, RuleVersionFIFO); err != nil {
		return fmt.Errorf("clear cost_basis_lots: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM realized_pnl_entries WHERE account_id = ? AND instrument_id = ? AND rule_version = ?
	`, accountID, instrumentID, RuleVersionFIFO); err != nil {
		return fmt.Errorf("clear realized_pnl_entries: %w", err)
	}

	// Deterministic chronological order over active (non-reversed) position-affecting events.
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.event_type, e.trade_date, l.quantity, l.amount
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND e.event_type IN ('BUY', 'SELL', 'CRYPTO_SWAP', 'DIVIDEND', 'TRANSFER_IN', 'TRANSFER_OUT')
		  AND l.leg_role = 'POSITION'
		  AND l.account_id = ?
		  AND l.instrument_id = ?
		ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC
	`, accountID, instrumentID)
	if err != nil {
		return fmt.Errorf("query active position events: %w", err)
	}

	var events []activePositionEvent
	for rows.Next() {
		var evID, evType, tradeDate, qtyStr, amtStr string
		if err := rows.Scan(&evID, &evType, &tradeDate, &qtyStr, &amtStr); err != nil {
			rows.Close()
			return err
		}
		qty, err := money.Parse(qtyStr)
		if err != nil {
			rows.Close()
			return err
		}
		gross, err := money.Parse(amtStr)
		if err != nil {
			rows.Close()
			return err
		}
		events = append(events, activePositionEvent{
			eventID:   evID,
			eventType: evType,
			tradeDate: tradeDate,
			qty:       qty,
			grossEUR:  gross.Abs(),
			feesEUR:   money.Zero(),
		})
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// Fetch exact FEE legs for each event using Go Decimal arithmetic (never SQL SUM).
	for i := range events {
		feeRows, err := tx.QueryContext(ctx, `
			SELECT amount FROM ledger_legs WHERE event_id = ? AND leg_role = 'FEE'
		`, events[i].eventID)
		if err != nil {
			return fmt.Errorf("query fee legs: %w", err)
		}
		feeTotal := money.Zero()
		for feeRows.Next() {
			var fStr string
			if err := feeRows.Scan(&fStr); err != nil {
				feeRows.Close()
				return err
			}
			fDec, err := money.Parse(fStr)
			if err != nil {
				feeRows.Close()
				return err
			}
			feeTotal, err = feeTotal.Add(fDec)
			if err != nil {
				feeRows.Close()
				return err
			}
		}
		if err := feeRows.Close(); err != nil {
			return err
		}
		events[i].feesEUR = feeTotal
	}

	var lots []*openLotState
	now := time.Now().UTC().Format(time.RFC3339Nano)

	for _, ev := range events {
		effective := ev.eventType
		if ev.eventType == "CRYPTO_SWAP" {
			if ev.qty.IsPositive() {
				effective = "SWAP_ACQUIRE"
			} else {
				effective = "SWAP_DISPOSE"
			}
		}

		switch effective {
		case "BUY", "DIVIDEND", "SWAP_ACQUIRE", "TRANSFER_IN":
			if !ev.qty.IsPositive() {
				return domain.ValidationError("INVALID_ACQUIRE_QTY", "acquiring position quantity must be positive")
			}
			// Acquisition cost:
			// - BUY adds acquisition fees (M0 contract).
			// - SWAP_ACQUIRE / DIVIDEND (staking reward) / TRANSFER_IN use exact fair/net EUR value without double-counting swap disposal fees.
			totalCost := ev.grossEUR
			if effective == "BUY" {
				var err error
				totalCost, err = ev.grossEUR.Add(ev.feesEUR)
				if err != nil {
					return err
				}
			}
			totalCost, err := totalCost.Quantize(money.ScaleAmount)
			if err != nil {
				return err
			}
			unitCost, err := totalCost.Div(ev.qty)
			if err != nil {
				return err
			}
			unitCost, err = unitCost.Quantize(money.ScalePrice)
			if err != nil {
				return err
			}
			lots = append(lots, &openLotState{
				id:           uuid.NewString(),
				eventID:      ev.eventID,
				acquiredDate: ev.tradeDate,
				initialQty:   ev.qty,
				remainingQty: ev.qty,
				initialCost:  totalCost,
				remainingCst: totalCost,
				unitCost:     unitCost,
			})

		case "SELL", "SWAP_DISPOSE", "TRANSFER_OUT":
			sellQty := ev.qty.Abs()
			if !sellQty.IsPositive() {
				return domain.ValidationError("INVALID_SELL_QTY", "SELL/disposal position quantity must be non-zero")
			}
			toConsume := sellQty
			consumedCost := money.Zero()

			for _, lot := range lots {
				if toConsume.IsZero() {
					break
				}
				if lot.remainingQty.IsZero() {
					continue
				}
				var takeQty, takeCost money.Decimal
				if lot.remainingQty.Compare(toConsume) <= 0 {
					// Full exhaustion of this lot: take exact remaining cost to prevent rounding drift.
					takeQty = lot.remainingQty
					takeCost = lot.remainingCst
					lot.remainingQty = money.Zero()
					lot.remainingCst = money.Zero()
				} else {
					takeQty = toConsume
					ratio, err := takeQty.Div(lot.initialQty)
					if err != nil {
						return err
					}
					rawCost, err := lot.initialCost.Mul(ratio)
					if err != nil {
						return err
					}
					takeCost, err = rawCost.Quantize(money.ScaleAmount)
					if err != nil {
						return err
					}
					lot.remainingQty, err = lot.remainingQty.Sub(takeQty)
					if err != nil {
						return err
					}
					lot.remainingCst, err = lot.remainingCst.Sub(takeCost)
					if err != nil {
						return err
					}
				}
				consumedCost, err = consumedCost.Add(takeCost)
				if err != nil {
					return err
				}
				toConsume, err = toConsume.Sub(takeQty)
				if err != nil {
					return err
				}
			}

			if !toConsume.IsZero() {
				return domain.ValidationError("INSUFFICIENT_POSITION_FOR_SELL",
					fmt.Sprintf("cannot dispose %s units: short by %s units", sellQty.CanonicalString(), toConsume.CanonicalString()))
			}

			if effective == "TRANSFER_OUT" {
				// Pure self-transfer reduces lots without creating a realized gain/loss entry.
				continue
			}

			// Net proceeds before personal tax = gross - disposal fees.
			netProceeds, err := ev.grossEUR.Sub(ev.feesEUR)
			if err != nil {
				return err
			}
			netProceeds, err = netProceeds.Quantize(money.ScaleAmount)
			if err != nil {
				return err
			}
			consumedCost, err = consumedCost.Quantize(money.ScaleAmount)
			if err != nil {
				return err
			}
			realizedPnL, err := netProceeds.Sub(consumedCost)
			if err != nil {
				return err
			}
			realizedPnL, err = realizedPnL.Quantize(money.ScaleAmount)
			if err != nil {
				return err
			}

			qtyStr, err := sellQty.FormatQuantity12()
			if err != nil {
				return err
			}
			procStr, err := netProceeds.FormatAmount4()
			if err != nil {
				return err
			}
			costStr, err := consumedCost.FormatAmount4()
			if err != nil {
				return err
			}
			pnlStr, err := realizedPnL.FormatAmount4()
			if err != nil {
				return err
			}

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO realized_pnl_entries (
					id, account_id, instrument_id, sell_event_id, rule_version,
					trade_date, quantity_sold, net_proceeds_eur, cost_basis_eur, realized_pnl_eur, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, uuid.NewString(), accountID, instrumentID, ev.eventID, RuleVersionFIFO,
				ev.tradeDate, qtyStr, procStr, costStr, pnlStr, now); err != nil {
				return fmt.Errorf("insert realized_pnl_entries: %w", err)
			}
		}
	}

	for _, lot := range lots {
		initQtyStr, err := lot.initialQty.FormatQuantity12()
		if err != nil {
			return err
		}
		remQtyStr, err := lot.remainingQty.FormatQuantity12()
		if err != nil {
			return err
		}
		initCostStr, err := lot.initialCost.FormatAmount4()
		if err != nil {
			return err
		}
		remCostStr, err := lot.remainingCst.FormatAmount4()
		if err != nil {
			return err
		}
		unitCostStr, err := lot.unitCost.FormatPrice8()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO cost_basis_lots (
				id, account_id, instrument_id, source_event_id, rule_version,
				acquired_date, initial_quantity, remaining_quantity,
				initial_cost_eur, remaining_cost_eur, unit_cost_eur, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, lot.id, accountID, instrumentID, lot.eventID, RuleVersionFIFO,
			lot.acquiredDate, initQtyStr, remQtyStr, initCostStr, remCostStr, unitCostStr, now); err != nil {
			return fmt.Errorf("insert cost_basis_lots: %w", err)
		}
	}
	return nil
}

func (s *Service) ListLots(ctx context.Context, accountID, instrumentID string) ([]Lot, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, account_id, instrument_id, source_event_id, rule_version,
		       acquired_date, initial_quantity, remaining_quantity,
		       initial_cost_eur, remaining_cost_eur, unit_cost_eur
		FROM cost_basis_lots
		WHERE account_id = ? AND instrument_id = ?
		ORDER BY acquired_date ASC, id ASC
	`, accountID, instrumentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lot
	for rows.Next() {
		var l Lot
		if err := rows.Scan(&l.ID, &l.AccountID, &l.InstrumentID, &l.SourceEventID, &l.RuleVersion,
			&l.AcquiredDate, &l.InitialQuantity, &l.RemainingQuantity,
			&l.InitialCostEUR, &l.RemainingCostEUR, &l.UnitCostEUR); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Service) ListRealizedPnL(ctx context.Context, accountID, instrumentID string) ([]RealizedPnL, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, account_id, instrument_id, sell_event_id, rule_version,
		       trade_date, quantity_sold, net_proceeds_eur, cost_basis_eur, realized_pnl_eur
		FROM realized_pnl_entries
		WHERE account_id = ? AND instrument_id = ?
		ORDER BY trade_date ASC, id ASC
	`, accountID, instrumentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RealizedPnL
	for rows.Next() {
		var r RealizedPnL
		if err := rows.Scan(&r.ID, &r.AccountID, &r.InstrumentID, &r.SellEventID, &r.RuleVersion,
			&r.TradeDate, &r.QuantitySold, &r.NetProceedsEUR, &r.CostBasisEUR, &r.RealizedPnLEUR); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListPositions computes deterministic positions and FIFO cost basis across optional account filter in Go Decimal math.
func (s *Service) ListPositions(ctx context.Context, accountID string) ([]PositionSummary, error) {
	query := `
		SELECT l.account_id, l.instrument_id, i.name, COALESCE(i.isin, ''), i.asset_class,
		       l.remaining_quantity, l.remaining_cost_eur
		FROM cost_basis_lots l
		JOIN instruments i ON i.id = l.instrument_id
	`
	var args []any
	if accountID != "" {
		query += " WHERE l.account_id = ?"
		args = append(args, accountID)
	}
	query += " ORDER BY l.account_id ASC, l.instrument_id ASC, l.acquired_date ASC"

	rows, err := s.store.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type key struct{ acct, inst string }
	type agg struct {
		summary PositionSummary
		qty     money.Decimal
		cost    money.Decimal
		pnl     money.Decimal
	}
	byKey := map[key]*agg{}
	var order []key

	for rows.Next() {
		var acct, inst, name, isin, assetClass, remQtyStr, remCostStr string
		if err := rows.Scan(&acct, &inst, &name, &isin, &assetClass, &remQtyStr, &remCostStr); err != nil {
			return nil, err
		}
		k := key{acct, inst}
		a, ok := byKey[k]
		if !ok {
			a = &agg{
				summary: PositionSummary{
					AccountID:      acct,
					InstrumentID:   inst,
					InstrumentName: name,
					ISIN:           isin,
					AssetClass:     assetClass,
					RuleVersion:    RuleVersionFIFO,
				},
				qty:  money.Zero(),
				cost: money.Zero(),
				pnl:  money.Zero(),
			}
			byKey[k] = a
			order = append(order, k)
		}
		q, err := money.Parse(remQtyStr)
		if err != nil {
			return nil, err
		}
		c, err := money.Parse(remCostStr)
		if err != nil {
			return nil, err
		}
		if q.IsPositive() {
			a.summary.OpenLotCount++
		}
		a.qty, err = a.qty.Add(q)
		if err != nil {
			return nil, err
		}
		a.cost, err = a.cost.Add(c)
		if err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Add realized PnL per (account, instrument) using Go Decimal arithmetic.
	pnlQuery := `SELECT account_id, instrument_id, realized_pnl_eur FROM realized_pnl_entries`
	var pnlArgs []any
	if accountID != "" {
		pnlQuery += " WHERE account_id = ?"
		pnlArgs = append(pnlArgs, accountID)
	}
	pnlRows, err := s.store.ReadDB().QueryContext(ctx, pnlQuery, pnlArgs...)
	if err != nil {
		return nil, err
	}
	defer pnlRows.Close()
	for pnlRows.Next() {
		var acct, inst, pnlStr string
		if err := pnlRows.Scan(&acct, &inst, &pnlStr); err != nil {
			return nil, err
		}
		k := key{acct, inst}
		if a, ok := byKey[k]; ok {
			p, err := money.Parse(pnlStr)
			if err != nil {
				return nil, err
			}
			a.pnl, err = a.pnl.Add(p)
			if err != nil {
				return nil, err
			}
		}
	}
	if err := pnlRows.Err(); err != nil {
		return nil, err
	}

	out := make([]PositionSummary, 0, len(order))
	for _, k := range order {
		a := byKey[k]
		qtyStr, err := a.qty.FormatQuantity12()
		if err != nil {
			return nil, err
		}
		costStr, err := a.cost.FormatAmount2()
		if err != nil {
			return nil, err
		}
		pnlStr, err := a.pnl.FormatAmount2()
		if err != nil {
			return nil, err
		}
		avgStr := "0.00000000"
		if a.qty.IsPositive() {
			avg, err := a.cost.Div(a.qty)
			if err != nil {
				return nil, err
			}
			avgStr, err = avg.FormatPrice8()
			if err != nil {
				return nil, err
			}
		}
		a.summary.Quantity = qtyStr
		a.summary.CostBasisEUR = costStr
		a.summary.AverageUnitCost = avgStr
		a.summary.RealizedPnLEUR = pnlStr
		out = append(out, a.summary)
	}
	return out, nil
}
