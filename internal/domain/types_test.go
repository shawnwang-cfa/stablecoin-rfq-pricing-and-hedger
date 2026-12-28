package domain

import "testing"

func TestParsePairAndValidation(t *testing.T) {
	p, err := ParsePair(" rlusd/usdc ")
	if err != nil {
		t.Fatalf("ParsePair error: %v", err)
	}
	if p != PairRLUSDUSDC || p.String() != "RLUSD/USDC" {
		t.Fatalf("got %+v (%s), want RLUSD/USDC", p, p.String())
	}
	if _, err := ParsePair("USDC/USDC"); err == nil {
		t.Fatalf("expected error for identical base/quote")
	}
	if _, err := ParsePair("INVALID"); err == nil {
		t.Fatalf("expected error for malformed pair")
	}
}

func TestSideAndFeeScheduleValidation(t *testing.T) {
	if err := SideBuy.Validate(); err != nil {
		t.Fatalf("SideBuy validate failed: %v", err)
	}
	if err := Side("HOLD").Validate(); err == nil {
		t.Fatalf("expected invalid side error")
	}
	if err := (FeeSchedule{TakerFeePpm: 100, FixedGasQuote: 0}).Validate(); err != nil {
		t.Fatalf("valid FeeSchedule failed: %v", err)
	}
	if err := (FeeSchedule{TakerFeePpm: -1}).Validate(); err == nil {
		t.Fatalf("expected negative taker fee error")
	}
	if err := (FeeSchedule{TakerFeePpm: 1_000_000}).Validate(); err == nil {
		t.Fatalf("expected 100%% taker fee error")
	}
}
