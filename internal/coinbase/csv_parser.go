package coinbase

import (
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"strings"

	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
)

var (
	convertNotesRE = regexp.MustCompile(`(?i)Converted\s+([0-9.,]+)\s+([A-Z0-9]+)\s+to\s+([0-9.,]+)\s+([A-Z0-9]+)`)
)

// ParseCoinbaseCSV parses a Coinbase transaction history CSV export (fallback for missing API history or App-track gaps).
// Supports standard Coinbase statement headers (with optional preamble lines), comma or semicolon delimiter,
// and exact apd/v3 decimal parsing for buys, recurring buys, sells, swaps/converts, staking rewards, deposits, withdrawals, and transfers.
func ParseCoinbaseCSV(raw []byte, filename string) ([]ExternalTransaction, error) {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	headerIdx := -1
	delimiter := ','
	for i, ln := range lines {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "timestamp") && strings.Contains(lower, "transaction type") && strings.Contains(lower, "asset") {
			headerIdx = i
			if strings.Count(trimmed, ";") > strings.Count(trimmed, ",") {
				delimiter = ';'
			}
			break
		}
	}
	if headerIdx < 0 {
		return nil, domain.ValidationError("UNSUPPORTED_COINBASE_CSV",
			"CSV header with Timestamp, Transaction Type, and Asset was not found")
	}

	body := strings.Join(lines[headerIdx:], "\n")
	r := csv.NewReader(strings.NewReader(body))
	r.Comma = delimiter
	r.TrimLeadingSpace = true
	r.FieldsPerRecord = -1

	header, err := r.Read()
	if err != nil {
		return nil, domain.ValidationError("CSV_UNREADABLE", "could not read Coinbase CSV header")
	}
	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[normalizeCSVCol(h)] = i
	}

	get := func(row []string, keys ...string) string {
		for _, k := range keys {
			if idx, ok := colIdx[k]; ok && idx < len(row) {
				v := strings.TrimSpace(row[idx])
				if v != "" {
					return v
				}
			}
		}
		return ""
	}

	var out []ExternalTransaction
	rowNum := headerIdx + 1
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		rowNum++
		if err != nil {
			return nil, domain.ValidationError("CSV_ROW_ERROR", fmt.Sprintf("invalid CSV syntax at row %d: %v", rowNum, err))
		}
		if len(row) == 0 || strings.TrimSpace(strings.Join(row, "")) == "" {
			continue
		}

		ts := get(row, "timestamp")
		txTypeRaw := get(row, "transaction type")
		asset := strings.ToUpper(get(row, "asset"))
		qtyRaw := get(row, "quantity transacted")
		if ts == "" || txTypeRaw == "" || asset == "" || qtyRaw == "" {
			continue
		}

		tradeDate := extractISODate(ts)
		if tradeDate == "" {
			return nil, domain.ValidationError("INVALID_TIMESTAMP", fmt.Sprintf("row %d: invalid timestamp %q", rowNum, ts))
		}
		observedAt := ts
		if len(observedAt) == 10 {
			observedAt = observedAt + "T00:00:00Z"
		}

		kind, ok := mapCSVTxKind(txTypeRaw)
		if !ok {
			return nil, domain.ValidationError("UNSUPPORTED_COINBASE_TX_TYPE",
				fmt.Sprintf("row %d: unsupported Coinbase transaction type %q", rowNum, txTypeRaw))
		}

		qtyDec, err := parseCleanDecimal(qtyRaw)
		if err != nil || qtyDec.IsZero() {
			return nil, domain.ValidationError("INVALID_QUANTITY", fmt.Sprintf("row %d: invalid quantity %q", rowNum, qtyRaw))
		}
		qtyAbs := qtyDec.Abs()
		qtyStr, _ := qtyAbs.FormatQuantity12()

		spotDec := parseZeroableCleanDecimal(get(row, "spot price at transaction", "price at transaction"))
		subDec := parseZeroableCleanDecimal(get(row, "subtotal")).Abs()
		feeDec := parseZeroableCleanDecimal(get(row, "fees and/or spread", "fees")).Abs()
		totalDec := parseZeroableCleanDecimal(get(row, "total (inclusive of fees and/or spread)", "total")).Abs()

		// Derive missing subtotal or total deterministically in apd/v3.
		if subDec.IsZero() && !spotDec.IsZero() {
			subDec, _ = qtyAbs.Mul(spotDec)
			subDec, _ = subDec.Quantize(money.ScaleSettlement)
		}
		if subDec.IsZero() && !totalDec.IsZero() {
			if kind == KindBuy || kind == KindRecurringBuy {
				subDec, _ = totalDec.Sub(feeDec)
			} else {
				subDec, _ = totalDec.Add(feeDec)
			}
		}
		if totalDec.IsZero() && !subDec.IsZero() {
			if kind == KindBuy || kind == KindRecurringBuy {
				totalDec, _ = subDec.Add(feeDec)
			} else if kind == KindSell || kind == KindSwap {
				totalDec, _ = subDec.Sub(feeDec)
			} else {
				totalDec = subDec
			}
		}
		if spotDec.IsZero() && !subDec.IsZero() && qtyAbs.IsPositive() {
			spotDec, _ = subDec.Div(qtyAbs)
			spotDec, _ = spotDec.Quantize(money.ScalePrice)
		}

		// Ensure EUR settlement precision (scale 2 HALF_UP) so ledger invariants always match cleanly.
		subDec, _ = subDec.Quantize(money.ScaleSettlement)
		feeDec, _ = feeDec.Quantize(money.ScaleSettlement)
		totalDec, _ = totalDec.Quantize(money.ScaleSettlement)

		extID := get(row, "id", "reference id", "external id")
		if extID == "" {
			extID = fmt.Sprintf("CB-CSV-%s-%s-%s-%s", tradeDate, string(kind), asset, domain.SHA256Hex([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%s", ts, txTypeRaw, asset, qtyStr, subDec.CanonicalString(), get(row, "notes"))))[:12])
		}

		notes := get(row, "notes")
		status := TxStatusCompleted
		if strings.EqualFold(get(row, "status"), "pending") {
			status = TxStatusPending
		}

		tx := ExternalTransaction{
			ExternalID:    extID,
			Kind:          kind,
			Status:        status,
			TradeDate:     tradeDate,
			ObservedAt:    observedAt,
			AssetSymbol:   asset,
			AssetName:     defaultAssetName(asset),
			CryptoNetwork: defaultCryptoNetwork(asset),
			Quantity:      qtyStr,
			UnitPriceEUR:  mustFormatPrice(spotDec),
			GrossEUR:      mustFormatAmount2(subDec),
			FeeEUR:        mustFormatAmount2(feeDec),
			NetEUR:        mustFormatAmount2(totalDec),
			Notes:         notes,
		}

		if kind == KindSwap {
			toSym := strings.ToUpper(get(row, "to asset"))
			toQtyRaw := get(row, "to quantity")
			if (toSym == "" || toQtyRaw == "") && notes != "" {
				if m := convertNotesRE.FindStringSubmatch(notes); len(m) == 5 {
					toQtyRaw = m[3]
					toSym = strings.ToUpper(m[4])
				}
			}
			if toSym == "" || toQtyRaw == "" {
				return nil, domain.ValidationError("INVALID_SWAP_ROW",
					fmt.Sprintf("row %d: Convert/Swap requires To Asset and To Quantity (columns or Notes)", rowNum))
			}
			toQtyDec, err := parseCleanDecimal(toQtyRaw)
			if err != nil || !toQtyDec.IsPositive() {
				return nil, domain.ValidationError("INVALID_SWAP_QTY", fmt.Sprintf("row %d: invalid swap target quantity %q", rowNum, toQtyRaw))
			}
			// Acquired EUR fair value = disposal gross - fee (strict zero-leakage swap invariant).
			acqEUR, _ := subDec.Sub(feeDec)
			acqEUR, _ = acqEUR.Quantize(money.ScaleSettlement)
			toUnit, _ := acqEUR.Div(toQtyDec)
			toUnit, _ = toUnit.Quantize(money.ScalePrice)

			tx.ToAssetSymbol = toSym
			tx.ToAssetName = defaultAssetName(toSym)
			tx.ToCryptoNetwork = defaultCryptoNetwork(toSym)
			tx.ToQuantity, _ = toQtyDec.FormatQuantity12()
			tx.ToUnitPriceEUR = mustFormatPrice(toUnit)
			tx.ToGrossEUR = mustFormatAmount2(acqEUR)
			tx.NetEUR = tx.ToGrossEUR
		}

		out = append(out, tx)
	}

	if len(out) == 0 {
		return nil, domain.ValidationError("EMPTY_COINBASE_CSV", fmt.Sprintf("Coinbase CSV %q contained no transaction rows", filename))
	}
	return out, nil
}

func normalizeCSVCol(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(s, "\ufeff")))
}

func extractISODate(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 10 && ts[4] == '-' && ts[7] == '-' {
		return ts[:10]
	}
	return ""
}

func mapCSVTxKind(raw string) (TxKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "buy", "advance trade buy", "advanced trade buy":
		return KindBuy, true
	case "recurring buy", "sparplan":
		return KindRecurringBuy, true
	case "sell", "advance trade sell", "advanced trade sell":
		return KindSell, true
	case "convert", "swap":
		return KindSwap, true
	case "staking income", "rewards income", "staking reward", "learning reward", "reward":
		return KindStakingReward, true
	case "deposit", "sepa deposit", "fiat deposit":
		return KindDeposit, true
	case "withdrawal", "sepa withdrawal", "fiat withdrawal":
		return KindWithdrawal, true
	case "receive", "transfer in":
		return KindTransferIn, true
	case "send", "transfer out":
		return KindTransferOut, true
	default:
		return "", false
	}
}

func parseCleanDecimal(s string) (money.Decimal, error) {
	cleaned := strings.TrimSpace(s)
	cleaned = strings.TrimPrefix(cleaned, "€")
	cleaned = strings.TrimPrefix(cleaned, "EUR")
	cleaned = strings.TrimPrefix(cleaned, "$")
	cleaned = strings.TrimSpace(cleaned)
	return money.ParseGermanOrISO(cleaned)
}

func parseZeroableCleanDecimal(s string) money.Decimal {
	if strings.TrimSpace(s) == "" {
		return money.Zero()
	}
	d, err := parseCleanDecimal(s)
	if err != nil {
		return money.Zero()
	}
	return d
}

func mustFormatAmount2(d money.Decimal) string {
	s, err := d.FormatAmount2()
	if err != nil {
		return "0.00"
	}
	return s
}

func mustFormatPrice(d money.Decimal) string {
	s, err := d.FormatPrice8()
	if err != nil {
		return "0.00000000"
	}
	return s
}

func defaultAssetName(sym string) string {
	switch strings.ToUpper(sym) {
	case "BTC":
		return "Bitcoin (BTC)"
	case "ETH":
		return "Ethereum (ETH)"
	case "SOL":
		return "Solana (SOL)"
	case "USDC":
		return "USD Coin (USDC)"
	case "EUR":
		return "Coinbase EUR Cash"
	default:
		return fmt.Sprintf("%s (Coinbase)", strings.ToUpper(sym))
	}
}

func defaultCryptoNetwork(sym string) string {
	switch strings.ToUpper(sym) {
	case "BTC":
		return "BITCOIN"
	case "ETH":
		return "ETHEREUM"
	case "SOL":
		return "SOLANA"
	case "USDC":
		return "ETHEREUM"
	case "EUR":
		return ""
	default:
		return strings.ToUpper(sym)
	}
}
