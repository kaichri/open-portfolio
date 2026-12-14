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
// exact apd/v3 decimal parsing, UTC timestamp normalization, strict EUR quote-currency enforcement (K15),
// and explicit distinction between AUTHORITATIVE_TX_ID and CSV_DERIVED_ID (K04).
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
	occCounter := map[string]int{}
	rowNum := headerIdx + 1
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		rowNum++
		if rowNum > 50000 {
			return nil, domain.ValidationError("CSV_ROW_LIMIT_EXCEEDED", "Coinbase CSV exceeds maximum supported row limit (50,000)")
		}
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
			return nil, domain.ValidationError("INCOMPLETE_CSV_ROW",
				fmt.Sprintf("row %d: missing required Timestamp, Transaction Type, Asset, or Quantity Transacted", rowNum))
		}

		obsTime, observedAtUTC, err := NormalizeTimestampUTC(ts)
		if err != nil {
			return nil, domain.ValidationError("INVALID_TIMESTAMP", fmt.Sprintf("row %d: invalid timestamp", rowNum))
		}
		tradeDate := obsTime.Format("2006-01-02")

		// K15: Reject non-EUR fiat assets (e.g. USD/GBP/CHF) rather than silently booking into EUR cash.
		if isNonEURFiat(asset) {
			return nil, domain.ValidationError("UNSUPPORTED_FIAT_CURRENCY",
				fmt.Sprintf("row %d: non-EUR fiat asset %s is not supported in EUR cash accounts without explicit FX conversion", rowNum, asset))
		}

		// K15: Reject non-EUR quote currency columns rather than silently misinterpreting foreign amounts as EUR.
		quoteCcy := strings.ToUpper(strings.TrimSpace(get(row, "spot price currency", "price currency", "currency")))
		if quoteCcy != "" && quoteCcy != "EUR" {
			return nil, domain.ValidationError("UNSUPPORTED_QUOTE_CURRENCY",
				fmt.Sprintf("row %d: spot price currency %s is not EUR; convert with explicit FX before import", rowNum, quoteCcy))
		}

		kind, ok := mapCSVTxKind(txTypeRaw)
		if !ok {
			return nil, domain.ValidationError("UNSUPPORTED_COINBASE_TX_TYPE",
				fmt.Sprintf("row %d: unsupported Coinbase transaction type %q", rowNum, txTypeRaw))
		}

		qtyDec, err := parseCleanDecimal(qtyRaw)
		if err != nil || qtyDec.IsZero() {
			return nil, domain.ValidationError("INVALID_QUANTITY", fmt.Sprintf("row %d: invalid quantity", rowNum))
		}
		qtyAbs := qtyDec.Abs()
		qtyStr, err := qtyAbs.FormatQuantity12()
		if err != nil {
			return nil, domain.ValidationError("INVALID_QUANTITY", fmt.Sprintf("row %d: quantity exceeds 12 decimals", rowNum))
		}

		spotRaw := get(row, "spot price at transaction", "price at transaction")
		subRaw := get(row, "subtotal")
		feeRaw := get(row, "fees and/or spread", "fees")
		totRaw := get(row, "total (inclusive of fees and/or spread)", "total")

		spotDec, err := parseOptionalCleanDecimal(spotRaw)
		if err != nil || spotDec.IsNegative() {
			return nil, domain.ValidationError("INVALID_SPOT_PRICE", fmt.Sprintf("row %d: invalid spot price", rowNum))
		}
		subDecRaw, err := parseOptionalCleanDecimal(subRaw)
		if err != nil {
			return nil, domain.ValidationError("INVALID_SUBTOTAL", fmt.Sprintf("row %d: invalid subtotal", rowNum))
		}
		subDec := subDecRaw.Abs()
		feeDecRaw, err := parseOptionalCleanDecimal(feeRaw)
		if err != nil || feeDecRaw.IsNegative() {
			return nil, domain.ValidationError("INVALID_FEE", fmt.Sprintf("row %d: invalid fee", rowNum))
		}
		feeDec := feeDecRaw
		totalDecRaw, err := parseOptionalCleanDecimal(totRaw)
		if err != nil {
			return nil, domain.ValidationError("INVALID_TOTAL", fmt.Sprintf("row %d: invalid total", rowNum))
		}
		totalDec := totalDecRaw.Abs()

		// K15/K31: When subtotal and total are both explicitly supplied, verify arithmetic consistency.
		if subRaw != "" && totRaw != "" && (kind == KindBuy || kind == KindRecurringBuy || kind == KindSell || kind == KindSwap || kind == KindStakingReward) {
			var expectedTot money.Decimal
			if kind == KindBuy || kind == KindRecurringBuy {
				expectedTot, _ = subDec.Add(feeDec)
			} else {
				expectedTot, _ = subDec.Sub(feeDec)
			}
			diff, _ := expectedTot.Sub(totalDec)
			if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
				return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
					fmt.Sprintf("row %d: subtotal/fee/total are inconsistent", rowNum))
			}
		}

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
			} else if kind == KindSell || kind == KindSwap || kind == KindStakingReward {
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

		notes := get(row, "notes")
		extID := get(row, "id", "reference id", "external id")
		idKind := IDKindAuthoritative
		if extID == "" {
			idKind = IDKindCSVDerived
			baseSig := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s",
				observedAtUTC, string(kind), asset, qtyStr, subDec.CanonicalString(), feeDec.CanonicalString(), notes)
			occCounter[baseSig]++
			occ := occCounter[baseSig]
			extID = fmt.Sprintf("CB-CSV-%s-%s-%s-%s",
				tradeDate, string(kind), asset,
				domain.SHA256Hex([]byte(fmt.Sprintf("%s#%d", baseSig, occ)))[:16])
		}

		statusRaw := strings.ToLower(strings.TrimSpace(get(row, "status")))
		var status TxStatus
		switch statusRaw {
		case "", "completed", "complete", "filled", "settled":
			status = TxStatusCompleted
		case "pending", "processing", "waiting_for_clearing":
			status = TxStatusPending
		case "cancelled", "canceled", "failed", "expired", "rejected":
			status = TxStatusCancelled
		default:
			return nil, domain.ValidationError("INVALID_COINBASE_STATUS", fmt.Sprintf("row %d: unsupported Coinbase status %q", rowNum, statusRaw))
		}

		network := strings.ToUpper(strings.TrimSpace(get(row, "crypto network", "network")))
		if network == "" {
			network = defaultCryptoNetwork(asset)
		}

		tx := ExternalTransaction{
			ExternalID:    extID,
			IDKind:        idKind,
			Kind:          kind,
			Status:        status,
			TradeDate:     tradeDate,
			ObservedAt:    observedAtUTC,
			AssetSymbol:   asset,
			AssetName:     defaultAssetName(asset),
			CryptoNetwork: network,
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
			if isNonEURFiat(toSym) || toSym == "EUR" {
				return nil, domain.ValidationError("INVALID_SWAP_TARGET",
					fmt.Sprintf("row %d: Convert/Swap target %s must be a crypto asset", rowNum, toSym))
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

			toNet := strings.ToUpper(strings.TrimSpace(get(row, "to crypto network", "to network")))
			if toNet == "" {
				toNet = defaultCryptoNetwork(toSym)
			}

			tx.ToAssetSymbol = toSym
			tx.ToAssetName = defaultAssetName(toSym)
			tx.ToCryptoNetwork = toNet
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

func isNonEURFiat(sym string) bool {
	switch strings.ToUpper(strings.TrimSpace(sym)) {
	case "USD", "GBP", "CHF", "JPY", "CAD", "AUD", "NZD", "SEK", "NOK", "DKK", "PLN", "CZK", "HUF", "TRY", "CNY", "HKD", "SGD":
		return true
	default:
		return false
	}
}

func parseCleanDecimal(s string) (money.Decimal, error) {
	cleaned := strings.TrimSpace(s)
	cleaned = strings.TrimPrefix(cleaned, "€")
	cleaned = strings.TrimPrefix(cleaned, "EUR")
	cleaned = strings.TrimSpace(cleaned)
	// Reject explicit foreign currency symbol prefixes like "$100" so USD amounts never silently pass as EUR.
	if strings.HasPrefix(cleaned, "$") || strings.HasPrefix(cleaned, "£") || strings.HasPrefix(cleaned, "¥") {
		return money.Zero(), domain.ValidationError("UNSUPPORTED_QUOTE_CURRENCY", "non-EUR currency prefix is not allowed")
	}
	return money.ParseGermanOrISO(cleaned)
}

func parseOptionalCleanDecimal(s string) (money.Decimal, error) {
	if strings.TrimSpace(s) == "" {
		return money.Zero(), nil
	}
	return parseCleanDecimal(s)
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
	case "USDT":
		return "Tether (USDT)"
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
	case "USDC", "USDT", "LINK", "DAI":
		return "ETHEREUM"
	case "ADA":
		return "CARDANO"
	case "DOT":
		return "POLKADOT"
	case "AVAX":
		return "AVALANCHE"
	case "EUR":
		return ""
	default:
		return strings.ToUpper(sym)
	}
}
