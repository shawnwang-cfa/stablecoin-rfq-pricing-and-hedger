// Command demo-book demonstrates Day 1 (v0.1.0): merging CEX CLOBs (Coinbase,
// Kraken), XRPL Native CLOB, and discretized Ethereum AMMs (Curve StableSwap &
// Uniswap v3) into a unified fee-adjusted Consolidated L2 Order Book with
// staleness circuit breaking and institutional Sweep VWAP attribution.
package main

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

func main() {
	now := time.Now().UnixMilli()
	mgr := orderbook.NewBookManager(orderbook.Config{
		MaxStalenessMs: 1500,
		Clock:          func() int64 { return now },
	})

	loadRLUSDUSDC(mgr, now)
	loadEURCUSDC(mgr, now)

	fmt.Println("================================================================================")
	fmt.Println("  stablecoin-rfq-pricing-and-hedger  |  v0.1.0 Consolidated L2 Book Demo")
	fmt.Println("  Venues: Coinbase · Kraken · XRPL CLOB · Ethereum Curve · Ethereum Uniswap v3")
	fmt.Println("================================================================================")

	clips := []float64{100_000, 1_000_000, 5_000_000}
	for _, pair := range []domain.Pair{domain.PairRLUSDUSDC, domain.PairEURCUSDC} {
		book, _ := mgr.Get(pair)
		printPairReport(book, now, clips)
	}
}

func loadRLUSDUSDC(mgr *orderbook.BookManager, now int64) {
	// 1. Coinbase Institutional CLOB (3.00 bps taker fee, 0 gas)
	must(mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300, FixedGasQuote: 0},
		TimestampMs: now - 85,
		Sequence:    10421,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(0.99996), Qty: fixed.MustFromFloat(450_000)},
			{Price: fixed.MustFromFloat(0.99992), Qty: fixed.MustFromFloat(900_000)},
			{Price: fixed.MustFromFloat(0.99985), Qty: fixed.MustFromFloat(1_800_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.00004), Qty: fixed.MustFromFloat(450_000)},
			{Price: fixed.MustFromFloat(1.00008), Qty: fixed.MustFromFloat(900_000)},
			{Price: fixed.MustFromFloat(1.00015), Qty: fixed.MustFromFloat(1_800_000)},
		},
	}))

	// 2. Kraken CLOB — intentionally stale (2,400ms > 1,500ms) to demonstrate circuit breaker!
	must(mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 250, FixedGasQuote: 0},
		TimestampMs: now - 2400,
		Sequence:    8810,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00050), Qty: fixed.MustFromFloat(500_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99910), Qty: fixed.MustFromFloat(500_000)}},
	}))

	// 3. XRPL Native CLOB (0.50 bps fee, ~$0.0002 ledger fee)
	must(mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueXRPL,
		VenueType:   domain.VenueTypeDEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)},
		TimestampMs: now - 210,
		Sequence:    93412001,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(650_000)},
			{Price: fixed.MustFromFloat(0.99982), Qty: fixed.MustFromFloat(1_250_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(650_000)},
			{Price: fixed.MustFromFloat(1.00018), Qty: fixed.MustFromFloat(1_250_000)},
		},
	}))

	// 4. Ethereum Curve StableSwap (25M/25M RLUSD-USDC, A=1000, 1.00 bps pool fee, $2.50 gas)
	curveSnap, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  25_000_000,
		ReserveQuote: 25_000_000,
		Amp:          1000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  now - 450,
		Sequence:     21450011,
	})
	must(err)
	must(mgr.UpdateSnapshot(curveSnap))

	// 5. Ethereum Uniswap v3 Concentrated Liquidity (1.00 bps tier, $3.00 gas)
	uniSnap, err := orderbook.DiscretizeUniswapV3(orderbook.UniswapV3PoolParams{
		Pair:         domain.PairRLUSDUSDC,
		CurrentPrice: 1.00001,
		Bands: []orderbook.UniswapV3Band{
			{PriceLower: 0.9995, PriceUpper: 1.0005, Liquidity: 900_000_000},
			{PriceLower: 0.9960, PriceUpper: 1.0040, Liquidity: 200_000_000},
		},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(3.00)},
		TimestampMs: now - 390,
		Sequence:    21450011,
	})
	must(err)
	must(mgr.UpdateSnapshot(uniSnap))
}

func loadEURCUSDC(mgr *orderbook.BookManager, now int64) {
	// 1. Coinbase EURC/USDC CLOB (4.00 bps taker)
	must(mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 400},
		TimestampMs: now - 90,
		Sequence:    4401,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08390), Qty: fixed.MustFromFloat(500_000)},
			{Price: fixed.MustFromFloat(1.08370), Qty: fixed.MustFromFloat(1_200_000)},
			{Price: fixed.MustFromFloat(1.08330), Qty: fixed.MustFromFloat(2_000_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(500_000)},
			{Price: fixed.MustFromFloat(1.08435), Qty: fixed.MustFromFloat(1_200_000)},
			{Price: fixed.MustFromFloat(1.08475), Qty: fixed.MustFromFloat(2_000_000)},
		},
	}))

	// 2. Kraken EURC/USDC CLOB (3.50 bps taker)
	must(mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350},
		TimestampMs: now - 140,
		Sequence:    3109,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08385), Qty: fixed.MustFromFloat(400_000)},
			{Price: fixed.MustFromFloat(1.08360), Qty: fixed.MustFromFloat(1_000_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08420), Qty: fixed.MustFromFloat(400_000)},
			{Price: fixed.MustFromFloat(1.08445), Qty: fixed.MustFromFloat(1_000_000)},
		},
	}))

	// 3. Ethereum Curve StableSwap-NG Rate-Scaled Pool (rate=1.0840, 1.50 bps fee, $2.50 gas)
	curveSnap, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair:         domain.PairEURCUSDC,
		ReserveBase:  15_000_000,
		ReserveQuote: 15_000_000 * 1.0840,
		Amp:          400,
		RateScale:    1.0840,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  now - 420,
		Sequence:     21450011,
	})
	must(err)
	must(mgr.UpdateSnapshot(curveSnap))

	// 4. Ethereum Uniswap v3 EURC/USDC (5.00 bps tier, $3.00 gas)
	uniSnap, err := orderbook.DiscretizeUniswapV3(orderbook.UniswapV3PoolParams{
		Pair:         domain.PairEURCUSDC,
		CurrentPrice: 1.08405,
		Bands: []orderbook.UniswapV3Band{
			{PriceLower: 1.0815, PriceUpper: 1.0865, Liquidity: 320_000_000},
			{PriceLower: 1.0700, PriceUpper: 1.0980, Liquidity: 90_000_000},
		},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 500, FixedGasQuote: fixed.MustFromFloat(3.00)},
		TimestampMs: now - 360,
		Sequence:    21450011,
	})
	must(err)
	must(mgr.UpdateSnapshot(uniSnap))
}

func printPairReport(book *orderbook.ConsolidatedBook, now int64, clips []float64) {
	health := book.Health(now)
	depth := book.Depth(now, 5)
	top := depth.Top

	fmt.Printf("\n>>> PAIR: %s  |  Active Venues: %d  |  Stale Evicted: %d\n",
		book.Pair(), len(health.ActiveVenues), len(health.StaleVenues))
	for _, vh := range health.Venues {
		status := "ACTIVE"
		if vh.Stale {
			status = "STALE (EVICTED)"
		}
		fmt.Printf("    - %-14s [%-20s] age=%4dms  status=%s\n", vh.Venue, vh.VenueType, vh.AgeMs, status)
	}
	fmt.Printf("    Consolidated TOB (Net of Fees): Bid=%s (%s) | Ask=%s (%s) | Mid=%s | Spread=%s\n",
		fixed.Format(top.BestBid, 6), top.BestBidVenue,
		fixed.Format(top.BestAsk, 6), top.BestAskVenue,
		fixed.Format(top.MidPrice, 6), fixed.FormatBps(top.SpreadPpm))

	fmt.Println("    Institutional Sweep VWAP Ladder:")
	fmt.Printf("    %-5s %-12s %-11s %-11s %-10s %-8s %s\n",
		"SIDE", "CLIP (BASE)", "VWAP", "ALL-IN", "IMPACT", "GAS", "VENUE BREAKDOWN")
	fmt.Println("    " + strings.Repeat("-", 74))

	for _, side := range []domain.Side{domain.SideBuy, domain.SideSell} {
		for _, clip := range clips {
			res, err := book.Sweep(side, fixed.MustFromFloat(clip), now)
			if err != nil {
				log.Fatalf("sweep %s %s %.0f failed: %v", book.Pair(), side, clip, err)
			}
			parts := make([]string, 0, len(res.Allocations))
			for _, a := range res.Allocations {
				pct := (fixed.ToFloat(a.FilledQty) / fixed.ToFloat(res.FilledQty)) * 100.0
				parts = append(parts, fmt.Sprintf("%s:%.0f%%", a.Venue, pct))
			}
			fmt.Printf("    %-5s %12.0f %-11s %-11s %-10s $%-7s %s\n",
				side,
				clip,
				fixed.Format(res.VWAP, 6),
				fixed.Format(res.AllInVWAP, 6),
				fixed.FormatBps(res.ImpactPpm),
				fixed.Format(res.TotalGasQuote, 2),
				strings.Join(parts, ", "),
			)
		}
	}
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
