package seed

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
)

const SyntheticAsOfDate = "2026-12-11"

// SeedSyntheticPortfolio populates a deterministic, 100% synthetic test dataset matching the M0/M2 reference numbers:
//   - Flatex AT: Assets 100.000,00 EUR + Cash 10.000,00 EUR - Credit 30.000,00 EUR = Net 80.000,00 EUR (Headroom 30.000,00 EUR)
//   - Coinbase: Crypto 25.000,00 EUR + Cash 5.000,00 EUR = Net 30.000,00 EUR (0,00 EUR Flatex collateral)
//   - Total Consolidated: Gross 140.000,00 EUR - Debt 30.000,00 EUR = Net 110.000,00 EUR
//   - Plus 1 missing-quote ETC (PARTIAL status), 1 closed ETF, 8-decimal BTC, XETRA + Börse Stuttgart XSTU + NASDAQ/ECB-FX quotes,
//     dividends across 2024-2026, internal transfer, Storno+Ersatz revision, and a real pending import preview batch.
// Safe & idempotent: skips automatically if accounts already exist.
// SeedSyntheticPortfolio seeds the synthetic portfolio without persisting receipt files (legacy unit-test signature).
func SeedSyntheticPortfolio(ctx context.Context, store *db.Store, extractor imports.PdfTextExtractor) error {
	return SeedSyntheticPortfolioWithReceipts(ctx, store, extractor, "")
}

// SeedSyntheticPortfolioWithReceipts populates the deterministic synthetic portfolio and,
// when receiptsDir is provided (dev-only), persists synthetic original receipt files for all seeded import_documents
// so Strict-Default backups succeed cleanly (B-13, D-14).
func SeedSyntheticPortfolioWithReceipts(ctx context.Context, store *db.Store, extractor imports.PdfTextExtractor, receiptsDir string) error {
	acctSvc := account.NewService(store)
	existing, err := acctSvc.ListAccounts(ctx)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}

	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, extractor)
	if strings.TrimSpace(receiptsDir) != "" {
		impSvc.SetReceiptsDir(receiptsDir)
	}

	// 1. Accounts & Flatex Credit Facility
	flatexDepot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot AT", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		return err
	}
	flatexCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Verrechnungskonto", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		return err
	}
	flatexCredit, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Wertpapierkredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		return err
	}
	coinbaseCrypto, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Krypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		return err
	}
	coinbaseCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase EUR Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		return err
	}

	if _, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name:                 "Flatex Wertpapierkredit Synthetisch",
		CreditAccountID:      flatexCredit.ID,
		ContractCurrency:     "EUR",
		CreditLimit:          "70000.00",
		RuleVersion:          "SYNTHETIC_M2_PREVIEW",
		CollateralAccountIDs: []string{flatexDepot.ID},
	}); err != nil {
		return err
	}

	// 2. Instruments (including long name, 8-decimal crypto, missing-quote ETC, closed ETF)
	isinACWI := "IE00B4L5Y983"
	instACWI, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Amundi MSCI All Country World ESG Leaders UCITS ETF (Acc) EUR", AssetClass: account.AssetClassETF, ISIN: &isinACWI, QuantityScale: 2,
	})
	isinUS := "US0000000001"
	instUS, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Synthetic North America Cloud Systems Corp.", AssetClass: account.AssetClassEquity, ISIN: &isinUS, QuantityScale: 2,
	})
	isinEUDV := "IE000SYN0003"
	instEUDV, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Synthetic Eurozone Dividend Aristocrats UCITS ETF (Dist)", AssetClass: account.AssetClassETF, ISIN: &isinEUDV, QuantityScale: 2,
	})
	isinGold := "DE000SYN0099"
	instGold, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Synthetic Physical Gold ETC (Kurslücke)", AssetClass: account.AssetClassETC, ISIN: &isinGold, QuantityScale: 2,
	})
	isinClosed := "LU000SYN0044"
	instClosed, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Synthetic Europe Value ETF (geschlossen)", AssetClass: account.AssetClassETF, ISIN: &isinClosed, QuantityScale: 2,
	})
	netBTC, idBTC := "BITCOIN", "BTC"
	instBTC, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Bitcoin (BTC)", AssetClass: account.AssetClassCrypto, CryptoNetwork: &netBTC, CryptoAssetID: &idBTC, QuantityScale: 8,
	})
	netETH, idETH := "ETHEREUM", "ETH"
	instETH, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Ethereum (ETH)", AssetClass: account.AssetClassCrypto, CryptoNetwork: &netETH, CryptoAssetID: &idETH, QuantityScale: 8,
	})

	// 3. Listings (explicit EUR venues: XETRA, Börse Stuttgart XSTU, Coinbase Spot 24/7, NASDAQ + ECB FX)
	_ = mdSvc.UpsertListing(ctx, marketdata.ListingInput{InstrumentID: instACWI.ID, Venue: marketdata.VenueXetra, Currency: "EUR", ProviderSymbol: "ACWI.DE", Priority: 10})
	_ = mdSvc.UpsertListing(ctx, marketdata.ListingInput{InstrumentID: instEUDV.ID, Venue: marketdata.VenueBoerseStuttgart, Currency: "EUR", ProviderSymbol: "EUDV.SG", Priority: 20})
	_ = mdSvc.UpsertListing(ctx, marketdata.ListingInput{InstrumentID: instUS.ID, Venue: marketdata.VenueNASDAQ, Currency: "USD", ProviderSymbol: "SNAC", Priority: 50})
	_ = mdSvc.UpsertListing(ctx, marketdata.ListingInput{InstrumentID: instBTC.ID, Venue: marketdata.VenueCoinbaseSpot, Currency: "EUR", ProviderSymbol: "BTC-EUR", Priority: 15, IsCrypto247: true})
	_ = mdSvc.UpsertListing(ctx, marketdata.ListingInput{InstrumentID: instETH.ID, Venue: marketdata.VenueCoinbaseSpot, Currency: "EUR", ProviderSymbol: "ETH-EUR", Priority: 15, IsCrypto247: true})

	// 4. Ledger Events calibrated so final cash & positions match canonical reference numbers exactly:
	// Target Flatex Cash = 10.000,00 EUR; Target Coinbase Cash = 5.000,00 EUR; Target Flatex Credit = -30.000,00 EUR.
	// Outflows on Flatex Cash:
	//   - ACWI buy 484 @ 98.40 + 5.90 fee = -47631.50 (then partial sell 4 @ 120 - 5.90 = +474.10)
	//   - US buy 140 @ 175.00 + 15.90 fee = -24515.90
	//   - EUDV buy 360 @ 49.30 + 5.90 fee = -17753.90
	//   - Gold ETC buy 25 @ 76.80 + 5.90 fee = -1925.90
	//   - Closed ETF buy 50 @ 60.00 + 5.90 = -3005.90, sell 50 @ 70.20 - 5.90 = +3504.10
	//   - Internal transfer Flatex -> Coinbase = -2500.00
	//   - Credit draw = +30000.00
	//   - Dividends net 2024..2026 = +3555.40
	// Net non-deposit Flatex cash = -47631.50 + 474.10 - 24515.90 - 17753.90 - 1925.90 - 3005.90 + 3504.10 - 2500.00 + 30000.00 + 3555.40 = -59799.50
	// -> Deposit on Flatex Cash = 69799.50 => Final Flatex Cash = 10000.00 EUR exact!
	// Coinbase Cash:
	//   - Transfer in from Flatex = +2500.00
	//   - BTC buy 0.24501875 for 13800.00 + 14.50 fee = -13814.50
	//   - ETH buy 2.50000000 for 5900.00 + 9.90 fee = -5909.90
	//   - Deposit on Coinbase = 22224.40 => Final Coinbase Cash = 5000.00 EUR exact!
	mustPost := func(in ledger.PostEventInput, key string) ledger.Event {
		ev, _, err := ledgerSvc.PostEvent(ctx, in, key)
		if err != nil {
			panic(fmt.Sprintf("seed event %s failed: %v", key, err))
		}
		return ev
	}

	mustPost(ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2024-01-10", PrimaryAccountID: flatexCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "69799.50", Currency: "EUR"}},
	}, "seed-dep-flatex")

	mustPost(ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2024-01-12", PrimaryAccountID: coinbaseCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: coinbaseCash.ID, LegRole: ledger.LegCash, Amount: "22224.40", Currency: "EUR"}},
	}, "seed-dep-coinbase")

	// ACWI buy (originally 484 @ 98.50, then reversed & replaced by 484 @ 98.40 to show real Storno+Ersatz trail!)
	q484, p9850, p9840 := "484.00", "98.50", "98.40"
	refACWI := "FLX-SYN-2026-0001"
	origACWI := mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF, ExternalReference: &refACWI,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instACWI.ID, LegRole: ledger.LegPosition, Quantity: &q484, UnitPrice: &p9850, Amount: "47674.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-47679.90", Currency: "EUR"},
		},
	}, "seed-acwi-orig")

	refACWIR2 := "FLX-SYN-2026-0001-R2"
	if _, _, err := ledgerSvc.ReverseAndReplace(ctx, origACWI.ID, ledger.RevisionInput{
		Reason: "Korrektur Ausführungskurs 98,50 € → 98,40 € (Storno + Ersatz, FIFO neu aufgebaut)",
		Replacement: &ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF, ExternalReference: &refACWIR2,
			Legs: []ledger.LegInput{
				{AccountID: flatexDepot.ID, InstrumentID: &instACWI.ID, LegRole: ledger.LegPosition, Quantity: &q484, UnitPrice: &p9840, Amount: "47625.60", Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-47631.50", Currency: "EUR"},
			},
		},
	}, "seed-acwi-rev"); err != nil {
		return err
	}

	// Partial sell 4 ACWI @ 120.00 -> leaves 480.00 ACWI open
	qNeg4, p120 := "-4.00", "120.00"
	refSell := "FLX-SYN-2026-0002"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2026-11-18", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF, ExternalReference: &refSell,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instACWI.ID, LegRole: ledger.LegPosition, Quantity: &qNeg4, UnitPrice: &p120, Amount: "480.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "474.10", Currency: "EUR"},
		},
	}, "seed-acwi-sell")

	// US Equity buy 140 @ 175.00 EUR equiv (192.50 USD @ 1.1000)
	q140, p175 := "140.00", "175.00"
	origUSD, usdCcy, fx110, fxConv := "26950.00", "USD", "1.1000", "QUOTE_PER_EUR"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-02-10", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instUS.ID, LegRole: ledger.LegPosition, Quantity: &q140, UnitPrice: &p175, Amount: "24500.00", Currency: "EUR", OriginalAmount: &origUSD, OriginalCurrency: &usdCcy, FXRate: &fx110, FXConvention: &fxConv},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "15.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-24515.90", Currency: "EUR"},
		},
	}, "seed-us-buy")

	// EUDV buy 360 @ 49.30 EUR
	q360, p4930 := "360.00", "49.30"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-03-05", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instEUDV.ID, LegRole: ledger.LegPosition, Quantity: &q360, UnitPrice: &p4930, Amount: "17748.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-17753.90", Currency: "EUR"},
		},
	}, "seed-eudv-buy")

	// Gold ETC buy 25 @ 76.80 (no quote -> MISSING)
	q25, p7680 := "25.00", "76.80"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-05-12", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instGold.ID, LegRole: ledger.LegPosition, Quantity: &q25, UnitPrice: &p7680, Amount: "1920.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-1925.90", Currency: "EUR"},
		},
	}, "seed-gold-buy")

	// Closed ETF buy 50 @ 60.00 & full sell 50 @ 70.20
	q50, qNeg50, p60, p7020 := "50.00", "-50.00", "60.00", "70.20"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-04-01", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instClosed.ID, LegRole: ledger.LegPosition, Quantity: &q50, UnitPrice: &p60, Amount: "3000.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-3005.90", Currency: "EUR"},
		},
	}, "seed-closed-buy")
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2026-09-15", PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instClosed.ID, LegRole: ledger.LegPosition, Quantity: &qNeg50, UnitPrice: &p7020, Amount: "3510.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "3504.10", Currency: "EUR"},
		},
	}, "seed-closed-sell")

	// Coinbase BTC (8 decimals!) & ETH buys
	qBTC, pBTC := "0.24501875", "56322.22"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-06-15", PrimaryAccountID: coinbaseCrypto.ID, SourceType: "COINBASE_SYNTHETIC",
		Legs: []ledger.LegInput{
			{AccountID: coinbaseCrypto.ID, InstrumentID: &instBTC.ID, LegRole: ledger.LegPosition, Quantity: &qBTC, UnitPrice: &pBTC, Amount: "13800.00", Currency: "EUR"},
			{AccountID: coinbaseCash.ID, LegRole: ledger.LegFee, Amount: "14.50", Currency: "EUR"},
			{AccountID: coinbaseCash.ID, LegRole: ledger.LegCash, Amount: "-13814.50", Currency: "EUR"},
		},
	}, "seed-btc-buy")

	qETH, pETH := "2.50000000", "2360.00"
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-08-20", PrimaryAccountID: coinbaseCrypto.ID, SourceType: "COINBASE_SYNTHETIC",
		Legs: []ledger.LegInput{
			{AccountID: coinbaseCrypto.ID, InstrumentID: &instETH.ID, LegRole: ledger.LegPosition, Quantity: &qETH, UnitPrice: &pETH, Amount: "5900.00", Currency: "EUR"},
			{AccountID: coinbaseCash.ID, LegRole: ledger.LegFee, Amount: "9.90", Currency: "EUR"},
			{AccountID: coinbaseCash.ID, LegRole: ledger.LegCash, Amount: "-5909.90", Currency: "EUR"},
		},
	}, "seed-eth-buy")

	// Paired Internal Transfer Flatex Cash -> Coinbase Cash (2500.00 EUR, external cashflow = 0.00 EUR)
	trRef := "TRF-SYN-2026-0007"
	if _, err := ledgerSvc.PostTransfer(ctx, ledger.TransferInput{
		TradeDate: "2026-12-02", FromAccountID: flatexCash.ID, ToAccountID: coinbaseCash.ID, Amount: "2500.00", Currency: "EUR", ExternalRef: &trRef,
	}); err != nil {
		return err
	}

	// Flatex Credit Draw 30.000,00 EUR (Net worth delta = 0.00 EUR)
	mustPost(ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2026-11-10", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "30000.00", Currency: "EUR"},
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-30000.00", Currency: "EUR"},
		},
	}, "seed-credit-draw")

	// Dividends across 2024, 2025, 2026 (sum net = 3555.40 EUR: 2026=1428.40, 2025=1186.00, 2024=941.00)
	divs := []struct {
		date, gross, tax, net, key string
		instID                     string
	}{
		{"2024-03-20", "400.00", "110.00", "290.00", "seed-div-24-1", instEUDV.ID},
		{"2024-06-20", "450.00", "123.75", "326.25", "seed-div-24-2", instUS.ID},
		{"2024-12-15", "448.00", "123.25", "324.75", "seed-div-24-3", instEUDV.ID},
		{"2025-03-20", "420.00", "115.50", "304.50", "seed-div-25-1", instEUDV.ID},
		{"2025-06-20", "520.00", "143.00", "377.00", "seed-div-25-2", instUS.ID},
		{"2025-12-15", "695.86", "191.36", "504.50", "seed-div-25-3", instEUDV.ID},
		{"2026-03-20", "460.00", "126.50", "333.50", "seed-div-26-1", instEUDV.ID},
		{"2026-06-20", "640.00", "176.00", "464.00", "seed-div-26-2", instUS.ID},
		{"2026-09-20", "480.00", "132.00", "348.00", "seed-div-26-3", instEUDV.ID},
		{"2026-12-04", "390.21", "107.31", "282.90", "seed-div-26-4", instUS.ID},
	}
	for _, dv := range divs {
		idCopy := dv.instID
		mustPost(ledger.PostEventInput{
			EventType: ledger.EventDividend, TradeDate: dv.date, PrimaryAccountID: flatexDepot.ID, SourceType: imports.SourceFlatexPDF,
			Legs: []ledger.LegInput{
				{AccountID: flatexDepot.ID, InstrumentID: &idCopy, LegRole: ledger.LegGrossIncome, Amount: dv.gross, Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegTax, Amount: dv.tax, Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: dv.net, Currency: "EUR"},
			},
		}, dv.key)
	}

	// 5. Historical EUR & USD/FX Quotes across 2026 (final date 2026-12-11 yields exact canonical EUR values!)
	// Final prices on 2026-12-11:
	//   ACWI (XETRA EUR): 112.50 * 480 = 54.000,00 EUR
	//   US   (NASDAQ USD 220.00 / ECB_FX 1.1000 = 200.00 EUR) * 140 = 28.000,00 EUR
	//   EUDV (XSTU Börse Stuttgart EUR): 50.00 * 360 = 18.000,00 EUR -> Total Flatex Assets = 100.000,00 EUR!
	//   BTC  (COINBASE_SPOT EUR): 73463.76552815 * 0.24501875 = 18.000,00 EUR
	//   ETH  (COINBASE_SPOT EUR): 2800.00 * 2.5 = 7.000,00 EUR -> Total Coinbase Assets = 25.000,00 EUR!
	//   Gold ETC: NO quote (MISSING -> PARTIAL status, missingCount = 1!)
	type qStep struct {
		date string
		mult float64
	}
	steps := []qStep{
		{"2026-01-15", 0.87},
		{"2026-02-15", 0.90},
		{"2026-03-15", 0.88},
		{"2026-04-15", 0.92},
		{"2026-05-15", 0.90},
		{"2026-06-15", 0.95},
		{"2026-08-15", 0.97},
		{"2026-09-15", 0.93},
		{"2026-10-15", 0.98},
		{"2026-11-15", 0.99},
		{SyntheticAsOfDate, 1.00},
	}

	var fxQuotes []marketdata.FXQuoteInput
	var priceQuotes []marketdata.PriceQuoteInput
	for si := 0; si < len(steps); si++ {
		tCur, _ := time.Parse("2006-01-02", steps[si].date)
		endT := tCur
		nextMult := steps[si].mult
		spanDays := 1
		if si+1 < len(steps) {
			tNext, _ := time.Parse("2006-01-02", steps[si+1].date)
			endT = tNext.AddDate(0, 0, -1)
			nextMult = steps[si+1].mult
			spanDays = int(tNext.Sub(tCur).Hours() / 24)
			if spanDays < 1 {
				spanDays = 1
			}
		}
		for d := tCur; !d.After(endT); d = d.AddDate(0, 0, 1) {
			dtStr := d.Format("2006-01-02")
			frac := float64(int(d.Sub(tCur).Hours()/24)) / float64(spanDays)
			mult := steps[si].mult + (nextMult-steps[si].mult)*frac
			fxQuotes = append(fxQuotes, marketdata.FXQuoteInput{
				BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: dtStr, Rate: "1.1000000000", Convention: "QUOTE_PER_EUR",
			})
			if dtStr == SyntheticAsOfDate {
				priceQuotes = append(priceQuotes,
					marketdata.PriceQuoteInput{InstrumentID: instACWI.ID, Venue: marketdata.VenueXetra, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "EUR", Price: "112.50"},
					marketdata.PriceQuoteInput{InstrumentID: instUS.ID, Venue: marketdata.VenueNASDAQ, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "USD", Price: "220.00"},
					marketdata.PriceQuoteInput{InstrumentID: instEUDV.ID, Venue: marketdata.VenueBoerseStuttgart, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "EUR", Price: "50.00"},
					marketdata.PriceQuoteInput{InstrumentID: instBTC.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_247", QuoteDate: dtStr, Currency: "EUR", Price: "73463.76552815"},
					marketdata.PriceQuoteInput{InstrumentID: instETH.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_247", QuoteDate: dtStr, Currency: "EUR", Price: "2800.00"},
				)
			} else {
				priceQuotes = append(priceQuotes,
					marketdata.PriceQuoteInput{InstrumentID: instACWI.ID, Venue: marketdata.VenueXetra, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "EUR", Price: fmt.Sprintf("%.2f", 112.50*mult)},
					marketdata.PriceQuoteInput{InstrumentID: instUS.ID, Venue: marketdata.VenueNASDAQ, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "USD", Price: fmt.Sprintf("%.2f", 220.00*mult)},
					marketdata.PriceQuoteInput{InstrumentID: instEUDV.ID, Venue: marketdata.VenueBoerseStuttgart, Source: "SYN_MARKET", QuoteDate: dtStr, Currency: "EUR", Price: fmt.Sprintf("%.2f", 50.00*mult)},
					marketdata.PriceQuoteInput{InstrumentID: instBTC.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_247", QuoteDate: dtStr, Currency: "EUR", Price: fmt.Sprintf("%.2f", 73463.77*mult)},
					marketdata.PriceQuoteInput{InstrumentID: instETH.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_247", QuoteDate: dtStr, Currency: "EUR", Price: fmt.Sprintf("%.2f", 2800.00*mult)},
				)
			}
		}
	}
	if err := mdSvc.UpsertFXQuotes(ctx, fxQuotes); err != nil {
		return err
	}
	if err := mdSvc.UpsertPriceQuotes(ctx, priceQuotes); err != nil {
		return err
	}

	// 6. Seed one real pending Import Preview Batch (Flatex synthetic PDFs: 1 READY, 1 DUPLICATE_EXACT, 1 UNSUPPORTED_FORMAT)
	// plus one synthetic historical Parqet batch with an overlap conflict (CONFLICT_REVIEW) for UI13!
	pdfReady := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-SYN-2026-0041",
		"Handelstag: 2026-12-09", "Valutatag: 2026-12-11", "ISIN: IE00B4L5Y983",
		"Bezeichnung: Amundi MSCI All Country World ESG Leaders UCITS ETF (Acc) EUR", "Assetklasse: ETF",
		"Menge: 10", "Kurs: 100,00", "Handelswaehrung: EUR", "Kurswert: 1.000,00",
		"Provision: 5,90", "Endbetrag: -1.005,90", "Abrechnungswaehrung: EUR",
	})
	pdfDup := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG VERKAUF", "Belegnummer: FLX-SYN-2026-0002",
		"Handelstag: 2026-11-18", "Valutatag: 2026-11-20", "ISIN: IE00B4L5Y983",
		"Bezeichnung: Amundi MSCI All Country World ESG Leaders UCITS ETF (Acc) EUR", "Assetklasse: ETF",
		"Menge: 4", "Kurs: 120,00", "Handelswaehrung: EUR", "Kurswert: 480,00",
		"Provision: 5,90", "Endbetrag: 474,10", "Abrechnungswaehrung: EUR",
	})
	pdfUnknown := imports.BuildSyntheticPDF([]string{"UNBEKANNTER BROKER BELEG", "Summe: 123,45 EUR"})
	if _, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files: []imports.UploadedFile{
			{Filename: "flatex-kauf-2026-12-09.pdf", ContentType: "application/pdf", Content: pdfReady},
			{Filename: "flatex-verkauf-dublette.pdf", ContentType: "application/pdf", Content: pdfDup},
			{Filename: "unbekannter-broker-auszug.pdf", ContentType: "application/pdf", Content: pdfUnknown},
		},
	}); err != nil {
		return err
	}

	parqetCSV := strings.Join([]string{
		"format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency",
		"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-SYN-999;2026-11-18;2026-11-20;SELL;IE00B4L5Y983;Amundi MSCI All Country World ESG Leaders UCITS ETF (Acc) EUR;ETF;-4;120.00;EUR;;480.00;5.90;0.00;474.10;EUR",
	}, "\n")
	if _, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceParqetSyntheticExample,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files: []imports.UploadedFile{
			{Filename: "parqet-synthetic-example.csv", ContentType: "text/csv", Content: []byte(parqetCSV)},
		},
	}); err != nil {
		return err
	}

	// M3: Seed 2 default custom saved views (separate from Gesamt / Flatex AT / Coinbase)
	if _, err := acctSvc.CreateSavedView(ctx, account.CreateSavedViewInput{
		Name:       "Nur Wertpapiere (Flatex)",
		AccountIDs: []string{flatexDepot.ID},
	}); err != nil {
		return err
	}
	if _, err := acctSvc.CreateSavedView(ctx, account.CreateSavedViewInput{
		Name:       "Liquidität & Krypto",
		AccountIDs: []string{flatexCash.ID, coinbaseCrypto.ID, coinbaseCash.ID},
	}); err != nil {
		return err
	}

	// M3: Seed historical Parqet cutover policies (format_verified stays false -> IN-02)
	if _, err := impSvc.UpsertCutoverPolicy(ctx, imports.UpsertCutoverPolicyInput{
		PolicyKey:        "PARQET_TO_FLATEX",
		HistoricalSource: imports.SourceParqetSyntheticExample,
		PrimarySource:    imports.SourceFlatexPDF,
		TargetAccountID:  &flatexDepot.ID,
		CutoverDate:      "2025-01-01",
		Notes:            "Historische Parqet-Übernahme bis 31.12.2024; ab 01.01.2025 sind Flatex-AT-PDFs alleinige Primärquelle.",
	}); err != nil {
		return err
	}
	if _, err := impSvc.UpsertCutoverPolicy(ctx, imports.UpsertCutoverPolicyInput{
		PolicyKey:        "PARQET_TO_COINBASE",
		HistoricalSource: imports.SourceParqetSyntheticExample,
		PrimarySource:    coinbase.ProviderAPI,
		TargetAccountID:  &coinbaseCrypto.ID,
		CutoverDate:      "2025-06-01",
		Notes:            "Ab 01.06.2025 synchronisiert der lesende Coinbase-Adapter (inkl. CSV-Fallback) alle Krypto-Vorgänge.",
	}); err != nil {
		return err
	}

	// M3: Seed an initial matched balance reconciliation snapshot for the base synthetic Coinbase holdings
	// (without changing the canonical M2 net worth of 110.000,00 EUR before user triggers live M3 sync!).
	baseCBClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-12-11T09:00:00Z",
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "BTC", AssetName: "Bitcoin (BTC)", CryptoNetwork: "BITCOIN", Quantity: "0.24501875", AsOf: "2026-12-11T09:00:00Z"},
			{AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM", Quantity: "2.50000000", AsOf: "2026-12-11T09:00:00Z"},
			{AssetSymbol: "EUR", AssetName: "Coinbase EUR Cash", IsCash: true, Quantity: "5000.00", AsOf: "2026-12-11T09:00:00Z"},
		},
	}
	baseCBSvc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, baseCBClient)
	if _, err := baseCBSvc.ReconcileBalances(ctx, ""); err != nil {
		return err
	}

	// M4: Seed versioned individual lending factors (UNCONFIRMED_MODEL / IN-04, totaling exact 60,000.00 EUR on 2026-12-11
	// so canonical M2/M3 baseline of 30,000.00 EUR headroom stays bit-identical, while Gold ETC stays unconfigured/missing!).
	creditSvc := credit.NewService(store, acctSvc, mdSvc)
	end2025 := "2025-12-31"
	for _, lf := range []credit.UpsertLendingFactorInput{
		// Historical rule change on ACWI ETF (65% in 2024-2025 -> 60% from 2026-01-01) for historical credit chart!
		{InstrumentID: instACWI.ID, Venue: "XETRA", LendingPct: "65.00", RuleSource: credit.RuleSourceUnconfirmedModel, ValidFrom: "2024-01-01", ValidTo: &end2025, Notes: "Historischer Modellwert (unbestätigt, IN-04)"},
		{InstrumentID: instACWI.ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceUnconfirmedModel, ValidFrom: "2026-01-01", Notes: "Aktueller Modellwert XETRA (unbestätigt, IN-04)"},
		{InstrumentID: instUS.ID, Venue: "", LendingPct: "60.00", RuleSource: credit.RuleSourceUnconfirmedModel, ValidFrom: "2024-01-01", Notes: "Aktien-Modellwert (unbestätigt, IN-04)"},
		{InstrumentID: instEUDV.ID, Venue: "XSTU", LendingPct: "60.00", RuleSource: credit.RuleSourceUnconfirmedModel, ValidFrom: "2024-01-01", Notes: "ETF-Modellwert Börse Stuttgart (unbestätigt, IN-04)"},
		// Note: instGold (Synthetic Physical Gold ETC) intentionally has NO lending factor & NO quote -> tests missing data transparency!
	} {
		if _, err := creditSvc.UpsertLendingFactor(ctx, lf); err != nil {
			return err
		}
	}

	// Configurable credit interest rate (UNCONFIRMED_MODEL / IN-04)
	if _, err := creditSvc.UpsertInterestRate(ctx, credit.UpsertInterestRateInput{
		AnnualRatePct: "5.90",
		RuleSource:    credit.RuleSourceUnconfirmedModel,
		ValidFrom:     "2025-01-01",
		Notes:         "Synthetischer Modell-Sollzinssatz (nicht aus realem Flatex-Vertrag, IN-04).",
	}); err != nil {
		return err
	}

	// Broker-reported Flatex snapshot (explicitly separated from calculated 30,000.00 EUR headroom!)
	if _, err := creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		AsOf:                  SyntheticAsOfDate,
		ReportedAvailableEUR:  "28500.00",
		OpenOrdersReservedEUR: "0.00",
		OtherRestrictionsEUR:  "0.00",
		SourceLabel:           "Flatex AT Meldung (synthetische Referenz)",
		Notes:                 "Illustriert die Trennung zwischen berechnetem Modell (30.000,00 €) und gemeldetem Flatex-Verfügungsbetrag (28.500,00 €).",
	}); err != nil {
		return err
	}

	// Default stress scenario presets for side-by-side comparison
	for _, sc := range []credit.UpsertStressScenarioInput{
		{
			Name:        "Korrektur (−15 %)",
			Description: "Moderater globaler Marktrückgang um 15 % bei unveränderten Beleihungsfaktoren.",
			IsPreset:    true,
			Config:      credit.StressRequest{GlobalDropPct: "15.00"},
		},
		{
			Name:        "Referenzfall (−25 % / −20 pp)",
			Description: "Kombinierter Referenzfall: −25 % Kursrückgang & −20 pp Beleihungsreduktion (exakter Grenzwert 0,00 €).",
			IsPreset:    true,
			Config:      credit.StressRequest{GlobalDropPct: "25.00", GlobalLendingReductionPct: "20.00"},
		},
		{
			Name:        "Aktien-/ETF-Crash + Zinsanstieg",
			Description: "Differenzierter Stress: −40 % Aktien, −30 % ETFs, −15 % Gold, −10 pp Beleihung, +1,50 % Zins.",
			IsPreset:    true,
			Config: credit.StressRequest{
				AssetClassDrops:           map[string]string{"EQUITY": "40.00", "ETF": "30.00", "ETC": "15.00"},
				GlobalLendingReductionPct: "10.00",
				InterestRateDeltaPct:      "1.50",
			},
		},
		{
			Name:        "Extremstress (−55 % + 10k Ziehung)",
			Description: "Schwerer Markteinbruch (−55 %) kombiniert mit +10.000 € zusätzlicher Kreditinanspruchnahme.",
			IsPreset:    true,
			Config: credit.StressRequest{
				GlobalDropPct:        "55.00",
				CreditDeltaEUR:       "10000.00",
				InterestRateDeltaPct: "2.00",
			},
		},
	} {
		if _, err := creditSvc.UpsertScenario(ctx, sc); err != nil {
			return err
		}
	}

	return nil
}
