package inventory

import (
	"errors"
	"math"
	"testing"

	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/domain"
	"github.com/shawnwang-cfa/stablecoin-rfq-pricing-and-hedger/internal/fixed"
)

func TestInventorySkewAndHardLimits(t *testing.T) {
	inv := NewLedger(map[domain.Currency]int64{
		domain.RLUSD: fixed.MustFromFloat(7_500_000), // Target 5M, Soft 2.5M -> q = +1.0
	}, nil)

	if q := inv.SkewRatio(domain.RLUSD); math.Abs(q-1.0) > 1e-6 {
		t.Fatalf("RLUSD SkewRatio = %.6f, want 1.0", q)
	}

	// Client BUYS 1M RLUSD -> desk sells 1M RLUSD (reduces long from 7.5M -> 6.5M).
	if err := inv.RecordClientFill(domain.PairRLUSDUSDC, domain.SideBuy, fixed.MustFromFloat(1_000_000), fixed.MustFromFloat(1.0002)); err != nil {
		t.Fatalf("RecordClientFill error: %v", err)
	}
	if got := inv.Balance(domain.RLUSD); got != fixed.MustFromFloat(6_500_000) {
		t.Fatalf("RLUSD balance = %s, want 6500000", fixed.Format(got, 2))
	}

	// Hard limit for RLUSD is 8M deviation (max balance 13M). Client selling 8M RLUSD would push balance to 14.5M -> must reject!
	err := inv.RecordClientFill(domain.PairRLUSDUSDC, domain.SideSell, fixed.MustFromFloat(8_000_000), fixed.MustFromFloat(0.9998))
	if !errors.Is(err, ErrHardLimitExceeded) {
		t.Fatalf("expected ErrHardLimitExceeded, got %v", err)
	}
}
