package hedger

import (
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/sor"
)

func TestInternalizationNettingAndPartialFillWaterfall(t *testing.T) {
	now := int64(1_700_000_000_000)
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: func() int64 { return now }})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueCoinbase, VenueType: domain.VenueTypeCEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200}, TimestampMs: now, Sequence: 1,
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00004), Qty: fixed.MustFromFloat(3_000_000)}},
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99996), Qty: fixed.MustFromFloat(3_000_000)}},
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue: domain.VenueXRPL, VenueType: domain.VenueTypeDEXCLOB, Pair: domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 50, FixedGasQuote: fixed.MustFromFloat(0.0002)}, TimestampMs: now, Sequence: 1,
		Asks: []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00008), Qty: fixed.MustFromFloat(3_000_000)}},
		Bids: []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99992), Qty: fixed.MustFromFloat(3_000_000)}},
	})

	inv := inventory.NewLedger(nil, nil)
	router := sor.NewRouter(mgr, sor.RouterConfig{AMMMEVBufferPpm: 15})
	// Simulate XRPL only filling 50% on IOC -> residual 50% must waterfall automatically to Coinbase!
	exec := &SimulatedExecutor{
		FillRatioByVenue: map[domain.VenueID]float64{
			domain.VenueXRPL:     0.50,
			domain.VenueCoinbase: 1.00,
		},
	}
	h := NewAutoHedger(router, inv, exec, Config{
		InternalizeThreshold: fixed.MustFromFloat(250_000),
		MaxWaterfallRounds:   3,
	})

	// 1. Small client BUY $150k -> internalized (no external hedge).
	ex1, err := h.OnClientFill(rfq.FillReceipt{
		Pair: domain.PairRLUSDUSDC, Side: domain.SideBuy,
		BaseQty: fixed.MustFromFloat(150_000), ExecutedAtMs: now, SpreadCapture: fixed.MustFromFloat(30),
	})
	if err != nil || ex1 != nil {
		t.Fatalf("expected $150k fill to internalize, got ex=%+v err=%v", ex1, err)
	}
	// 2. Opposing client SELL $120k -> offsets $120k internally for free! Net exposure now -$30k.
	ex2, err := h.OnClientFill(rfq.FillReceipt{
		Pair: domain.PairRLUSDUSDC, Side: domain.SideSell,
		BaseQty: fixed.MustFromFloat(120_000), ExecutedAtMs: now, SpreadCapture: fixed.MustFromFloat(24),
	})
	if err != nil || ex2 != nil {
		t.Fatalf("expected $120k opposing fill to internalize, got ex=%+v err=%v", ex2, err)
	}
	if sum := h.Summary(); sum.InternalizedBaseQty != fixed.MustFromFloat(120_000) {
		t.Fatalf("expected $120k internalized, got %s", fixed.Format(sum.InternalizedBaseQty, 2))
	}

	// 3. Large client BUY $1,000,000 -> net exposure -$1,030,000 -> triggers external BUY hedge + waterfall!
	ex3, err := h.OnClientFill(rfq.FillReceipt{
		Pair: domain.PairRLUSDUSDC, Side: domain.SideBuy,
		BaseQty: fixed.MustFromFloat(1_000_000), ExecutedAtMs: now, SpreadCapture: fixed.MustFromFloat(350),
	})
	if err != nil || ex3 == nil {
		t.Fatalf("expected external hedge execution, got ex=%+v err=%v", ex3, err)
	}
	if ex3.WaterfallRounds < 2 {
		t.Fatalf("expected >=2 waterfall rounds after XRPL 50%% partial fill, got %d", ex3.WaterfallRounds)
	}
	if ex3.FilledBaseQty != fixed.MustFromFloat(1_030_000) {
		t.Fatalf("expected full $1,030,000 hedge fill across waterfall, got %s", fixed.Format(ex3.FilledBaseQty, 2))
	}
	if h.NetExposure(domain.PairRLUSDUSDC) != 0 {
		t.Fatalf("expected zero net exposure after full hedge, got %d", h.NetExposure(domain.PairRLUSDUSDC))
	}
}
