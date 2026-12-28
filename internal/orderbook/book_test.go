package orderbook

import (
	"errors"
	"sync"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

func buildInstitutionalRLUSDBook(t *testing.T, nowMs int64) *ConsolidatedBook {
	t.Helper()
	book, err := NewConsolidatedBook(domain.PairRLUSDUSDC, Config{
		MaxStalenessMs: 1500,
		Clock:          func() int64 { return nowMs },
	})
	if err != nil {
		t.Fatalf("NewConsolidatedBook error: %v", err)
	}

	// Coinbase CLOB: tight raw quotes, 3.00 bps institutional taker fee, 0 gas.
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300, FixedGasQuote: 0},
		TimestampMs: nowMs - 120,
		Sequence:    100,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(400_000)},
			{Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(800_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(400_000)},
			{Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(800_000)},
		},
	})

	// XRPL Native CLOB: slightly wider raw ask (1.00012), but ultra-low 0.50 bps fee + $0.0002 gas!
	// Net ask: 1.00012 * 1.00005 = 1.00017001 vs Coinbase net ask 1.00005 * 1.0003 = 1.00035002 -> XRPL wins!
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueXRPL,
		VenueType:   domain.VenueTypeDEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)},
		TimestampMs: nowMs - 200,
		Sequence:    50,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(0.99988), Qty: fixed.MustFromFloat(600_000)},
			{Price: fixed.MustFromFloat(0.99980), Qty: fixed.MustFromFloat(1_000_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.00012), Qty: fixed.MustFromFloat(600_000)},
			{Price: fixed.MustFromFloat(1.00020), Qty: fixed.MustFromFloat(1_000_000)},
		},
	})

	// Curve StableSwap: deep 25M/25M pool, 1.00 bps fee, $2.50 Ethereum gas.
	curveSnap, err := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  25_000_000,
		ReserveQuote: 25_000_000,
		Amp:          1000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  nowMs - 400,
		Sequence:     20,
	})
	if err != nil {
		t.Fatalf("curve discretize error: %v", err)
	}
	mustUpdate(t, book, curveSnap)

	return book
}

func mustUpdate(t *testing.T, book *ConsolidatedBook, snap domain.VenueBookSnapshot) {
	t.Helper()
	if err := book.UpdateSnapshot(snap); err != nil {
		t.Fatalf("UpdateSnapshot(%s) error: %v", snap.Venue, err)
	}
}

func TestFeeAdjustedPricePriorityAndMultiVenueSweep(t *testing.T) {
	now := int64(1_700_000_010_000)
	book := buildInstitutionalRLUSDBook(t, now)

	depth := book.Depth(now, 10)
	if depth.Top.ActiveVenues != 3 || depth.Top.StaleVenues != 0 {
		t.Fatalf("unexpected venue counts: active=%d stale=%d", depth.Top.ActiveVenues, depth.Top.StaleVenues)
	}
	// Curve (1.000001 * 1.0001 = ~1.000101) should beat XRPL (~1.000170) and Coinbase (~1.000350) on net ask.
	if depth.Top.BestAskVenue != domain.VenueCurve {
		t.Fatalf("BestAskVenue = %s (net=%s), want %s",
			depth.Top.BestAskVenue, fixed.Format(depth.Top.BestAsk, 6), domain.VenueCurve)
	}

	// Sweep $1,000,000 BUY -> should route across Curve and XRPL (and potentially Coinbase if needed).
	res, err := book.Sweep(domain.SideBuy, fixed.MustFromFloat(1_000_000), now)
	if err != nil {
		t.Fatalf("Sweep error: %v", err)
	}
	if !res.FullyFilled || res.FilledQty != fixed.MustFromFloat(1_000_000) {
		t.Fatalf("expected full 1M fill, got filled=%s", fixed.Format(res.FilledQty, 2))
	}
	if res.AllInVWAP <= res.VWAP {
		t.Fatalf("expected AllInVWAP (%d) > VWAP (%d) on BUY with positive gas", res.AllInVWAP, res.VWAP)
	}
	if len(res.Allocations) < 1 {
		t.Fatalf("expected >=1 venue allocation")
	}
}

func TestStalenessCircuitBreakerAndRecovery(t *testing.T) {
	now := int64(1_700_000_010_000)
	book := buildInstitutionalRLUSDBook(t, now)

	// Add Kraken snapshot that is 2500ms old (> 1500ms threshold) with an artificially cheap ask.
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100},
		TimestampMs: now - 2500, // STALE!
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99999), Qty: fixed.MustFromFloat(500_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99900), Qty: fixed.MustFromFloat(500_000)}},
	})

	health := book.Health(now)
	if !health.Healthy || len(health.StaleVenues) != 1 || health.StaleVenues[0] != domain.VenueKraken {
		t.Fatalf("expected Kraken to be marked stale, got health=%+v", health)
	}

	depth := book.Depth(now, 5)
	if depth.Top.BestAskVenue == domain.VenueKraken {
		t.Fatalf("stale Kraken quote leaked into BestAsk!")
	}

	// Refresh Kraken with a fresh timestamp -> must recover automatically.
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100},
		TimestampMs: now - 50,
		Sequence:    2,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99999), Qty: fixed.MustFromFloat(500_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00001), Qty: fixed.MustFromFloat(500_000)}},
	})
	healthAfter := book.Health(now)
	if len(healthAfter.StaleVenues) != 0 || len(healthAfter.ActiveVenues) != 4 {
		t.Fatalf("expected Kraken recovery, got active=%v stale=%v", healthAfter.ActiveVenues, healthAfter.StaleVenues)
	}

	// Advance time far into future -> all venues stale -> Sweep must fail cleanly.
	if _, err := book.Sweep(domain.SideBuy, fixed.MustFromFloat(100_000), now+10_000); !errors.Is(err, ErrNoActiveLiquidity) {
		t.Fatalf("expected ErrNoActiveLiquidity when all venues stale, got %v", err)
	}
}

func TestGasAwarePruningSkipsDustOnChainFill(t *testing.T) {
	now := int64(1_700_000_010_000)
	book, err := NewConsolidatedBook(domain.PairUSDCUSD, Config{MaxStalenessMs: 1500})
	if err != nil {
		t.Fatalf("NewConsolidatedBook error: %v", err)
	}

	// Curve offers 0.5 bps cheaper net ask than Coinbase, BUT has $15 fixed gas.
	// For a small $1,000 sweep, $15 gas = 150 bps! Pruning must skip Curve and route 100% to Coinbase.
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueCurve,
		VenueType:   domain.VenueTypeCurveStableSwap,
		Pair:        domain.PairUSDCUSD,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(15.00)},
		TimestampMs: now,
		Sequence:    1,
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00000), Qty: fixed.MustFromFloat(600_000)}},
	})
	mustUpdate(t, book, domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairUSDCUSD,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: 0},
		TimestampMs: now,
		Sequence:    1,
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00000), Qty: fixed.MustFromFloat(600_000)}},
	})

	small, err := book.Sweep(domain.SideBuy, fixed.MustFromFloat(1_000), now)
	if err != nil {
		t.Fatalf("small sweep error: %v", err)
	}
	if len(small.Allocations) != 1 || small.Allocations[0].Venue != domain.VenueCoinbase {
		t.Fatalf("expected gas-aware pruning to route $1k sweep to Coinbase, got %+v", small.Allocations)
	}

	// For a large $500,000 sweep, 0.5 bps saves $25 > $15 gas -> Curve SHOULD win!
	large, err := book.Sweep(domain.SideBuy, fixed.MustFromFloat(500_000), now)
	if err != nil {
		t.Fatalf("large sweep error: %v", err)
	}
	if len(large.Allocations) != 1 || large.Allocations[0].Venue != domain.VenueCurve {
		t.Fatalf("expected $500k sweep to use Curve despite gas, got %+v", large.Allocations)
	}
}

func TestOutOfOrderSequenceRejected(t *testing.T) {
	now := int64(1_700_000_010_000)
	book, _ := NewConsolidatedBook(domain.PairUSDCUSD, Config{})
	snap := domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairUSDCUSD,
		TimestampMs: now,
		Sequence:    10,
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.0001), Qty: fixed.MustFromFloat(100_000)}},
	}
	if err := book.UpdateSnapshot(snap); err != nil {
		t.Fatalf("seq 10 failed: %v", err)
	}
	snap.Sequence = 9
	if err := book.UpdateSnapshot(snap); !errors.Is(err, ErrStaleSequence) {
		t.Fatalf("expected ErrStaleSequence for seq 9, got %v", err)
	}
}

func TestConcurrentReadWriteRaceSafety(t *testing.T) {
	now := int64(1_700_000_010_000)
	book := buildInstitutionalRLUSDBook(t, now)

	var wg sync.WaitGroup
	// 4 writers updating Coinbase & XRPL concurrently.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 1; i <= 200; i++ {
				_ = book.UpdateSnapshot(domain.VenueBookSnapshot{
					Venue:       domain.VenueCoinbase,
					VenueType:   domain.VenueTypeCEXCLOB,
					Pair:        domain.PairRLUSDUSDC,
					FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
					TimestampMs: now,
					Sequence:    uint64(200 + i),
					Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99994), Qty: fixed.MustFromFloat(500_000)}},
					Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00006), Qty: fixed.MustFromFloat(500_000)}},
				})
			}
		}(w)
	}
	// 8 readers executing Sweep & Depth concurrently.
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = book.Depth(now, 5)
				_, _ = book.Sweep(domain.SideBuy, fixed.MustFromFloat(1_000_000), now)
				_, _ = book.Sweep(domain.SideSell, fixed.MustFromFloat(1_000_000), now)
			}
		}()
	}
	wg.Wait()
}

func BenchmarkSnapshotUpdate(b *testing.B) {
	now := int64(1_700_000_010_000)
	book, _ := NewConsolidatedBook(domain.PairRLUSDUSDC, Config{MaxStalenessMs: 1500})
	snap := domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
		TimestampMs: now,
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(250_000)},
			{Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(500_000)},
			{Price: fixed.MustFromFloat(0.99985), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(0.99980), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(0.99970), Qty: fixed.MustFromFloat(3_000_000)},
		},
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(250_000)},
			{Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(500_000)},
			{Price: fixed.MustFromFloat(1.00015), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.00020), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(1.00030), Qty: fixed.MustFromFloat(3_000_000)},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap.Sequence = uint64(i + 1)
		_ = book.UpdateSnapshot(snap)
	}
}

func BenchmarkConsolidatedSweep1M(b *testing.B) {
	now := int64(1_700_000_010_000)
	book, _ := NewConsolidatedBook(domain.PairRLUSDUSDC, Config{MaxStalenessMs: 1500})
	_ = book.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(500_000)}, {Price: fixed.MustFromFloat(0.99990), Qty: fixed.MustFromFloat(1_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(500_000)}, {Price: fixed.MustFromFloat(1.00010), Qty: fixed.MustFromFloat(1_000_000)}},
	})
	_ = book.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueXRPL,
		VenueType:   domain.VenueTypeDEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99988), Qty: fixed.MustFromFloat(600_000)}, {Price: fixed.MustFromFloat(0.99980), Qty: fixed.MustFromFloat(1_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00012), Qty: fixed.MustFromFloat(600_000)}, {Price: fixed.MustFromFloat(1.00020), Qty: fixed.MustFromFloat(1_000_000)}},
	})
	curveSnap, _ := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  25_000_000,
		ReserveQuote: 25_000_000,
		Amp:          1000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  now,
		Sequence:     1,
	})
	_ = book.UpdateSnapshot(curveSnap)
	uniSnap, _ := DiscretizeUniswapV3(UniswapV3PoolParams{
		Pair:         domain.PairRLUSDUSDC,
		CurrentPrice: 1.0000,
		Bands: []UniswapV3Band{
			{PriceLower: 0.9995, PriceUpper: 1.0005, Liquidity: 800_000_000},
			{PriceLower: 0.9950, PriceUpper: 1.0050, Liquidity: 150_000_000},
		},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(3.00)},
		TimestampMs: now,
		Sequence:    1,
	})
	_ = book.UpdateSnapshot(uniSnap)

	qty := fixed.MustFromFloat(1_000_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = book.Sweep(domain.SideBuy, qty, now)
	}
}
