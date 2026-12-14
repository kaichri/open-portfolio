package costbasis

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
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
	AccountID       string `json:"accountId"`
	InstrumentID    string `json:"instrumentId"`
	InstrumentName  string `json:"instrumentName"`
	ISIN            string `json:"isin,omitempty"`
	AssetClass      string `json:"assetClass"`
	Quantity        string `json:"quantity"`
	CostBasisEUR    string `json:"costBasisEur"`
	AverageUnitCost string `json:"averageUnitCostEur"`
	RealizedPnLEUR  string `json:"realizedPnlEur"`
	RuleVersion     string `json:"ruleVersion"`
	OpenLotCount    int    `json:"openLotCount"`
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
	eventID         string
	eventType       string
	tradeDate       string
	transferGroupID sql.NullString
	legCurrency     string
	qty             money.Decimal
	grossEUR        money.Decimal
	feesEUR         money.Decimal
}

type acctInstKey struct {
	accountID    string
	instrumentID string
}

// RebuildAccountInstrumentTx deterministically rebuilds FIFO_V1 cost_basis_lots and realized_pnl_entries
// for the given (accountID, instrumentID) from all active POSTED ledger events inside the caller's transaction.
// Paired depot-to-depot position transfers (TRANSFER_OUT -> TRANSFER_IN) preserve original lot acquisition dates
// and exact FIFO cost basis via lot_transfer_carryovers and automatically rebuild downstream depots (K20 / R14).
func RebuildAccountInstrumentTx(ctx context.Context, tx *sql.Tx, accountID, instrumentID string) error {
	visited := map[acctInstKey]bool{}
	return rebuildAccountInstrumentRecursive(ctx, tx, accountID, instrumentID, visited)
}

func rebuildAccountInstrumentRecursive(ctx context.Context, tx *sql.Tx, accountID, instrumentID string, visited map[acctInstKey]bool) error {
	key := acctInstKey{accountID: accountID, instrumentID: instrumentID}
	if visited[key] {
		return nil
	}
	visited[key] = true

	// Deterministic chronological order over active (non-reversed) position-affecting events.
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.event_type, e.trade_date, e.transfer_group_id, l.currency, l.quantity, l.amount
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND e.event_type IN ('BUY', 'SELL', 'CRYPTO_SWAP', 'DIVIDEND', 'TRANSFER_IN', 'TRANSFER_OUT')
		  AND l.leg_role = 'POSITION'
		  AND l.account_id = ?
		  AND l.instrument_id = ?
		ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC, l.id ASC
	`, accountID, instrumentID)
	if err != nil {
		return fmt.Errorf("query active position events: %w", err)
	}

	var events []activePositionEvent
	for rows.Next() {
		var evID, evType, tradeDate, legCcy, qtyStr, amtStr string
		var tgID sql.NullString
		if err := rows.Scan(&evID, &evType, &tradeDate, &tgID, &legCcy, &qtyStr, &amtStr); err != nil {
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
			eventID:         evID,
			eventType:       evType,
			tradeDate:       tradeDate,
			transferGroupID: tgID,
			legCurrency:     legCcy,
			qty:             qty,
			grossEUR:        gross.Abs(),
			feesEUR:         money.Zero(),
		})
	}
	if err := rows.Close(); err != nil {
		return err
	}

	// K20: Before consuming any paired TRANSFER_IN, ensure upstream TRANSFER_OUT account has already
	// populated lot_transfer_carryovers for this transfer group.
	for _, ev := range events {
		if ev.eventType == "TRANSFER_IN" && ev.transferGroupID.Valid && ev.transferGroupID.String != "" {
			var fromAcctID string
			err := tx.QueryRowContext(ctx, `
				SELECT l.account_id
				FROM ledger_events e
				JOIN ledger_legs l ON l.event_id = e.id
				WHERE e.status = 'POSTED'
				  AND e.event_type = 'TRANSFER_OUT'
				  AND e.transfer_group_id = ?
				  AND l.leg_role = 'POSITION'
				  AND l.instrument_id = ?
				LIMIT 1
			`, ev.transferGroupID.String, instrumentID).Scan(&fromAcctID)
			if err == nil && fromAcctID != "" && fromAcctID != accountID {
				upstreamKey := acctInstKey{accountID: fromAcctID, instrumentID: instrumentID}
				if !visited[upstreamKey] {
					if err := rebuildAccountInstrumentRecursive(ctx, tx, fromAcctID, instrumentID, visited); err != nil {
						return err
					}
				}
			}
		}
	}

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
	// Clear prior outbound transfer carryovers from this (account, instrument) before recomputing them.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM lot_transfer_carryovers WHERE from_account_id = ? AND instrument_id = ?
	`, accountID, instrumentID); err != nil {
		return fmt.Errorf("clear lot_transfer_carryovers: %w", err)
	}

	// Fetch exact FEE legs for each event scoped to matching currency (never leaking cross-currency fees, K20).
	for i := range events {
		feeRows, err := tx.QueryContext(ctx, `
			SELECT amount FROM ledger_legs
			WHERE event_id = ? AND leg_role = 'FEE' AND currency = ?
			ORDER BY id ASC
		`, events[i].eventID, events[i].legCurrency)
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
	var downstreamRebuilds []acctInstKey
	downstreamSeen := map[acctInstKey]bool{}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	lotSeq := 0
	pnlSeq := 0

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
		case "TRANSFER_IN":
			if !ev.qty.IsPositive() {
				return domain.ValidationError("INVALID_ACQUIRE_QTY", "acquiring position quantity must be positive")
			}
			// K20 / R14: If this TRANSFER_IN is paired with an internal TRANSFER_OUT, carry over exact original lots!
			loadedCarryover := false
			if ev.transferGroupID.Valid && ev.transferGroupID.String != "" {
				cRows, err := tx.QueryContext(ctx, `
					SELECT acquired_date, quantity, cost_eur, unit_cost_eur
					FROM lot_transfer_carryovers
					WHERE in_event_id = ?
					ORDER BY seq_index ASC
				`, ev.eventID)
				if err != nil {
					return fmt.Errorf("query lot_transfer_carryovers: %w", err)
				}
				var carriedQty money.Decimal = money.Zero()
				var carried []*openLotState
				for cRows.Next() {
					var acqDate, qStr, cStr, uStr string
					if err := cRows.Scan(&acqDate, &qStr, &cStr, &uStr); err != nil {
						cRows.Close()
						return err
					}
					qDec, err := money.Parse(qStr)
					if err != nil {
						cRows.Close()
						return err
					}
					cDec, err := money.Parse(cStr)
					if err != nil {
						cRows.Close()
						return err
					}
					uDec, err := money.Parse(uStr)
					if err != nil {
						cRows.Close()
						return err
					}
					lotSeq++
					carried = append(carried, &openLotState{
						id:           fmt.Sprintf("%s:%s:%s:%06d", accountID, instrumentID, ev.eventID, lotSeq),
						eventID:      ev.eventID,
						acquiredDate: acqDate,
						initialQty:   qDec,
						remainingQty: qDec,
						initialCost:  cDec,
						remainingCst: cDec,
						unitCost:     uDec,
					})
					carriedQty, err = carriedQty.Add(qDec)
					if err != nil {
						cRows.Close()
						return err
					}
				}
				if err := cRows.Close(); err != nil {
					return err
				}
				if len(carried) > 0 {
					if !carriedQty.Equal(ev.qty) {
						return domain.ValidationError("TRANSFER_CARRYOVER_QTY_MISMATCH",
							fmt.Sprintf("transferred lot quantity %s does not match TRANSFER_IN quantity %s",
								carriedQty.CanonicalString(), ev.qty.CanonicalString()))
					}
					lots = append(lots, carried...)
					loadedCarryover = true
				}
			}
			if !loadedCarryover {
				// External unlinked TRANSFER_IN (e.g. external Coinbase wallet deposit): use leg's fair cost basis.
				totalCost, err := ev.grossEUR.Quantize(money.ScaleAmount)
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
				lotSeq++
				lots = append(lots, &openLotState{
					id:           fmt.Sprintf("%s:%s:%s:%06d", accountID, instrumentID, ev.eventID, lotSeq),
					eventID:      ev.eventID,
					acquiredDate: ev.tradeDate,
					initialQty:   ev.qty,
					remainingQty: ev.qty,
					initialCost:  totalCost,
					remainingCst: totalCost,
					unitCost:     unitCost,
				})
			}

		case "BUY", "DIVIDEND", "SWAP_ACQUIRE":
			if !ev.qty.IsPositive() {
				return domain.ValidationError("INVALID_ACQUIRE_QTY", "acquiring position quantity must be positive")
			}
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
			lotSeq++
			lots = append(lots, &openLotState{
				id:           fmt.Sprintf("%s:%s:%s:%06d", accountID, instrumentID, ev.eventID, lotSeq),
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

			type transferSlice struct {
				acquiredDate string
				qty          money.Decimal
				cost         money.Decimal
				unitCost     money.Decimal
			}
			var slices []transferSlice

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
				if effective == "TRANSFER_OUT" {
					uCost := lot.unitCost
					if takeQty.IsPositive() {
						if uc, err := takeCost.Div(takeQty); err == nil {
							if uq, err := uc.Quantize(money.ScalePrice); err == nil {
								uCost = uq
							}
						}
					}
					slices = append(slices, transferSlice{
						acquiredDate: lot.acquiredDate,
						qty:          takeQty,
						cost:         takeCost,
						unitCost:     uCost,
					})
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
				// K20 / R14: Persist carried-over FIFO lot slices for paired TRANSFER_IN and schedule downstream rebuild!
				if ev.transferGroupID.Valid && ev.transferGroupID.String != "" {
					var inEventID, toAcctID string
					err := tx.QueryRowContext(ctx, `
						SELECT e.id, l.account_id
						FROM ledger_events e
						JOIN ledger_legs l ON l.event_id = e.id
						WHERE e.status = 'POSTED'
						  AND e.event_type = 'TRANSFER_IN'
						  AND e.transfer_group_id = ?
						  AND l.leg_role = 'POSITION'
						  AND l.instrument_id = ?
						LIMIT 1
					`, ev.transferGroupID.String, instrumentID).Scan(&inEventID, &toAcctID)
					if err == nil && inEventID != "" && toAcctID != "" {
						for idx, sl := range slices {
							qStr, err := sl.qty.FormatQuantity12()
							if err != nil {
								return err
							}
							cStr, err := sl.cost.FormatAmount4()
							if err != nil {
								return err
							}
							uStr, err := sl.unitCost.FormatPrice8()
							if err != nil {
								return err
							}
							coID := fmt.Sprintf("%s:%s:%06d", ev.eventID, inEventID, idx)
							if _, err := tx.ExecContext(ctx, `
								INSERT INTO lot_transfer_carryovers (
									id, transfer_group_id, out_event_id, in_event_id,
									from_account_id, to_account_id, instrument_id,
									seq_index, acquired_date, quantity, cost_eur, unit_cost_eur, created_at
								) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
							`, coID, ev.transferGroupID.String, ev.eventID, inEventID,
								accountID, toAcctID, instrumentID,
								idx, sl.acquiredDate, qStr, cStr, uStr, now); err != nil {
								return fmt.Errorf("insert lot_transfer_carryovers: %w", err)
							}
						}
						dk := acctInstKey{accountID: toAcctID, instrumentID: instrumentID}
						if toAcctID != accountID && !downstreamSeen[dk] {
							downstreamSeen[dk] = true
							downstreamRebuilds = append(downstreamRebuilds, dk)
						}
					}
				}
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

			pnlSeq++
			pnlID := fmt.Sprintf("%s:%s:%s:%06d", accountID, instrumentID, ev.eventID, pnlSeq)
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO realized_pnl_entries (
					id, account_id, instrument_id, sell_event_id, rule_version,
					trade_date, quantity_sold, net_proceeds_eur, cost_basis_eur, realized_pnl_eur, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, pnlID, accountID, instrumentID, ev.eventID, RuleVersionFIFO,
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

	// Propagate lot carryovers to downstream depots if this account had outbound position transfers!
	for _, dk := range downstreamRebuilds {
		// Allow re-visiting downstream if it was not yet rebuilt after our updated carryovers.
		if !visited[dk] {
			if err := rebuildAccountInstrumentRecursive(ctx, tx, dk.accountID, dk.instrumentID, visited); err != nil {
				return err
			}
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
		ORDER BY acquired_date ASC, source_event_id ASC, id ASC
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
		ORDER BY trade_date ASC, sell_event_id ASC, id ASC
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
	query += " ORDER BY l.account_id ASC, l.instrument_id ASC, l.acquired_date ASC, l.id ASC"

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

// Queryable matches *sql.DB and *sql.Tx so historical FIFO can run inside a caller's read snapshot (K01/K11).
type Queryable interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// PositionKey uniquely identifies a holding slot per account and instrument.
type PositionKey struct {
	AccountID    string
	InstrumentID string
}

// AsOfPositionState holds exact historical FIFO state for a single (account, instrument) as of asOfDate (K01).
type AsOfPositionState struct {
	Quantity       money.Decimal
	CostBasisEUR   money.Decimal
	RealizedPnLEUR money.Decimal
	OpenLotCount   int
}

// ComputeAsOfTx deterministically replays active (status='POSTED') FIFO lots, paired transfer carryovers,
// and realized PnL strictly up to asOfDate using the caller's read transaction (zero writes, K01/R1/R1b).
func ComputeAsOfTx(ctx context.Context, q Queryable, asOfDate string) (map[PositionKey]AsOfPositionState, error) {
	// 1. Load matching FEE legs for active position events <= asOfDate in a single pass.
	feeQuery := `
		SELECT l.event_id, l.currency, l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.status = 'POSTED'
		  AND e.event_type IN ('BUY', 'SELL', 'CRYPTO_SWAP', 'DIVIDEND', 'TRANSFER_IN', 'TRANSFER_OUT')
		  AND l.leg_role = 'FEE'
	`
	var feeArgs []any
	if asOfDate != "" {
		feeQuery += " AND e.trade_date <= ?"
		feeArgs = append(feeArgs, asOfDate)
	}
	feeRows, err := q.QueryContext(ctx, feeQuery, feeArgs...)
	if err != nil {
		return nil, fmt.Errorf("query asOf fee legs: %w", err)
	}
	feesByEvCcy := map[string]money.Decimal{}
	for feeRows.Next() {
		var evID, ccy, amtStr string
		if err := feeRows.Scan(&evID, &ccy, &amtStr); err != nil {
			feeRows.Close()
			return nil, err
		}
		d, err := money.Parse(amtStr)
		if err != nil {
			feeRows.Close()
			return nil, err
		}
		k := evID + ":" + ccy
		if cur, ok := feesByEvCcy[k]; ok {
			feesByEvCcy[k], err = cur.Add(d)
		} else {
			feesByEvCcy[k] = d
		}
		if err != nil {
			feeRows.Close()
			return nil, err
		}
	}
	if err := feeRows.Err(); err != nil {
		feeRows.Close()
		return nil, err
	}
	feeRows.Close()

	// 2. Load all active POSITION legs <= asOfDate in deterministic chronological order.
	// Order TRANSFER_OUT before TRANSFER_IN on identical trade_date so paired carryovers are populated before consumption.
	posQuery := `
		SELECT e.id, e.event_type, e.trade_date, e.transfer_group_id,
		       l.account_id, l.instrument_id, l.currency, l.quantity, l.amount
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND e.event_type IN ('BUY', 'SELL', 'CRYPTO_SWAP', 'DIVIDEND', 'TRANSFER_IN', 'TRANSFER_OUT')
		  AND l.leg_role = 'POSITION'
		  AND l.instrument_id IS NOT NULL
	`
	var posArgs []any
	if asOfDate != "" {
		posQuery += " AND e.trade_date <= ?"
		posArgs = append(posArgs, asOfDate)
	}
	posQuery += `
		ORDER BY e.trade_date ASC,
		         CASE WHEN e.event_type = 'TRANSFER_OUT' THEN 0 WHEN e.event_type = 'TRANSFER_IN' THEN 1 ELSE 0 END ASC,
		         e.created_at ASC, e.id ASC, l.id ASC
	`
	rows, err := q.QueryContext(ctx, posQuery, posArgs...)
	if err != nil {
		return nil, fmt.Errorf("query asOf position legs: %w", err)
	}

	type replayRec struct {
		eventID    string
		eventType  string
		tradeDate  string
		groupID    string
		accountID  string
		instID     string
		currency   string
		qty        money.Decimal
		grossAbs   money.Decimal
	}
	var recs []replayRec
	for rows.Next() {
		var r replayRec
		var tg sql.NullString
		var qtyStr, amtStr string
		if err := rows.Scan(&r.eventID, &r.eventType, &r.tradeDate, &tg, &r.accountID, &r.instID, &r.currency, &qtyStr, &amtStr); err != nil {
			rows.Close()
			return nil, err
		}
		if tg.Valid {
			r.groupID = tg.String
		}
		qDec, err := money.Parse(qtyStr)
		if err != nil {
			rows.Close()
			return nil, err
		}
		aDec, err := money.Parse(amtStr)
		if err != nil {
			rows.Close()
			return nil, err
		}
		r.qty = qDec
		r.grossAbs = aDec.Abs()
		recs = append(recs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	type carrySlice struct {
		acquiredDate string
		qty          money.Decimal
		cost         money.Decimal
		unitCost     money.Decimal
	}
	lotsByKey := map[PositionKey][]*openLotState{}
	realizedByKey := map[PositionKey]money.Decimal{}
	carryByGroupInst := map[string][]carrySlice{}
	seenKeys := map[PositionKey]struct{}{}

	for _, ev := range recs {
		pk := PositionKey{AccountID: ev.accountID, InstrumentID: ev.instID}
		seenKeys[pk] = struct{}{}
		feesEUR, ok := feesByEvCcy[ev.eventID+":"+ev.currency]
		if !ok {
			feesEUR = money.Zero()
		}

		effective := ev.eventType
		if ev.eventType == "CRYPTO_SWAP" {
			if ev.qty.IsPositive() {
				effective = "SWAP_ACQUIRE"
			} else {
				effective = "SWAP_DISPOSE"
			}
		}

		switch effective {
		case "TRANSFER_IN":
			loaded := false
			if ev.groupID != "" {
				ck := ev.groupID + ":" + ev.instID
				if carried := carryByGroupInst[ck]; len(carried) > 0 {
					for _, cs := range carried {
						lotsByKey[pk] = append(lotsByKey[pk], &openLotState{
							acquiredDate: cs.acquiredDate,
							initialQty:   cs.qty,
							remainingQty: cs.qty,
							initialCost:  cs.cost,
							remainingCst: cs.cost,
							unitCost:     cs.unitCost,
						})
					}
					loaded = true
				}
			}
			if !loaded && ev.qty.IsPositive() {
				totalCost, err := ev.grossAbs.Quantize(money.ScaleAmount)
				if err != nil {
					return nil, err
				}
				unitCost, err := totalCost.Div(ev.qty)
				if err != nil {
					return nil, err
				}
				unitCost, err = unitCost.Quantize(money.ScalePrice)
				if err != nil {
					return nil, err
				}
				lotsByKey[pk] = append(lotsByKey[pk], &openLotState{
					acquiredDate: ev.tradeDate,
					initialQty:   ev.qty,
					remainingQty: ev.qty,
					initialCost:  totalCost,
					remainingCst: totalCost,
					unitCost:     unitCost,
				})
			}

		case "BUY", "DIVIDEND", "SWAP_ACQUIRE":
			if !ev.qty.IsPositive() {
				continue
			}
			totalCost := ev.grossAbs
			if effective == "BUY" {
				var err error
				totalCost, err = ev.grossAbs.Add(feesEUR)
				if err != nil {
					return nil, err
				}
			}
			totalCost, err := totalCost.Quantize(money.ScaleAmount)
			if err != nil {
				return nil, err
			}
			unitCost, err := totalCost.Div(ev.qty)
			if err != nil {
				return nil, err
			}
			unitCost, err = unitCost.Quantize(money.ScalePrice)
			if err != nil {
				return nil, err
			}
			lotsByKey[pk] = append(lotsByKey[pk], &openLotState{
				acquiredDate: ev.tradeDate,
				initialQty:   ev.qty,
				remainingQty: ev.qty,
				initialCost:  totalCost,
				remainingCst: totalCost,
				unitCost:     unitCost,
			})

		case "SELL", "TRANSFER_OUT", "SWAP_DISPOSE":
			qtyToSell := ev.qty.Abs()
			if !qtyToSell.IsPositive() {
				continue
			}
			remainingToMatch := qtyToSell
			consumedCost := money.Zero()
			var carriedOut []carrySlice

			for _, lot := range lotsByKey[pk] {
				if remainingToMatch.IsZero() {
					break
				}
				if lot.remainingQty.IsZero() {
					continue
				}
				var takeQty, takeCost money.Decimal
				if lot.remainingQty.Compare(remainingToMatch) <= 0 {
					takeQty = lot.remainingQty
					takeCost = lot.remainingCst
					lot.remainingQty = money.Zero()
					lot.remainingCst = money.Zero()
				} else {
					takeQty = remainingToMatch
					ratio, err := takeQty.Div(lot.remainingQty)
					if err != nil {
						return nil, err
					}
					partCost, err := lot.remainingCst.Mul(ratio)
					if err != nil {
						return nil, err
					}
					takeCost, err = partCost.Quantize(money.ScaleAmount)
					if err != nil {
						return nil, err
					}
					lot.remainingQty, err = lot.remainingQty.Sub(takeQty)
					if err != nil {
						return nil, err
					}
					lot.remainingCst, err = lot.remainingCst.Sub(takeCost)
					if err != nil {
						return nil, err
					}
				}
				consumedCost, err = consumedCost.Add(takeCost)
				if err != nil {
					return nil, err
				}
				remainingToMatch, err = remainingToMatch.Sub(takeQty)
				if err != nil {
					return nil, err
				}
				if effective == "TRANSFER_OUT" {
					uCost, err := takeCost.Div(takeQty)
					if err != nil {
						return nil, err
					}
					uCost, err = uCost.Quantize(money.ScalePrice)
					if err != nil {
						return nil, err
					}
					carriedOut = append(carriedOut, carrySlice{
						acquiredDate: lot.acquiredDate,
						qty:          takeQty,
						cost:         takeCost,
						unitCost:     uCost,
					})
				}
			}

			if effective == "TRANSFER_OUT" && ev.groupID != "" && len(carriedOut) > 0 {
				ck := ev.groupID + ":" + ev.instID
				carryByGroupInst[ck] = append(carryByGroupInst[ck], carriedOut...)
			}
			if effective == "SELL" || effective == "SWAP_DISPOSE" {
				netProceeds, err := ev.grossAbs.Sub(feesEUR)
				if err != nil {
					return nil, err
				}
				netProceeds, err = netProceeds.Quantize(money.ScaleAmount)
				if err != nil {
					return nil, err
				}
				consumedCost, err = consumedCost.Quantize(money.ScaleAmount)
				if err != nil {
					return nil, err
				}
				pnl, err := netProceeds.Sub(consumedCost)
				if err != nil {
					return nil, err
				}
				pnl, err = pnl.Quantize(money.ScaleAmount)
				if err != nil {
					return nil, err
				}
				cur, ok := realizedByKey[pk]
				if !ok {
					cur = money.Zero()
				}
				realizedByKey[pk], err = cur.Add(pnl)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	out := make(map[PositionKey]AsOfPositionState, len(seenKeys))
	for pk := range seenKeys {
		qty := money.Zero()
		cost := money.Zero()
		openCount := 0
		for _, lot := range lotsByKey[pk] {
			if lot.remainingQty.IsZero() {
				continue
			}
			openCount++
			qty, err = qty.Add(lot.remainingQty)
			if err != nil {
				return nil, err
			}
			cost, err = cost.Add(lot.remainingCst)
			if err != nil {
				return nil, err
			}
		}
		realized, ok := realizedByKey[pk]
		if !ok {
			realized = money.Zero()
		}
		out[pk] = AsOfPositionState{
			Quantity:       qty,
			CostBasisEUR:   cost,
			RealizedPnLEUR: realized,
			OpenLotCount:   openCount,
		}
	}
	return out, nil
}

// ListPositionsAsOf returns FIFO position summaries for an account (or all accounts) strictly as of asOfDate (K01).
func (s *Service) ListPositionsAsOf(ctx context.Context, accountID, asOfDate string) ([]PositionSummary, error) {
	if asOfDate == "" {
		return s.ListPositions(ctx, accountID)
	}
	var out []PositionSummary
	err := s.store.WithReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		states, err := ComputeAsOfTx(ctx, tx, asOfDate)
		if err != nil {
			return err
		}
		// Load instrument metadata inside same read tx
		type instInfo struct {
			name       string
			isin       string
			assetClass string
		}
		instMap := map[string]instInfo{}
		rows, err := tx.QueryContext(ctx, `SELECT id, name, COALESCE(isin, ''), asset_class FROM instruments`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var info instInfo
			if err := rows.Scan(&id, &info.name, &info.isin, &info.assetClass); err != nil {
				rows.Close()
				return err
			}
			instMap[id] = info
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for pk, st := range states {
			if accountID != "" && pk.AccountID != accountID {
				continue
			}
			info := instMap[pk.InstrumentID]
			qtyStr, err := st.Quantity.FormatQuantity12()
			if err != nil {
				return err
			}
			costStr, err := st.CostBasisEUR.FormatAmount2()
			if err != nil {
				return err
			}
			pnlStr, err := st.RealizedPnLEUR.FormatAmount2()
			if err != nil {
				return err
			}
			avgStr := "0.00000000"
			if st.Quantity.IsPositive() {
				avg, err := st.CostBasisEUR.Div(st.Quantity)
				if err != nil {
					return err
				}
				avgStr, err = avg.FormatPrice8()
				if err != nil {
					return err
				}
			}
			out = append(out, PositionSummary{
				AccountID:       pk.AccountID,
				InstrumentID:    pk.InstrumentID,
				InstrumentName:  info.name,
				ISIN:            info.isin,
				AssetClass:      info.assetClass,
				Quantity:        qtyStr,
				CostBasisEUR:    costStr,
				AverageUnitCost: avgStr,
				RealizedPnLEUR:  pnlStr,
				RuleVersion:     RuleVersionFIFO,
				OpenLotCount:    st.OpenLotCount,
			})
		}
		return nil
	})
	return out, err
}
