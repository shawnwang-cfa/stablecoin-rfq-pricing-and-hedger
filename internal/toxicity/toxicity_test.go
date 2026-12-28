package toxicity

import (
	"errors"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/rfq"
)

func TestVPINBalancedVsOneSidedToxicFlow(t *testing.T) {
	v := NewVPINCalculator(100_000, 10, 0.0005)
	// Balanced alternating buy/sell flow -> low VPIN (~0.0).
	for i := 0; i < 10; i++ {
		v.RecordSignedVolume(domain.SideBuy, 50_000)
		v.RecordSignedVolume(domain.SideSell, 50_000)
	}
	if s := v.Score(); s > 0.05 {
		t.Fatalf("balanced flow VPIN = %.4f, want ~0.0", s)
	}

	// Sustained one-sided informed buying -> VPIN climbs to 1.0!
	for i := 0; i < 10; i++ {
		v.RecordSignedVolume(domain.SideBuy, 100_000)
	}
	if s := v.Score(); s < 0.99 {
		t.Fatalf("one-sided flow VPIN = %.4f, want ~1.0", s)
	}
}

func TestMarkoutTrackerSeparatesToxicSniperFromBenignClient(t *testing.T) {
	mt := NewMarkoutTracker([]int64{1_000, 5_000})
	t0 := int64(1_700_000_000_000)

	// Toxic sniper buys RLUSD/USDC at 1.0000 right before mid jumps +8 bps to 1.0008.
	mt.OnFill(rfq.FillReceipt{
		ClientID:     "TOXIC_HFT",
		Pair:         domain.PairRLUSDUSDC,
		Side:         domain.SideBuy,
		ReferenceMid: fixed.MustFromFloat(1.0000),
		ExecPrice:    fixed.MustFromFloat(1.0001),
		ExecutedAtMs: t0,
	})
	// Benign corporate sells at 1.0000 right before mid jumps +8 bps (desk wins +8 bps!).
	mt.OnFill(rfq.FillReceipt{
		ClientID:     "CORP_TREASURY",
		Pair:         domain.PairRLUSDUSDC,
		Side:         domain.SideSell,
		ReferenceMid: fixed.MustFromFloat(1.0000),
		ExecPrice:    fixed.MustFromFloat(0.9999),
		ExecutedAtMs: t0,
	})

	mt.ObserveMid(domain.PairRLUSDUSDC, fixed.MustFromFloat(1.0008), t0+5_000)

	toxicSC := mt.Scorecard("TOXIC_HFT")
	if toxicSC.AdverseSelectionPpm < 750 || toxicSC.AdverseSelectionPpm > 850 {
		t.Fatalf("expected ~800 ppm (8 bps) adverse selection on TOXIC_HFT, got %d ppm", toxicSC.AdverseSelectionPpm)
	}
	benignSC := mt.Scorecard("CORP_TREASURY")
	if benignSC.AdverseSelectionPpm != 0 {
		t.Fatalf("expected 0 adverse selection on benign client, got %d ppm", benignSC.AdverseSelectionPpm)
	}
}

func TestDynamicGuardWidensSpreadAndHaltsOnDepegAndKillSwitch(t *testing.T) {
	now := int64(1_700_000_000_000)
	mgr := orderbook.NewBookManager(orderbook.Config{MaxStalenessMs: 10_000, Clock: func() int64 { return now }})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200},
		TimestampMs: now,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	inv := inventory.NewLedger(nil, nil)
	vpin := NewVPINCalculator(100_000, 10, 0.0005)
	mt := NewMarkoutTracker([]int64{1_000})
	guard := NewDynamicGuard(vpin, mt, DefaultGuardConfig())
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), guard)

	baseQuote, err := p.Price(pricer.PriceRequest{
		ClientID:   "SNIPER_1",
		ClientTier: pricer.Tier1Bank,
		Pair:       domain.PairRLUSDUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(500_000),
		NowMs:      now,
	})
	if err != nil {
		t.Fatalf("baseline Price error: %v", err)
	}

	// Inject toxic markout against SNIPER_1 (+6 bps jump right after fill).
	mt.OnFill(rfq.FillReceipt{
		ClientID:     "SNIPER_1",
		Pair:         domain.PairRLUSDUSDC,
		Side:         domain.SideBuy,
		ReferenceMid: fixed.MustFromFloat(1.0000),
		ExecPrice:    fixed.MustFromFloat(1.0001),
		ExecutedAtMs: now - 2000,
	})
	mt.ObserveMid(domain.PairRLUSDUSDC, fixed.MustFromFloat(1.0006), now)

	widenedQuote, err := p.Price(pricer.PriceRequest{
		ClientID:   "SNIPER_1",
		ClientTier: pricer.Tier1Bank,
		Pair:       domain.PairRLUSDUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(500_000),
		NowMs:      now,
	})
	if err != nil {
		t.Fatalf("widened Price error: %v", err)
	}
	if !widenedQuote.GuardrailApplied || widenedQuote.QuotePrice <= baseQuote.QuotePrice {
		t.Fatalf("expected widened ask for toxic sniper: base=%s widened=%s",
			fixed.Format(baseQuote.QuotePrice, 6), fixed.Format(widenedQuote.QuotePrice, 6))
	}

	// Engage kill-switch -> must halt quoting immediately.
	guard.SetKillSwitch(true, "emergency depeg drill")
	_, err = p.Price(pricer.PriceRequest{
		ClientID:   "BENIGN",
		ClientTier: pricer.Tier1Bank,
		Pair:       domain.PairRLUSDUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(100_000),
		NowMs:      now,
	})
	if !errors.Is(err, pricer.ErrQuoteHalted) {
		t.Fatalf("expected ErrQuoteHalted on kill-switch, got %v", err)
	}
}
