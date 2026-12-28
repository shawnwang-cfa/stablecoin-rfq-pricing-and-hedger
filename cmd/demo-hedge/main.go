// Command demo-hedge demonstrates Phase 5 (v0.5.0): end-to-end institutional
// RFQ -> Ed25519 Signed Fill -> Internalization Netting -> Convex SOR Split
// across CEX/XRPL/Curve/Uniswap v3 -> Partial-Fill Waterfall -> PnL Attribution.
package main

import (
	"fmt"
	"log"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/hedger"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/sor"
)

func main() {
	now := time.Now().UnixMilli()
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: func() int64 { return now }})
	seedVenues(mgr, now)

	inv := inventory.NewLedger(nil, nil)
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), nil)
	eng, err := rfq.NewEngine(p, inv, rfq.EngineConfig{DefaultTTLMs: 2500, Clock: func() int64 { return now }})
	if err != nil {
		log.Fatal(err)
	}

	router := sor.NewRouter(mgr, sor.RouterConfig{AMMMEVBufferPpm: 15})
	exec := &hedger.SimulatedExecutor{
		// Simulate realistic 85% IOC fill on XRPL so residual automatically waterfalls!
		FillRatioByVenue: map[domain.VenueID]float64{
			domain.VenueXRPL: 0.85,
		},
		SlippagePpmByVenue: map[domain.VenueID]int64{
			domain.VenueCoinbase: 5,
			domain.VenueKraken:   8,
		},
	}
	autoHedger := hedger.NewAutoHedger(router, inv, exec, hedger.Config{
		InternalizeThreshold: fixed.MustFromFloat(250_000),
		MaxWaterfallRounds:   3,
	})

	fmt.Println("================================================================================")
	fmt.Println("  stablecoin-rfq-pricing-and-hedger  |  v0.5.0 Convex SOR & Auto-Hedger Demo")
	fmt.Println("================================================================================")

	trades := []struct {
		label  string
		client string
		tier   pricer.ClientTier
		pair   domain.Pair
		side   domain.Side
		qty    float64
	}{
		{"Small Flow #1 (Internalize)", "CORP_A", pricer.TierCorpTreasury, domain.PairRLUSDUSDC, domain.SideBuy, 150_000},
		{"Small Flow #2 (Net Offset)", "CORP_B", pricer.TierCorpTreasury, domain.PairRLUSDUSDC, domain.SideSell, 120_000},
		{"Block RFQ #1 ($2M RLUSD)", "RIPPLE_PARTNER", pricer.Tier1Bank, domain.PairRLUSDUSDC, domain.SideBuy, 2_000_000},
		{"Block RFQ #2 ($5M EURC)", "EU_TREASURY", pricer.TierCorpTreasury, domain.PairEURCUSDC, domain.SideBuy, 5_000_000},
	}

	for _, tr := range trades {
		sq, err := eng.RequestQuote(pricer.PriceRequest{
			ClientID: tr.client, ClientTier: tr.tier, Pair: tr.pair, Side: tr.side,
			BaseQty: fixed.MustFromFloat(tr.qty), NowMs: now,
		}, 2500)
		if err != nil {
			log.Fatalf("quote %s failed: %v", tr.label, err)
		}
		rec, err := eng.ExecuteQuote(sq, now+150)
		if err != nil {
			log.Fatalf("execute %s failed: %v", tr.label, err)
		}
		hx, err := autoHedger.OnClientFill(rec)
		if err != nil {
			log.Fatalf("hedge %s failed: %v", tr.label, err)
		}

		fmt.Printf("\n>>> %s | %s %s %s @ %s (Ed25519 sig=%s...)\n",
			tr.label, tr.side, fixed.Format(rec.BaseQty, 0), tr.pair,
			fixed.Format(rec.ExecPrice, 6), sq.SignatureHex[:14])
		if hx == nil {
			fmt.Printf("    [INTERNALIZED] Net unhedged exposure = %s %s (0 external taker fees paid)\n",
				fixed.Format(autoHedger.NetExposure(tr.pair), 0), tr.pair.Base)
			continue
		}
		fmt.Printf("    [AUTO-HEDGED] %s %s %s | ExpectedAllIn=%s | RealizedAllIn=%s | Rounds=%d\n",
			hx.DeskSide, fixed.Format(hx.FilledBaseQty, 0), hx.Pair,
			fixed.Format(hx.ExpectedAllInVWAP, 6), fixed.Format(hx.RealizedAllInVWAP, 6), hx.WaterfallRounds)
		fmt.Printf("    SOR Savings vs Single Venue (%s): $%s (%s) | Gas: $%s | Realized Slippage: $%s\n",
			hx.SingleVenueBaseline, fixed.Format(hx.SORSavingsVsSingle, 2), fixed.FormatBps(hx.SORSavingsPpm),
			fixed.Format(hx.TotalGasQuote, 2), fixed.Format(hx.HedgeSlippageQuote, 2))
		for _, vf := range hx.VenueFills {
			fmt.Printf("      -> %-14s filled=%10s @ %s (gas=$%s)\n",
				vf.Venue, fixed.Format(vf.FilledBaseQty, 0), fixed.Format(vf.AvgFillPrice, 6), fixed.Format(vf.GasPaidQuote, 2))
		}
	}

	sum := autoHedger.Summary()
	fmt.Println("\n--------------------------------------------------------------------------------")
	fmt.Printf("  DESK PNL ATTRIBUTION SUMMARY:\n")
	fmt.Printf("    Client Fills: %d | External Hedges: %d | Internalized Volume: %s base\n",
		sum.ClientFillsCount, sum.ExternalHedgesCount, fixed.Format(sum.InternalizedBaseQty, 0))
	fmt.Printf("    Gross Spread Capture : $%s\n", fixed.Format(sum.GrossSpreadCapture, 2))
	fmt.Printf("    Realized Hedge Slip  : $%s\n", fixed.Format(sum.TotalHedgeSlippage, 2))
	fmt.Printf("    SOR Savings vs Single: $%s\n", fixed.Format(sum.TotalSORSavings, 2))
	fmt.Printf("    Net Realized Desk PnL: $%s\n", fixed.Format(sum.NetRealizedPnLQuote, 2))
	fmt.Println("--------------------------------------------------------------------------------")
}

func seedVenues(mgr *orderbook.BookManager, now int64) {
	// RLUSD/USDC across Coinbase, XRPL, Curve, UniV3
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now, Sequence: 1,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99996), Qty: fixed.MustFromFloat(1_000_000)}, {Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(2_500_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00004), Qty: fixed.MustFromFloat(1_000_000)}, {Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(2_500_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueXRPL, VenueType: domain.VenueTypeDEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)}, TimestampMs: now, Sequence: 1,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99991), Qty: fixed.MustFromFloat(900_000)}, {Price: fixed.MustFromFloat(0.99982), Qty: fixed.MustFromFloat(1_500_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00009), Qty: fixed.MustFromFloat(900_000)}, {Price: fixed.MustFromFloat(1.00018), Qty: fixed.MustFromFloat(1_500_000)}},
	})
	c1, _ := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairRLUSDUSDC, ReserveBase: 20_000_000, ReserveQuote: 20_000_000, Amp: 1000,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)}, TimestampMs: now, Sequence: 1,
	})
	_ = mgr.UpdateSnapshot(c1)

	// EURC/USDC across Coinbase, Kraken, Curve, UniV3
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350}, TimestampMs: now, Sequence: 1,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08385), Qty: fixed.MustFromFloat(1_200_000)}, {Price: fixed.MustFromFloat(1.08340), Qty: fixed.MustFromFloat(2_500_000)}, {Price: fixed.MustFromFloat(1.08280), Qty: fixed.MustFromFloat(3_000_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(1_200_000)}, {Price: fixed.MustFromFloat(1.08460), Qty: fixed.MustFromFloat(2_500_000)}, {Price: fixed.MustFromFloat(1.08520), Qty: fixed.MustFromFloat(3_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueKraken, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now, Sequence: 1,
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08380), Qty: fixed.MustFromFloat(1_000_000)}, {Price: fixed.MustFromFloat(1.08335), Qty: fixed.MustFromFloat(2_500_000)}, {Price: fixed.MustFromFloat(1.08270), Qty: fixed.MustFromFloat(2_500_000)}},
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08420), Qty: fixed.MustFromFloat(1_000_000)}, {Price: fixed.MustFromFloat(1.08465), Qty: fixed.MustFromFloat(2_500_000)}, {Price: fixed.MustFromFloat(1.08530), Qty: fixed.MustFromFloat(2_500_000)}},
	})
	c2, _ := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairEURCUSDC, ReserveBase: 15_000_000, ReserveQuote: 15_000_000 * 1.0840, Amp: 400, RateScale: 1.0840,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)}, TimestampMs: now, Sequence: 1,
	})
	_ = mgr.UpdateSnapshot(c2)
	u2, _ := orderbook.DiscretizeUniswapV3(orderbook.UniswapV3PoolParams{
		Pair: domain.PairEURCUSDC, CurrentPrice: 1.08405,
		Bands: []orderbook.UniswapV3Band{
			{PriceLower: 1.0810, PriceUpper: 1.0870, Liquidity: 350_000_000},
			{PriceLower: 1.0700, PriceUpper: 1.0980, Liquidity: 90_000_000},
		},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 400, FixedGasQuote: fixed.MustFromFloat(3.00)}, TimestampMs: now, Sequence: 1,
	})
	_ = mgr.UpdateSnapshot(u2)
}
