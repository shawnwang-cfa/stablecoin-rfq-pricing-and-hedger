package rfq

import (
	"errors"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/inventory"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/orderbook"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/pricer"
)

func setupRFQEngine(t *testing.T, clock *int64) (*Engine, *inventory.Ledger) {
	t.Helper()
	mgr := orderbook.NewBookManager(orderbook.Config{
		MaxStalenessMs: 10_000,
		Clock:          func() int64 { return *clock },
	})
	_ = mgr.UpdateSnapshot(domain.VenueBookSnapshot{
		Venue:       domain.VenueCoinbase,
		VenueType:   domain.VenueTypeCEXCLOB,
		Pair:        domain.PairRLUSDUSDC,
		FeeSchedule: domain.FeeSchedule{TakerFeePpm: 200},
		TimestampMs: *clock,
		Sequence:    1,
		Bids:        []domain.PriceLevel{{Price: fixed.MustFromFloat(0.99995), Qty: fixed.MustFromFloat(5_000_000)}},
		Asks:        []domain.PriceLevel{{Price: fixed.MustFromFloat(1.00005), Qty: fixed.MustFromFloat(5_000_000)}},
	})
	inv := inventory.NewLedger(nil, nil)
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), nil)
	eng, err := NewEngine(p, inv, EngineConfig{
		DefaultTTLMs: 2000,
		Clock:        func() int64 { return *clock },
	})
	if err != nil {
		t.Fatalf("NewEngine error: %v", err)
	}
	return eng, inv
}

func TestEd25519SignedQuoteLifecycleTamperExpiryReplay(t *testing.T) {
	now := int64(1_700_000_000_000)
	eng, inv := setupRFQEngine(t, &now)

	sq, err := eng.RequestQuote(pricer.PriceRequest{
		ClientID:   "CIRCLE_MINT_1",
		ClientTier: pricer.Tier1Bank,
		Pair:       domain.PairRLUSDUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(1_000_000),
		NowMs:      now,
	}, 2000)
	if err != nil {
		t.Fatalf("RequestQuote error: %v", err)
	}
	if !eng.VerifySignature(sq) {
		t.Fatalf("freshly issued quote failed Ed25519 signature verification")
	}

	// 1. Tamper with quote price -> must fail Ed25519 signature check!
	tampered := sq
	tampered.QuotePrice -= 1000
	if _, err := eng.ExecuteQuote(tampered, now+500); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature on tampered quote, got %v", err)
	}

	// 2. Execute after TTL expiry (+2001ms) -> must reject with ErrQuoteExpired!
	if _, err := eng.ExecuteQuote(sq, now+2001); !errors.Is(err, ErrQuoteExpired) {
		t.Fatalf("expected ErrQuoteExpired, got %v", err)
	}

	// 3. Valid execution within TTL (+500ms) -> must fill and debit desk RLUSD inventory!
	before := inv.Balance(domain.RLUSD)
	receipt, err := eng.ExecuteQuote(sq, now+500)
	if err != nil {
		t.Fatalf("valid ExecuteQuote error: %v", err)
	}
	if receipt.BaseQty != fixed.MustFromFloat(1_000_000) || receipt.SpreadCapture <= 0 {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	if inv.Balance(domain.RLUSD) != before-fixed.MustFromFloat(1_000_000) {
		t.Fatalf("inventory not debited on client buy fill")
	}

	// 4. Replay exact same signed quote -> must reject with ErrQuoteAlreadyExecuted!
	if _, err := eng.ExecuteQuote(sq, now+600); !errors.Is(err, ErrQuoteAlreadyExecuted) {
		t.Fatalf("expected ErrQuoteAlreadyExecuted on replay, got %v", err)
	}
}

func BenchmarkRequestSignedQuote(b *testing.B) {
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
	p := pricer.NewPricer(mgr, inv, pricer.DefaultModelParams(), nil)
	eng, _ := NewEngine(p, inv, EngineConfig{DefaultTTLMs: 2000, Clock: func() int64 { return now }})
	req := pricer.PriceRequest{
		ClientID:   "BENCH_CLIENT",
		ClientTier: pricer.Tier1Bank,
		Pair:       domain.PairRLUSDUSDC,
		Side:       domain.SideBuy,
		BaseQty:    fixed.MustFromFloat(1_000_000),
		NowMs:      now,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = eng.RequestQuote(req, 2000)
	}
}
