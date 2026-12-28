package sor

import (
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

func buildMultiVenueEURCBook(t *testing.T, now int64) *orderbook.BookManager {
	t.Helper()
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: func() int64 { return now }})

	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350},
		TimestampMs: now,
		Sequence:    1,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08460), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(1.08530), Qty: fixed.MustFromFloat(3_000_000)},
		},
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08385), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08340), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(1.08270), Qty: fixed.MustFromFloat(3_000_000)},
		},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300},
		TimestampMs: now,
		Sequence:    1,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08420), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08470), Qty: fixed.MustFromFloat(2_500_000)},
			{Price: fixed.MustFromFloat(1.08540), Qty: fixed.MustFromFloat(2_500_000)},
		},
		Bids: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08380), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08330), Qty: fixed.MustFromFloat(2_500_000)},
			{Price: fixed.MustFromFloat(1.08260), Qty: fixed.MustFromFloat(2_500_000)},
		},
	})
	curveSnap, err := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair:         domain.PairEURCUSDC,
		ReserveBase:  15_000_000,
		ReserveQuote: 15_000_000 * 1.0840,
		Amp:          400,
		RateScale:    1.0840,
		FeeSchedule:  domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs:  now,
		Sequence:     1,
	})
	if err != nil {
		t.Fatalf("curve discretize: %v", err)
	}
	_ = mgr.UpdateSnapshot(curveSnap)
	return mgr
}

func TestSORBeatsSingleVenueOn5MEURCSplit(t *testing.T) {
	now := int64(1_700_000_000_000)
	mgr := buildMultiVenueEURCBook(t, now)
	r := NewRouter(mgr, RouterConfig{AMMMEVBufferPpm: 15})

	plan, err := r.Route(domain.PairEURCUSDC, domain.SideBuy, fixed.MustFromFloat(5_000_000), now, nil)
	if err != nil {
		t.Fatalf("Route error: %v", err)
	}
	if !plan.FullyCovered || len(plan.Children) < 2 {
		t.Fatalf("expected multi-venue full split, got covered=%v children=%d", plan.FullyCovered, len(plan.Children))
	}
	if plan.SavingsQuote <= 0 || plan.SavingsPpm <= 0 {
		t.Fatalf("expected positive savings vs single venue (%s), got savings=$%s (%d ppm)",
			plan.SingleVenueBest, fixed.Format(plan.SavingsQuote, 2), plan.SavingsPpm)
	}
}

func BenchmarkSORRoute5M(b *testing.B) {
	now := int64(1_700_000_000_000)
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: func() int64 { return now }})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 350}, TimestampMs: now, Sequence: 1,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08415), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08460), Qty: fixed.MustFromFloat(2_000_000)},
			{Price: fixed.MustFromFloat(1.08530), Qty: fixed.MustFromFloat(3_000_000)},
		},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueKraken, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 300}, TimestampMs: now, Sequence: 1,
		Asks: []domain.PriceLevel{
			{Price: fixed.MustFromFloat(1.08420), Qty: fixed.MustFromFloat(1_000_000)},
			{Price: fixed.MustFromFloat(1.08470), Qty: fixed.MustFromFloat(2_500_000)},
		},
	})
	curveSnap, _ := orderbook.DiscretizeCurveStableSwap(orderbook.CurvePoolParams{
		Pair: domain.PairEURCUSDC, ReserveBase: 15_000_000, ReserveQuote: 15_000_000 * 1.0840,
		Amp: 400, RateScale: 1.0840, FeeSchedule: domain.FeeSchedule{TakerFeePpm: 150, FixedGasQuote: fixed.MustFromFloat(2.50)},
		TimestampMs: now, Sequence: 1,
	})
	_ = mgr.UpdateSnapshot(curveSnap)
	r := NewRouter(mgr, RouterConfig{AMMMEVBufferPpm: 15})
	qty := fixed.MustFromFloat(5_000_000)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = r.Route(domain.PairEURCUSDC, domain.SideBuy, qty, now, nil)
	}
}
