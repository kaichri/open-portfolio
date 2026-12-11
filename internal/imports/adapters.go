package imports

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"strings"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/money"
)

const (
	SourceFlatexPDF               = "FLATEX_PDF"
	SourceParqetSyntheticExample  = "PARQET_HISTORICAL_SYNTHETIC"
	ParserVersionFlatexSynthetic  = "flatex-at-synthetic-v1"
	ParserVersionParqetSynthetic  = "parqet-synthetic-example-v0"
)

// ParsedRecord represents one normalized candidate booking extracted by a source adapter.
type ParsedRecord struct {
	ItemStatus        string              `json:"itemStatus"` // READY, VALIDATION_FAILED, UNSUPPORTED_FORMAT, PARSE_FAILED
	ReasonCode        string              `json:"reasonCode,omitempty"`
	ReasonMessage     string              `json:"reasonMessage,omitempty"`
	ExternalReference string              `json:"externalReference,omitempty"`
	EventType         ledger.EventType    `json:"eventType,omitempty"`
	TradeDate         string              `json:"tradeDate,omitempty"`
	ValueDate         string              `json:"valueDate,omitempty"`
	ISIN              string              `json:"isin,omitempty"`
	InstrumentName    string              `json:"instrumentName,omitempty"`
	AssetClass        account.AssetClass  `json:"assetClass,omitempty"`
	Quantity          string              `json:"quantity,omitempty"`
	UnitPrice         string              `json:"unitPrice,omitempty"`
	TradeCurrency     string              `json:"tradeCurrency,omitempty"`
	FXRate            string              `json:"fxRate,omitempty"`
	FXConvention      string              `json:"fxConvention,omitempty"`
	GrossOriginal     string              `json:"grossOriginal,omitempty"`
	GrossEUR          string              `json:"grossEur,omitempty"`
	FeeEUR            string              `json:"feeEur,omitempty"`
	WithholdingTaxEUR string              `json:"withholdingTaxEur,omitempty"`
	DomesticTaxEUR    string              `json:"domesticTaxEur,omitempty"`
	NetCashEUR        string              `json:"netCashEur,omitempty"`
	CashCurrency      string              `json:"cashCurrency,omitempty"`
	SourceLocation    string              `json:"sourceLocation,omitempty"`
}

// ParseFlatexSyntheticPDF extracts and parses a synthetic Flatex-AT reference PDF.
// Unknown PDF layouts return UNSUPPORTED_FORMAT (UNKNOWN_FLATEX_LAYOUT); unreadable files return PARSE_FAILED (PDF_UNREADABLE).
func ParseFlatexSyntheticPDF(ctx context.Context, extractor PdfTextExtractor, pdfBytes []byte, filename string) ([]ParsedRecord, string, string) {
	text, err := extractor.ExtractText(ctx, pdfBytes)
	if err != nil {
		return []ParsedRecord{{
			ItemStatus:     "PARSE_FAILED",
			ReasonCode:     "PDF_UNREADABLE",
			ReasonMessage:  "PDF could not be read or extracted locally",
			SourceLocation: filename,
		}}, "PARSE_FAILED", "PDF_UNREADABLE"
	}

	if !strings.Contains(text, "FLATEX-AT-SYNTHETIC-V1") {
		return []ParsedRecord{{
			ItemStatus:     "UNSUPPORTED_FORMAT",
			ReasonCode:     "UNKNOWN_FLATEX_LAYOUT",
			ReasonMessage:  "PDF layout does not match any verified Flatex parser profile (synthetic or confirmed)",
			SourceLocation: filename,
		}}, "UNSUPPORTED_FORMAT", "UNKNOWN_FLATEX_LAYOUT"
	}

	fields := parseKeyValueLines(text)
	var eventType ledger.EventType
	switch {
	case strings.Contains(text, "WERTPAPIERABRECHNUNG KAUF"):
		eventType = ledger.EventBuy
	case strings.Contains(text, "WERTPAPIERABRECHNUNG VERKAUF"):
		eventType = ledger.EventSell
	case strings.Contains(text, "ERTRAGSMITTEILUNG DIVIDENDE"):
		eventType = ledger.EventDividend
	default:
		return []ParsedRecord{{
			ItemStatus:     "UNSUPPORTED_FORMAT",
			ReasonCode:     "UNKNOWN_FLATEX_DOCUMENT_TYPE",
			ReasonMessage:  "Flatex document type is not yet verified",
			SourceLocation: filename,
		}}, "UNSUPPORTED_FORMAT", "UNKNOWN_FLATEX_DOCUMENT_TYPE"
	}

	switch eventType {
	case ledger.EventBuy, ledger.EventSell:
		rec := parseFlatexTrade(eventType, fields, filename)
		return []ParsedRecord{rec}, rec.ItemStatus, rec.ReasonCode
	case ledger.EventDividend:
		rec := parseFlatexDividend(fields, filename)
		return []ParsedRecord{rec}, rec.ItemStatus, rec.ReasonCode
	default:
		return []ParsedRecord{{
			ItemStatus:     "UNSUPPORTED_FORMAT",
			ReasonCode:     "UNKNOWN_FLATEX_DOCUMENT_TYPE",
			ReasonMessage:  "unsupported document type",
			SourceLocation: filename,
		}}, "UNSUPPORTED_FORMAT", "UNKNOWN_FLATEX_DOCUMENT_TYPE"
	}
}

func parseFlatexTrade(eventType ledger.EventType, f map[string]string, filename string) ParsedRecord {
	rec := ParsedRecord{
		EventType:         eventType,
		ExternalReference: f["belegnummer"],
		TradeDate:         f["handelstag"],
		ValueDate:         f["valutatag"],
		ISIN:              strings.ToUpper(f["isin"]),
		InstrumentName:    f["bezeichnung"],
		AssetClass:        parseAssetClass(f["assetklasse"]),
		TradeCurrency:     strings.ToUpper(defaultIfEmpty(f["handelswaehrung"], "EUR")),
		CashCurrency:      strings.ToUpper(defaultIfEmpty(f["abrechnungswaehrung"], "EUR")),
		SourceLocation:    filename,
	}

	qty, err := money.ParseGermanOrISO(f["menge"])
	if err != nil || !qty.IsPositive() {
		return failValidation(rec, "INVALID_QUANTITY", "missing or invalid quantity")
	}
	unitPrice, err := money.ParseGermanOrISO(f["kurs"])
	if err != nil || !unitPrice.IsPositive() {
		return failValidation(rec, "INVALID_UNIT_PRICE", "missing or invalid unit price")
	}
	grossOrig, err := money.ParseGermanOrISO(f["kurswert"])
	if err != nil || !grossOrig.IsPositive() {
		return failValidation(rec, "INVALID_GROSS_AMOUNT", "missing or invalid gross amount")
	}
	prov := parseZeroableDecimal(f["provision"])
	fremd := parseZeroableDecimal(f["fremdspesen"])
	feesTotal, err := prov.Add(fremd)
	if err != nil {
		return failValidation(rec, "ARITHMETIC_ERROR", err.Error())
	}
	tax := parseZeroableDecimal(f["steuer"])
	endbetrag, err := money.ParseGermanOrISO(f["endbetrag"])
	if err != nil {
		return failValidation(rec, "INVALID_SETTLEMENT_AMOUNT", "missing or invalid settlement amount")
	}

	// Verify quantity * unitPrice == grossOrig (scale 2 HALF_UP).
	calcGrossOrig, err := qty.Mul(unitPrice)
	if err != nil {
		return failValidation(rec, "ARITHMETIC_ERROR", err.Error())
	}
	calcGrossOrig, err = calcGrossOrig.Quantize(money.ScaleSettlement)
	if err != nil || !calcGrossOrig.Equal(grossOrig) {
		return failValidation(rec, "SETTLEMENT_MISMATCH",
			fmt.Sprintf("quantity * unitPrice (%s) does not equal Kurswert (%s)", calcGrossOrig.CanonicalString(), grossOrig.CanonicalString()))
	}

	// Convert gross to EUR if tradeCurrency != EUR using receipt FX (QUOTE_PER_EUR).
	grossEUR := grossOrig
	if rec.TradeCurrency != rec.CashCurrency {
		fxDec, err := money.ParseGermanOrISO(f["devisenkurs"])
		if err != nil || !fxDec.IsPositive() {
			return failValidation(rec, "MISSING_FX_RATE", "foreign currency trade requires positive Devisenkurs")
		}
		grossEUR, err = money.ConvertToEUR(grossOrig, fxDec, money.FXQuotePerEUR, money.ScaleSettlement)
		if err != nil {
			return failValidation(rec, "FX_CONVERSION_FAILED", err.Error())
		}
		rec.FXRate, _ = fxDec.FormatFX10()
		rec.FXConvention = string(money.FXQuotePerEUR)
	}

	// Check exact settlement equation in EUR:
	// BUY: Endbetrag == -(grossEUR + fees + tax)
	// SELL: Endbetrag == +(grossEUR - fees - tax)
	var expectedCash money.Decimal
	if eventType == ledger.EventBuy {
		s1, _ := grossEUR.Add(feesTotal)
		s2, _ := s1.Add(tax)
		expectedCash = s2.Neg()
		// Allow receipt Endbetrag to be printed as signed negative or unsigned positive outflow, normalize sign cleanly.
		if endbetrag.IsPositive() {
			endbetrag = endbetrag.Neg()
		}
	} else {
		s1, _ := grossEUR.Sub(feesTotal)
		expectedCash, _ = s1.Sub(tax)
	}
	expectedCash, _ = expectedCash.Quantize(money.ScaleSettlement)
	endbetrag, _ = endbetrag.Quantize(money.ScaleSettlement)

	if !expectedCash.Equal(endbetrag) {
		return failValidation(rec, "SETTLEMENT_MISMATCH",
			fmt.Sprintf("calculated settlement %s does not match receipt Endbetrag %s", expectedCash.CanonicalString(), endbetrag.CanonicalString()))
	}

	signedQty := qty
	if eventType == ledger.EventSell {
		signedQty = qty.Neg()
	}

	rec.Quantity, _ = signedQty.FormatQuantity12()
	rec.UnitPrice, _ = unitPrice.FormatPrice8()
	rec.GrossOriginal, _ = grossOrig.FormatAmount4()
	rec.GrossEUR, _ = grossEUR.FormatAmount4()
	rec.FeeEUR, _ = feesTotal.FormatAmount4()
	rec.DomesticTaxEUR, _ = tax.FormatAmount4()
	rec.WithholdingTaxEUR = "0.0000"
	rec.NetCashEUR, _ = endbetrag.FormatAmount4()
	rec.ItemStatus = "READY"
	return rec
}

func parseFlatexDividend(f map[string]string, filename string) ParsedRecord {
	rec := ParsedRecord{
		EventType:         ledger.EventDividend,
		ExternalReference: f["belegnummer"],
		TradeDate:         defaultIfEmpty(f["ex-tag"], f["zahltag"]),
		ValueDate:         f["zahltag"],
		ISIN:              strings.ToUpper(f["isin"]),
		InstrumentName:    f["bezeichnung"],
		AssetClass:        parseAssetClass(f["assetklasse"]),
		TradeCurrency:     strings.ToUpper(defaultIfEmpty(f["originalwaehrung"], "EUR")),
		CashCurrency:      strings.ToUpper(defaultIfEmpty(f["abrechnungswaehrung"], "EUR")),
		SourceLocation:    filename,
	}

	grossOrig, err := money.ParseGermanOrISO(f["bruttobetrag"])
	if err != nil || !grossOrig.IsPositive() {
		return failValidation(rec, "INVALID_GROSS_AMOUNT", "missing or invalid Bruttobetrag")
	}
	grossEUR := grossOrig
	if rec.TradeCurrency != rec.CashCurrency {
		fxDec, err := money.ParseGermanOrISO(f["devisenkurs"])
		if err != nil || !fxDec.IsPositive() {
			return failValidation(rec, "MISSING_FX_RATE", "foreign currency dividend requires positive Devisenkurs")
		}
		grossEUR, err = money.ConvertToEUR(grossOrig, fxDec, money.FXQuotePerEUR, money.ScaleSettlement)
		if err != nil {
			return failValidation(rec, "FX_CONVERSION_FAILED", err.Error())
		}
		rec.FXRate, _ = fxDec.FormatFX10()
		rec.FXConvention = string(money.FXQuotePerEUR)
	}

	qst := parseZeroableDecimal(f["quellensteuer"])
	kest := parseZeroableDecimal(f["kest"])
	fees := parseZeroableDecimal(f["gebuehren"])
	endbetrag, err := money.ParseGermanOrISO(f["endbetrag"])
	if err != nil {
		return failValidation(rec, "INVALID_SETTLEMENT_AMOUNT", "missing or invalid Endbetrag")
	}

	totalTax, _ := qst.Add(kest)
	afterTax, _ := grossEUR.Sub(totalTax)
	expectedNet, _ := afterTax.Sub(fees)
	expectedNet, _ = expectedNet.Quantize(money.ScaleSettlement)
	endbetrag, _ = endbetrag.Quantize(money.ScaleSettlement)

	if !expectedNet.Equal(endbetrag) {
		return failValidation(rec, "SETTLEMENT_MISMATCH",
			fmt.Sprintf("dividend net %s does not match Endbetrag %s", expectedNet.CanonicalString(), endbetrag.CanonicalString()))
	}

	rec.Quantity = "0.000000000000"
	rec.GrossOriginal, _ = grossOrig.FormatAmount4()
	rec.GrossEUR, _ = grossEUR.FormatAmount4()
	rec.WithholdingTaxEUR, _ = qst.FormatAmount4()
	rec.DomesticTaxEUR, _ = kest.FormatAmount4()
	rec.FeeEUR, _ = fees.FormatAmount4()
	rec.NetCashEUR, _ = endbetrag.FormatAmount4()
	rec.ItemStatus = "READY"
	return rec
}

// ParseParqetSyntheticCSV parses the explicitly UNVERIFIED synthetic historical example CSV (parqet-synthetic-example-v0).
// Any real/unknown CSV without the explicit synthetic marker is deterministically rejected with UNVERIFIED_PARQET_EXPORT_FORMAT.
func ParseParqetSyntheticCSV(csvBytes []byte, filename string) ([]ParsedRecord, string, string) {
	r := csv.NewReader(strings.NewReader(string(csvBytes)))
	r.Comma = ';'
	r.TrimLeadingSpace = true

	header, err := r.Read()
	if err != nil {
		return []ParsedRecord{{
			ItemStatus:     "PARSE_FAILED",
			ReasonCode:     "CSV_UNREADABLE",
			ReasonMessage:  "CSV could not be parsed",
			SourceLocation: filename,
		}}, "PARSE_FAILED", "CSV_UNREADABLE"
	}

	expectedHeader := []string{
		"format_marker", "external_id", "trade_date", "value_date", "event_type",
		"isin", "instrument_name", "asset_class", "quantity", "unit_price",
		"trade_currency", "fx_rate_quote_per_eur", "gross_amount", "fee_amount",
		"tax_amount", "net_cash_amount", "cash_currency",
	}
	if len(header) != len(expectedHeader) {
		return []ParsedRecord{{
			ItemStatus:     "UNSUPPORTED_FORMAT",
			ReasonCode:     "UNVERIFIED_PARQET_EXPORT_FORMAT",
			ReasonMessage:  "Actual Parqet export format is not yet verified (IN-02); only parqet-synthetic-example-v0 is enabled for M1 tests",
			SourceLocation: filename,
		}}, "UNSUPPORTED_FORMAT", "UNVERIFIED_PARQET_EXPORT_FORMAT"
	}
	for i := range expectedHeader {
		if strings.TrimPrefix(strings.TrimSpace(header[i]), "\ufeff") != expectedHeader[i] {
			return []ParsedRecord{{
				ItemStatus:     "UNSUPPORTED_FORMAT",
				ReasonCode:     "UNVERIFIED_PARQET_EXPORT_FORMAT",
				ReasonMessage:  "CSV header does not match parqet-synthetic-example-v0; actual Parqet export format remains unverified (IN-02)",
				SourceLocation: filename,
			}}, "UNSUPPORTED_FORMAT", "UNVERIFIED_PARQET_EXPORT_FORMAT"
		}
	}

	var records []ParsedRecord
	rowNum := 1
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		rowNum++
		if err != nil {
			records = append(records, ParsedRecord{
				ItemStatus:     "PARSE_FAILED",
				ReasonCode:     "CSV_ROW_ERROR",
				ReasonMessage:  fmt.Sprintf("invalid CSV syntax on row %d", rowNum),
				SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum),
			})
			continue
		}
		if strings.TrimSpace(row[0]) != "PARQET_SYNTHETIC_EXAMPLE_V0" {
			records = append(records, ParsedRecord{
				ItemStatus:     "UNSUPPORTED_FORMAT",
				ReasonCode:     "UNVERIFIED_PARQET_EXPORT_FORMAT",
				ReasonMessage:  "missing synthetic example format marker",
				SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum),
			})
			continue
		}

		evType := ledger.EventType(strings.ToUpper(strings.TrimSpace(row[4])))
		qty, err := money.Parse(row[8])
		if err != nil {
			records = append(records, ParsedRecord{ItemStatus: "VALIDATION_FAILED", ReasonCode: "INVALID_QUANTITY", ReasonMessage: err.Error(), SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum)})
			continue
		}
		if evType == ledger.EventSell && qty.IsPositive() {
			qty = qty.Neg()
		}
		unitPrice := parseZeroableDecimal(row[9])
		gross, err := money.Parse(row[12])
		if err != nil {
			records = append(records, ParsedRecord{ItemStatus: "VALIDATION_FAILED", ReasonCode: "INVALID_GROSS_AMOUNT", ReasonMessage: err.Error(), SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum)})
			continue
		}
		fee := parseZeroableDecimal(row[13])
		tax := parseZeroableDecimal(row[14])
		netCash, err := money.Parse(row[15])
		if err != nil {
			records = append(records, ParsedRecord{ItemStatus: "VALIDATION_FAILED", ReasonCode: "INVALID_SETTLEMENT_AMOUNT", ReasonMessage: err.Error(), SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum)})
			continue
		}

		tradeCcy := strings.ToUpper(strings.TrimSpace(row[10]))
		cashCcy := strings.ToUpper(strings.TrimSpace(row[16]))
		grossEUR := gross
		var fxStr, fxConv string
		if strings.TrimSpace(row[11]) != "" && tradeCcy != cashCcy {
			fxDec, err := money.Parse(row[11])
			if err != nil || !fxDec.IsPositive() {
				records = append(records, ParsedRecord{ItemStatus: "VALIDATION_FAILED", ReasonCode: "INVALID_FX_RATE", ReasonMessage: "invalid fx rate", SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum)})
				continue
			}
			grossEUR, err = money.ConvertToEUR(gross, fxDec, money.FXQuotePerEUR, money.ScaleSettlement)
			if err != nil {
				records = append(records, ParsedRecord{ItemStatus: "VALIDATION_FAILED", ReasonCode: "FX_CONVERSION_FAILED", ReasonMessage: err.Error(), SourceLocation: fmt.Sprintf("%s#row=%d", filename, rowNum)})
				continue
			}
			fxStr, _ = fxDec.FormatFX10()
			fxConv = string(money.FXQuotePerEUR)
		}

		rec := ParsedRecord{
			ItemStatus:        "READY",
			ExternalReference: strings.TrimSpace(row[1]),
			TradeDate:         strings.TrimSpace(row[2]),
			ValueDate:         strings.TrimSpace(row[3]),
			EventType:         evType,
			ISIN:              strings.ToUpper(strings.TrimSpace(row[5])),
			InstrumentName:    strings.TrimSpace(row[6]),
			AssetClass:        parseAssetClass(row[7]),
			TradeCurrency:     tradeCcy,
			CashCurrency:      cashCcy,
			FXRate:            fxStr,
			FXConvention:      fxConv,
			WithholdingTaxEUR: "0.0000",
			SourceLocation:    fmt.Sprintf("%s#row=%d", filename, rowNum),
		}
		rec.Quantity, _ = qty.FormatQuantity12()
		rec.UnitPrice, _ = unitPrice.FormatPrice8()
		rec.GrossOriginal, _ = gross.FormatAmount4()
		rec.GrossEUR, _ = grossEUR.FormatAmount4()
		rec.FeeEUR, _ = fee.FormatAmount4()
		rec.DomesticTaxEUR, _ = tax.FormatAmount4()
		rec.NetCashEUR, _ = netCash.FormatAmount4()
		records = append(records, rec)
	}

	if len(records) == 0 {
		return []ParsedRecord{{
			ItemStatus:     "VALIDATION_FAILED",
			ReasonCode:     "EMPTY_CSV",
			ReasonMessage:  "CSV contained header but no data rows",
			SourceLocation: filename,
		}}, "VALIDATION_FAILED", "EMPTY_CSV"
	}
	return records, "PARSED", ""
}

func parseKeyValueLines(text string) map[string]string {
	out := map[string]string{}
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:idx]))
		v := strings.TrimSpace(line[idx+1:])
		out[k] = v
	}
	return out
}

func parseZeroableDecimal(s string) money.Decimal {
	if strings.TrimSpace(s) == "" {
		return money.Zero()
	}
	d, err := money.ParseGermanOrISO(s)
	if err != nil {
		return money.Zero()
	}
	return d
}

func parseAssetClass(s string) account.AssetClass {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "ETF":
		return account.AssetClassETF
	case "EQUITY", "AKTIE":
		return account.AssetClassEquity
	case "ETC":
		return account.AssetClassETC
	case "BOND":
		return account.AssetClassBond
	case "CRYPTO":
		return account.AssetClassCrypto
	default:
		return account.AssetClassOther
	}
}

func defaultIfEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return strings.TrimSpace(s)
}

func failValidation(rec ParsedRecord, code, msg string) ParsedRecord {
	rec.ItemStatus = "VALIDATION_FAILED"
	rec.ReasonCode = code
	rec.ReasonMessage = msg
	return rec
}
