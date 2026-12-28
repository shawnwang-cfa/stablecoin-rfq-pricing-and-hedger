package pricer

import (
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
)

func setupTestBookManager(t *testing.T, now int64) *orderbook.BookManager {
	t.Helper()
	mgr := orderbook.NewBookManager(orderbook.Config{
		MaxStalenessMs: 5000,
		Clock:          func() int64 { return now },
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairEURCUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08390), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.08410), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueKraken,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairUSDCCAD,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39200), Qty: fixed.MustFromFloat(8_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.39240), Qty: fixed.MustFromFloat(8_000_000)}},
	})
	return mgr
}

func TestAvellanedaStoikovInventorySkewDirection(t *testing.T) {
	now := int64(1_700_000_000_000)
	mgr := setupTestBookManager(t, now)

	// Neutral inventory vs heavily long EURC inventory (+2x soft limit).
	neutralInv := inventory.NewLedger(nil, nil)
	longInv := inventory.NewLedger(map[domain.Currency]int64{
		domain.EURC: fixed.MustFromFloat(9_000_000), // Target 5M, Soft 2M -> q = +2.0
	}, nil)

	pNeutral := NewPricer(mgr, neutralInv, DefaultModelParams(), nil)
	pLong := NewPricer(mgr, longInv, DefaultModelParams(), nil)

	req := PriceRequest{
		ClientID:   "BANK_A",
		ClientTier: Tier1Bank,
		Pair:       domain.PairEURCUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(500_000),
		NowMs:      now,
	}
	qNeutral, err := pNeutral.Price(req)
	if err != nil {
		t.Fatalf("neutral Price error: %v", err)
	}
	qLong, err := pLong.Price(req)
	if err != nil {
		t.Fatalf("long Price error: %v", err)
	}

	// When desk is heavily long EURC, reservation skew must be negative (cheaper ask to attract client buys!).
	if qLong.InventorySkewPpm >= 0 {
		t.Fatalf("expected negative skew when long EURC, got %d ppm", qLong.InventorySkewPpm)
	}
	if qLong.QuotePrice >= qNeutral.QuotePrice {
		t.Fatalf("long-inventory ask (%s) must be lower than neutral ask (%s) to offload inventory",
			fixed.Format(qLong.QuotePrice, 6), fixed.Format(qNeutral.QuotePrice, 6))
	}
}

func TestTriangularCrossSynthesisEURCCAD(t *testing.T) {
	now := int64(1_700_000_000_000)
	mgr := setupTestBookManager(t, now)
	inv := inventory.NewLedger(nil, nil)
	p := NewPricer(mgr, inv, DefaultModelParams(), nil)

	eurcCad := domain.Pair{Base: domain.EURC, Quote: domain.CAD}
	q, err := p.Price(PriceRequest{
		ClientID:   "RBC_CORP",
		ClientTier: TierCorpTreasury,
		Pair:       eurcCad,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(250_000),
		NowMs:      now,
	})
	if err != nil {
		t.Fatalf("triangular EURC/CAD Price error: %v", err)
	}
	if !q.SyntheticCross {
		t.Fatalf("expected SyntheticCross=true for EURC/CAD")
	}
	// ~1.0840 * 1.3922 = ~1.5091
	px := fixed.ToFloat(q.QuotePrice)
	if px < 1.505 || px > 1.515 {
		t.Fatalf("unexpected synthetic EURC/CAD quote price %.6f", px)
	}
}
