package fixed

import (
	"errors"
	"math"
	"testing"
)

func TestMulDiv128BitNoIntermediateOverflow(t *testing.T) {
	// 50,000,000 base * 1.08425000 price -> intermediate exceeds int64 if naive 64-bit mul is used.
	qty := MustFromFloat(50_000_000)
	px := MustFromFloat(1.08425000)
	got, err := Mul(qty, px)
	if err != nil {
		t.Fatalf("Mul unexpected error: %v", err)
	}
	want := MustFromFloat(54_212_500)
	if got != want {
		t.Fatalf("Mul got %d (%s), want %d (%s)", got, Format(got, 4), want, Format(want, 4))
	}
}

func TestMulDivOverflowAndZero(t *testing.T) {
	if _, err := MulDiv(10, 20, 0); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("expected ErrDivisionByZero, got %v", err)
	}
	if _, err := MulDiv(math.MaxInt64, math.MaxInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected ErrOverflow, got %v", err)
	}
	if _, err := Add(math.MaxInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected Add ErrOverflow, got %v", err)
	}
	if _, err := Sub(math.MinInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected Sub ErrOverflow, got %v", err)
	}
}

func TestMulDivSignedAndRounding(t *testing.T) {
	// -5 / 2 -> MulDiv truncates to -2; MulDivRound rounds away from zero to -3.
	trunc, err := MulDiv(-5, 1, 2)
	if err != nil || trunc != -2 {
		t.Fatalf("MulDiv(-5,1,2) = %d, %v; want -2", trunc, err)
	}
	rnd, err := MulDivRound(-5, 1, 2)
	if err != nil || rnd != -3 {
		t.Fatalf("MulDivRound(-5,1,2) = %d, %v; want -3", rnd, err)
	}
	ceil, err := MulDivCeil(5, 1, 2)
	if err != nil || ceil != 3 {
		t.Fatalf("MulDivCeil(5,1,2) = %d, %v; want 3", ceil, err)
	}
}

func TestFeeApplicationConservativeRounding(t *testing.T) {
	// Raw ask 1.00000000 with 100 ppm (1.00 bps) taker fee -> 1.00010000.
	ask, err := ApplyAskFee(MustFromFloat(1.0), 100)
	if err != nil {
		t.Fatalf("ApplyAskFee error: %v", err)
	}
	if ask != MustFromFloat(1.0001) {
		t.Fatalf("ApplyAskFee = %s, want 1.00010000", Format(ask, 8))
	}

	// Raw bid 1.00000000 with 100 ppm (1.00 bps) taker fee -> 0.99990000.
	bid, err := ApplyBidFee(MustFromFloat(1.0), 100)
	if err != nil {
		t.Fatalf("ApplyBidFee error: %v", err)
	}
	if bid != MustFromFloat(0.9999) {
		t.Fatalf("ApplyBidFee = %s, want 0.99990000", Format(bid, 8))
	}

	// Spread between 0.9999 and 1.0001 should be exactly 200 ppm (2.00 bps).
	sp, err := SpreadPpm(bid, ask)
	if err != nil {
		t.Fatalf("SpreadPpm error: %v", err)
	}
	if sp != 200 {
		t.Fatalf("SpreadPpm = %d ppm, want 200 ppm", sp)
	}
	if got := FormatBps(sp); got != "2.00 bps" {
		t.Fatalf("FormatBps = %q, want %q", got, "2.00 bps")
	}
}

func TestFormat(t *testing.T) {
	cases := []struct {
		v    int64
		dec  int
		want string
	}{
		{MustFromFloat(1.08425), 5, "1.08425"},
		{MustFromFloat(-0.99995), 5, "-0.99995"},
		{MustFromFloat(12345.678), 2, "12345.68"},
		{0, 4, "0.0000"},
	}
	for _, tc := range cases {
		if got := Format(tc.v, tc.dec); got != tc.want {
			t.Errorf("Format(%d, %d) = %q, want %q", tc.v, tc.dec, got, tc.want)
		}
	}
}
