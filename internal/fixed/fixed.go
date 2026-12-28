// Package fixed provides deterministic, overflow-safe 128-bit intermediate
// fixed-point arithmetic for institutional FX and stablecoin OTC pricing.
//
// All prices and quantities are represented as signed 64-bit integers scaled by
// Scale (1e8 = 100,000,000), giving 8 decimal places of precision (sub-pip FX
// resolution down to 0.0001 bps) while supporting up to ~92.2 billion units
// before overflowing int64.
//
// Proportional fee rates and spreads use parts-per-million (PpmScale = 1e6),
// where 100 ppm == 1.00 bps == 0.01%.
package fixed

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
)

const (
	// Scale is the fixed-point multiplier (1e8) for prices and quantities.
	Scale int64 = 100_000_000

	// BpsScale represents 100% in basis points (10,000 bps = 100%).
	BpsScale int64 = 10_000

	// PpmScale represents 100% in parts-per-million (1,000,000 ppm = 100%; 100 ppm = 1 bps).
	PpmScale int64 = 1_000_000

	// PpmPerBps is the number of parts-per-million in 1 basis point.
	PpmPerBps int64 = 100
)

var (
	// ErrOverflow is returned when a fixed-point calculation exceeds int64 range.
	ErrOverflow = errors.New("fixed: arithmetic overflow")

	// ErrDivisionByZero is returned when a divisor is zero.
	ErrDivisionByZero = errors.New("fixed: division by zero")

	// ErrInvalidFloat is returned when converting NaN, Inf, or out-of-range float64 values.
	ErrInvalidFloat = errors.New("fixed: invalid float64 value")
)

func absUint64(x int64) uint64 {
	if x < 0 {
		return uint64(-x)
	}
	return uint64(x)
}

func signedFromMag(mag uint64, neg bool) (int64, error) {
	if neg {
		const minMag = uint64(math.MaxInt64) + 1
		if mag > minMag {
			return 0, ErrOverflow
		}
		if mag == minMag {
			return math.MinInt64, nil
		}
		return -int64(mag), nil
	}
	if mag > uint64(math.MaxInt64) {
		return 0, ErrOverflow
	}
	return int64(mag), nil
}

// MulDiv computes (a * b) / denom using an exact 128-bit intermediate product,
// truncating toward zero.
func MulDiv(a, b, denom int64) (int64, error) {
	if denom == 0 {
		return 0, ErrDivisionByZero
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	neg := (a < 0) != (b < 0) != (denom < 0)
	ua, ub, ud := absUint64(a), absUint64(b), absUint64(denom)

	hi, lo := bits.Mul64(ua, ub)
	if hi >= ud {
		return 0, ErrOverflow
	}
	q, _ := bits.Div64(hi, lo, ud)
	return signedFromMag(q, neg)
}

// MulDivRound computes (a * b) / denom using an exact 128-bit intermediate
// product, rounding half away from zero.
func MulDivRound(a, b, denom int64) (int64, error) {
	if denom == 0 {
		return 0, ErrDivisionByZero
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	neg := (a < 0) != (b < 0) != (denom < 0)
	ua, ub, ud := absUint64(a), absUint64(b), absUint64(denom)

	hi, lo := bits.Mul64(ua, ub)
	if hi >= ud {
		return 0, ErrOverflow
	}
	q, rem := bits.Div64(hi, lo, ud)
	// Round half away from zero: rem >= ceil(ud/2)  <=>  rem >= ud - rem
	if rem > 0 && rem >= ud-rem {
		if q == math.MaxUint64 {
			return 0, ErrOverflow
		}
		q++
	}
	return signedFromMag(q, neg)
}

// MulDivCeil computes ceil((a * b) / denom) for non-negative inputs using an
// exact 128-bit intermediate product. Useful for conservative ask/fee rounding.
func MulDivCeil(a, b, denom int64) (int64, error) {
	if denom <= 0 {
		if denom == 0 {
			return 0, ErrDivisionByZero
		}
		return 0, ErrOverflow
	}
	if a < 0 || b < 0 {
		return 0, ErrOverflow
	}
	if a == 0 || b == 0 {
		return 0, nil
	}
	ua, ub, ud := uint64(a), uint64(b), uint64(denom)
	hi, lo := bits.Mul64(ua, ub)
	if hi >= ud {
		return 0, ErrOverflow
	}
	q, rem := bits.Div64(hi, lo, ud)
	if rem > 0 {
		if q == math.MaxUint64 {
			return 0, ErrOverflow
		}
		q++
	}
	return signedFromMag(q, false)
}

// Mul computes (a * b) / Scale rounded half away from zero.
func Mul(a, b int64) (int64, error) {
	return MulDivRound(a, b, Scale)
}

// Div computes (a * Scale) / b rounded half away from zero.
func Div(a, b int64) (int64, error) {
	return MulDivRound(a, Scale, b)
}

// Add computes a + b with overflow detection.
func Add(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Sub computes a - b with overflow detection.
func Sub(a, b int64) (int64, error) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, ErrOverflow
	}
	return a - b, nil
}

// ApplyAskFee returns rawAsk * (1 + feePpm / PpmScale), rounded up conservatively
// so the desk never understates its effective ask cost.
func ApplyAskFee(rawAsk, feePpm int64) (int64, error) {
	if rawAsk <= 0 || feePpm < 0 {
		return 0, ErrOverflow
	}
	return MulDivCeil(rawAsk, PpmScale+feePpm, PpmScale)
}

// ApplyBidFee returns rawBid * (1 - feePpm / PpmScale), truncated downward
// conservatively so the desk never overstates its effective bid proceeds.
func ApplyBidFee(rawBid, feePpm int64) (int64, error) {
	if rawBid <= 0 || feePpm < 0 || feePpm >= PpmScale {
		return 0, ErrOverflow
	}
	return MulDiv(rawBid, PpmScale-feePpm, PpmScale)
}

// SpreadPpm returns (ask - bid) / mid expressed in parts-per-million
// (where 100 ppm = 1.00 bps). Negative values indicate a crossed book.
func SpreadPpm(bid, ask int64) (int64, error) {
	if bid <= 0 || ask <= 0 {
		return 0, ErrDivisionByZero
	}
	// Avoid overflow in (bid + ask) / 2 via bit-safe midpoint.
	mid := bid + (ask-bid)/2
	if mid <= 0 {
		return 0, ErrDivisionByZero
	}
	diff, err := Sub(ask, bid)
	if err != nil {
		return 0, err
	}
	return MulDivRound(diff, PpmScale, mid)
}

// Mid returns the overflow-safe midpoint of bid and ask.
func Mid(bid, ask int64) int64 {
	return bid + (ask-bid)/2
}

// FromFloat converts a float64 into a Scale (1e8) fixed-point integer.
func FromFloat(v float64) (int64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, ErrInvalidFloat
	}
	scaled := math.Round(v * float64(Scale))
	if scaled > float64(math.MaxInt64) || scaled < float64(math.MinInt64) {
		return 0, ErrOverflow
	}
	return int64(scaled), nil
}

// MustFromFloat converts a float64 to fixed-point and panics on invalid input.
// Intended for deterministic test fixtures and CLI demos.
func MustFromFloat(v float64) int64 {
	out, err := FromFloat(v)
	if err != nil {
		panic(fmt.Sprintf("fixed.MustFromFloat(%v): %v", v, err))
	}
	return out
}

// ToFloat converts a fixed-point integer back into float64 for display/analytics.
func ToFloat(v int64) float64 {
	return float64(v) / float64(Scale)
}

// Format renders a fixed-point integer with the requested number of fractional
// digits (0..8) without floating-point formatting artifacts.
func Format(v int64, decimals int) string {
	if decimals < 0 {
		decimals = 0
	}
	if decimals > 8 {
		decimals = 8
	}
	neg := v < 0
	u := absUint64(v)

	// Scale down to requested decimals with half-up rounding.
	div := uint64(1)
	for i := decimals; i < 8; i++ {
		div *= 10
	}
	if div > 1 {
		u = (u + div/2) / div
	}

	fracBase := uint64(1)
	for i := 0; i < decimals; i++ {
		fracBase *= 10
	}
	intPart := u / fracBase
	fracPart := u % fracBase

	var b strings.Builder
	if neg && (intPart > 0 || fracPart > 0) {
		b.WriteByte('-')
	}
	b.WriteString(fmt.Sprintf("%d", intPart))
	if decimals > 0 {
		b.WriteByte('.')
		b.WriteString(fmt.Sprintf("%0*d", decimals, fracPart))
	}
	return b.String()
}

// FormatBps formats a parts-per-million value as basis points (e.g. 125 ppm -> "1.25 bps").
func FormatBps(ppm int64) string {
	neg := ppm < 0
	u := absUint64(ppm)
	whole := u / uint64(PpmPerBps)
	frac := u % uint64(PpmPerBps)
	sign := ""
	if neg && (whole > 0 || frac > 0) {
		sign = "-"
	}
	return fmt.Sprintf("%s%d.%02d bps", sign, whole, frac)
}
