package orderbook

import (
	"math"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

func TestCurveStableSwapInvariantAndMonotonicity(t *testing.T) {
	// Verify D conservation and quadratic get_y roundtrip accuracy.
	x, y, amp := 25_000_000.0, 25_000_000.0, 1000.0
	d, err := solveStableSwapD(x, y, amp)
	if err != nil {
		t.Fatalf("solveStableSwapD error: %v", err)
	}
	if math.Abs(d-50_000_000.0) > 1e-6 {
		t.Fatalf("balanced pool D = %.6f, want 50,000,000", d)
	}

	xNew := x - 1_000_000.0
	yNew, err := solveStableSwapY(xNew, d, amp)
	if err != nil {
		t.Fatalf("solveStableSwapY error: %v", err)
	}
	dCheck, err := solveStableSwapD(xNew, yNew, amp)
	if err != nil {
		t.Fatalf("solveStableSwapD check error: %v", err)
	}
	if math.Abs(dCheck-d) > 1e-5 {
		t.Fatalf("invariant drift: d=%.6f dCheck=%.6f", d, dCheck)
	}

	// Discretize balanced RLUSD/USDC pool and assert strict monotonicity of levels.
	snap, err := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  25_000_000,
		ReserveQuote: 25_000_000,
		Amp:          1000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  1_700_000_000_000,
		Sequence:     1,
	})
	if err != nil {
		t.Fatalf("DiscretizeCurveStableSwap error: %v", err)
	}
	if len(snap.Asks) != len(DefaultAMMSlices) || len(snap.Bids) != len(DefaultAMMSlices) {
		t.Fatalf("unexpected level counts: asks=%d bids=%d", len(snap.Asks), len(snap.Bids))
	}
	for i := 1; i < len(snap.Asks); i++ {
		if snap.Asks[i].Price <= snap.Asks[i-1].Price {
			t.Fatalf("Curve asks not strictly ascending at %d: %d <= %d", i, snap.Asks[i].Price, snap.Asks[i-1].Price)
		}
	}
	for i := 1; i < len(snap.Bids); i++ {
		if snap.Bids[i].Price >= snap.Bids[i-1].Price {
			t.Fatalf("Curve bids not strictly descending at %d: %d >= %d", i, snap.Bids[i].Price, snap.Bids[i-1].Price)
		}
	}
	// Best bid < 1.0 < best ask for a balanced 1:1 pool.
	if snap.Bids[0].Price >= fixed.Scale || snap.Asks[0].Price <= fixed.Scale {
		t.Fatalf("expected balanced pool top levels straddling 1.0, got bid=%s ask=%s",
			fixed.Format(snap.Bids[0].Price, 6), fixed.Format(snap.Asks[0].Price, 6))
	}
}

func TestCurveAmplificationTightensSlippage(t *testing.T) {
	lowA, err := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  20_000_000,
		ReserveQuote: 20_000_000,
		Amp:          50,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100},
		SliceSizes:   []float64{2_000_000},
		TimestampMs:  1_700_000_000_000,
	})
	if err != nil {
		t.Fatalf("lowA error: %v", err)
	}
	highA, err := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairRLUSDUSDC,
		ReserveBase:  20_000_000,
		ReserveQuote: 20_000_000,
		Amp:          2000,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 100},
		SliceSizes:   []float64{2_000_000},
		TimestampMs:  1_700_000_000_000,
	})
	if err != nil {
		t.Fatalf("highA error: %v", err)
	}
	if highA.Asks[0].Price >= lowA.Asks[0].Price {
		t.Fatalf("expected higher A to produce tighter ask price: highA=%s lowA=%s",
			fixed.Format(highA.Asks[0].Price, 6), fixed.Format(lowA.Asks[0].Price, 6))
	}
}

func TestCurveRateScaledFXPool(t *testing.T) {
	// EURC/USDC rate-scaled pool around 1.0840.
	snap, err := DiscretizeCurveStableSwap(CurvePoolParams{
		Pair:         domain.PairEURCUSDC,
		ReserveBase:  15_000_000,
		ReserveQuote: 15_000_000 * 1.0840,
		Amp:          400,
		RateScale:    1.0840,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.00)},
		SliceSizes:   []float64{100_000, 500_000},
		TimestampMs:  1_700_000_000_000,
	})
	if err != nil {
		t.Fatalf("rate-scaled curve error: %v", err)
	}
	ask0 := fixed.ToFloat(snap.Asks[0].Price)
	bid0 := fixed.ToFloat(snap.Bids[0].Price)
	if ask0 < 1.0840 || ask0 > 1.0850 {
		t.Fatalf("unexpected EURC/USDC ask0=%.6f", ask0)
	}
	if bid0 > 1.0840 || bid0 < 1.0830 {
		t.Fatalf("unexpected EURC/USDC bid0=%.6f", bid0)
	}
}

func TestUniswapV3MultiTickDiscretization(t *testing.T) {
	// Tight inner band [0.9995, 1.0005] + wide outer band [0.9950, 1.0050] on RLUSD/USDC.
	snap, err := DiscretizeUniswapV3(UniswapV3PoolParams{
		Pair:         domain.PairRLUSDUSDC,
		CurrentPrice: 1.0000,
		Bands: []UniswapV3Band{
			{PriceLower: 0.9995, PriceUpper: 1.0005, Liquidity: 800_000_000},
			{PriceLower: 0.9950, PriceUpper: 1.0050, Liquidity: 150_000_000},
		},
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 100, FixedGasQuote: fixed.MustFromFloat(3.00)},
		SliceSizes:  []float64{100_000, 250_000, 500_000, 1_000_000},
		TimestampMs: 1_700_000_000_000,
		Sequence:    7,
	})
	if err != nil {
		t.Fatalf("DiscretizeUniswapV3 error: %v", err)
	}
	if len(snap.Asks) < 3 || len(snap.Bids) < 3 {
		t.Fatalf("expected >=3 levels per side, got asks=%d bids=%d", len(snap.Asks), len(snap.Bids))
	}
	// Verify strict monotonicity across tick crossings.
	for i := 1; i < len(snap.Asks); i++ {
		if snap.Asks[i].Price <= snap.Asks[i-1].Price {
			t.Fatalf("UniV3 asks not strictly ascending at %d: %d <= %d", i, snap.Asks[i].Price, snap.Asks[i-1].Price)
		}
	}
	for i := 1; i < len(snap.Bids); i++ {
		if snap.Bids[i].Price >= snap.Bids[i-1].Price {
			t.Fatalf("UniV3 bids not strictly descending at %d: %d >= %d", i, snap.Bids[i].Price, snap.Bids[i-1].Price)
		}
	}
	// Check exact UniV3 geometric mean identity on first slice within inner band:
	// Total active L = 950,000,000. For dx = 100,000 starting at sqrtP=1.0:
	// 1/sqrtP1 = 1 - 100,000 / 950,000,000 -> expected marginal price = 1.0 * sqrtP1 = 1 / (1 - dx/L).
	wantAsk0 := 1.0 / (1.0 - 100_000.0/950_000_000.0)
	gotAsk0 := fixed.ToFloat(snap.Asks[0].Price)
	if math.Abs(gotAsk0-wantAsk0) > 1e-7 {
		t.Fatalf("UniV3 ask0 = %.8f, want %.8f (exact sqrt-price identity)", gotAsk0, wantAsk0)
	}
}
